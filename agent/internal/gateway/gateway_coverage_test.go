package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/showwin/speedtest-go/speedtest"
	"homelab-agent/internal/config"
	"homelab-agent/internal/model"
	"homelab-agent/internal/traffic"
)

func installGatewayStub(t *testing.T, dir, name, script string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write stub %s: %v", name, err)
	}
}

func TestExposureStaticKernelMergeCollect(t *testing.T) {
	// exposureProto
	cases := map[string]string{
		"all": "any", "any": "any", "0": "any", "6": "tcp", "17": "udp",
		"icmpv6": "ipv6-icmp", "58": "ipv6-icmp", "1": "icmp", "TCP": "tcp",
	}
	for in, want := range cases {
		if got := exposureProto(in); got != want {
			t.Errorf("exposureProto(%q) = %q, want %q", in, got, want)
		}
	}

	// StaticExposure
	secs := []InventorySection{
		{Kind: "redirect", Options: map[string]string{"enabled": "0", "src": "wan", "src_dport": "80"}},
		{Kind: "redirect", Options: map[string]string{"src": "lan", "src_dport": "80"}},
		{Kind: "redirect", Options: map[string]string{"src": "wan", "src_dport": "8443", "dest_ip": "192.0.2.20", "dest_port": "443", "proto": "tcpudp"}},
		{Kind: "redirect", Options: map[string]string{"src": "wan", "src_dport": "2222", "dest_ip": "2001:db8::2", "proto": "tcp", "src_ip": "198.51.100.1"}},
		{Kind: "rule", Options: map[string]string{"src": "wan", "target": "ACCEPT", "dest_port": "51820", "proto": "udp"}},
		{Kind: "rule", Options: map[string]string{"src": "wan", "dest": "lan", "target": "ACCEPT", "dest_port": "80", "proto": "icmp"}},
		{Kind: "rule", Options: map[string]string{"src": "*", "target": "ACCEPT", "proto": "icmpv6"}},
		{Kind: "rule", Options: map[string]string{"src": "wan", "target": "DROP", "dest_port": "23"}},
	}
	static := StaticExposure(secs)
	if len(static) != 6 {
		t.Fatalf("StaticExposure len = %d, want 6: %+v", len(static), static)
	}

	// ExpandProtoSet
	exp := ExpandProtoSet(`meta l4proto { tcp, udp } th dport 8443 dnat ip to 192.0.2.20:443`)
	if len(exp) != 2 || !strings.Contains(exp[0], "meta l4proto tcp") || !strings.Contains(exp[1], "meta l4proto udp") {
		t.Fatalf("ExpandProtoSet = %v", exp)
	}
	if single := ExpandProtoSet("tcp dport 80 accept"); len(single) != 1 {
		t.Fatalf("ExpandProtoSet single = %v", single)
	}

	// KernelEntry edge cases
	if e, ok := KernelEntry(`meta nfproto ipv4 ip daddr 203.0.113.1 tcp dport 8443 counter dnat ip to 192.0.2.20:443`, "prerouting", "inet"); !ok || !e.restricted || e.Target != "192.0.2.20" || e.InternalPort != "443" {
		t.Fatalf("KernelEntry dnat with daddr = %+v ok=%v", e, ok)
	}
	if e, ok := KernelEntry(`ip6 nexthdr tcp tcp dport { 80, 443 } dnat ip6 to [2001:db8::5]`, "prerouting", "inet"); !ok || e.Family != "ipv6" || e.Target != "2001:db8::5" {
		t.Fatalf("KernelEntry v6 dnat = %+v ok=%v", e, ok)
	}
	if e, ok := KernelEntry(`tcp dport @badset dnat to notanip`, "prerouting", "ip"); !ok || !e.restricted || e.ExternalPort != "unknown" {
		t.Fatalf("KernelEntry bad dnat = %+v ok=%v", e, ok)
	}
	if _, ok := KernelEntry(`tcp dport 22 drop`, "input", "inet"); ok {
		t.Fatal("drop rule should not be exposure entry")
	}

	// KernelExposure with sets, jumps, vmap, and negated interface
	ruleset := `
table inet fw4 {
	set wan_ifs {
		elements = { "pppoe-wan", "eth0" }
	}
	set lan_ifs {
		elements = { "br-lan" }
	}
	chain dstnat {
		type nat hook prerouting priority dstnat; policy accept;
		iifname "pppoe-wan" jump dstnat_wan comment "wan"
		iifname "br-lan" jump dstnat_lan
		iifname @wan_ifs meta l4proto { tcp, udp } th dport 8443 counter dnat ip to 192.0.2.20:443
		iifname @lan_ifs tcp dport 9999 dnat ip to 192.0.2.99:9999
		iifname != "br-lan" tcp dport 3478 dnat ip to 192.0.2.21:3478
		iifname != "pppoe-wan" tcp dport 4444 dnat ip to 192.0.2.22:4444
		iifname @missing_set tcp dport 5555 dnat ip to 192.0.2.23:5555
	}
	chain dstnat_wan {
		udp dport 51820 dnat ip to 192.0.2.25:51820
	}
	chain dstnat_lan {
		tcp dport 80 dnat ip to 192.0.2.99:80
	}
	chain input {
		type filter hook input priority filter; policy drop;
		iifname "pppoe-wan" udp dport 51820 accept
		iifname "pppoe-wan" tcp dport 443 accept
		iifname "pppoe-wan" meta l4proto vmap { tcp : jump input_extra }
	}
	chain input_extra {
		ip protocol icmp accept
	}
}
`
	kRows, known := KernelExposure([]byte(ruleset), "pppoe-wan")
	if known {
		t.Fatal("expected known=false due to @missing_set")
	}
	if len(kRows) < 4 {
		t.Fatalf("expected >=4 kernel exposure rows, got %d: %+v", len(kRows), kRows)
	}

	// Clean ruleset -> known=true
	cleanRuleset := `
table inet fw4 {
	chain dstnat {
		type nat hook prerouting priority dstnat; policy accept;
		iifname "pppoe-wan" tcp dport 8443 counter dnat ip to 192.0.2.20:443
		iifname "pppoe-wan" udp dport 8443 counter dnat ip to 192.0.2.20:443
	}
	chain input {
		type filter hook input priority filter; policy drop;
		iifname "pppoe-wan" udp dport 51820 accept
		iifname "pppoe-wan" tcp dport 9443 accept
	}
}
`
	kClean, knownClean := KernelExposure([]byte(cleanRuleset), "pppoe-wan")
	if !knownClean || len(kClean) != 4 {
		t.Fatalf("clean KernelExposure: known=%v len=%d", knownClean, len(kClean))
	}
	// Unparseable garbage -> known=false
	if _, k := KernelExposure([]byte("not nftables output"), "pppoe-wan"); k {
		t.Fatal("garbage ruleset should have known=false")
	}

	// CollectExposure with ClientMaps enrichment
	var mu sync.Mutex
	ipToName := map[string]string{"192.0.2.20": "MediaBox"}
	view := CollectExposure(context.Background(), ExposureDeps{
		ReadUCI: func(ctx context.Context, pkg string) ([]InventorySection, error) {
			return []InventorySection{
				{Kind: "redirect", Options: map[string]string{"src": "wan", "src_dport": "8443", "dest_ip": "192.0.2.20", "dest_port": "443", "proto": "tcpudp"}},
				{Kind: "rule", Options: map[string]string{"src": "wan", "target": "ACCEPT", "dest_port": "51820", "proto": "udp"}},
			}, nil
		},
		ReadUPnP: func(ctx context.Context) UPnPStatus {
			return UPnPStatus{
				Known:   true,
				Enabled: true,
				Leases: []UPnPLease{
					{Proto: "TCP", ExtPort: 6000, IntAddr: "192.0.2.30", IntPort: 6000, Expires: time.Now().Unix() + 300},
					{Proto: "UDP", ExtPort: 6001, IntAddr: "192.0.2.30", IntPort: 6001, Expires: 100}, // expired
				},
			}
		},
		RunCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "ubus" {
				return []byte(`{"up":true,"l3_device":"pppoe-wan","ipv4-address":[{"address":"198.51.100.1"}]}`), nil
			}
			return []byte(cleanRuleset), nil
		},
		Clients: ClientMaps{Mu: &mu, IPToName: &ipToName},
	})
	if !view.Sources["static"] || !view.Sources["upnp"] || !view.Sources["kernel"] {
		t.Fatalf("CollectExposure sources = %v", view.Sources)
	}
	if len(view.Entries) < 4 {
		t.Fatalf("CollectExposure entries = %+v", view.Entries)
	}
	foundMatch, foundMismatch := false, false
	for _, e := range view.Entries {
		if e.ExternalPort == "8443" && e.Consistency == "match" && e.Name == "MediaBox" {
			foundMatch = true
		}
		if e.ExternalPort == "6000" && e.Consistency == "mismatch" {
			foundMismatch = true
		}
	}
	if !foundMatch || !foundMismatch {
		t.Fatalf("expected match & mismatch in entries: %+v", view.Entries)
	}
}

func TestDHCPLedgerAndCheckPin(t *testing.T) {
	ubusJSON := []byte(`{"interface":[{"interface":"lan","ipv4-address":[{"address":"192.0.2.1","mask":24}]}]}`)
	prefixes, ok := poolPrefixes(ubusJSON)
	if !ok || prefixes["lan"] != netip.MustParsePrefix("192.0.2.0/24") {
		t.Fatalf("poolPrefixes = %v ok=%v", prefixes, ok)
	}
	if _, ok := poolPrefixes([]byte(`bad`)); ok {
		t.Fatal("expected poolPrefixes false on bad json")
	}

	secs := []InventorySection{
		{Kind: "dhcp", Options: map[string]string{"interface": "lan", "start": "100", "limit": "50", "leasetime": "12h"}},
		{Kind: "dhcp", Options: map[string]string{"interface": "guest", "start": "10", "limit": "20"}}, // unknown prefix
		{Kind: "dhcp", Options: map[string]string{"interface": "lan", "start": "200", "limit": "999"}}, // overflow
		{Kind: "host", Options: map[string]string{"ip": "192.0.2.10", "mac": "02:00:00:00:01:10", "name": "StaticA"}},
		{Kind: "host", Options: map[string]string{"ip": "192.0.2.11", "mac": "02:00:00:00:01:11", "name": "StaticConflict"}},
		{Kind: "host", Options: map[string]string{"ip": "2001:db8::1", "mac": "02:00:00:00:01:12"}}, // v6 skipped
	}
	now := int64(2000)
	leases := strings.Join([]string{
		"duid 00:01:02",
		"3000 02:00:00:00:01:10 192.0.2.10 StaticA 01:02",
		"3000 02:00:00:00:01:11 192.0.2.50 MovedHost *",   // static MAC leased different IP -> conflict
		"0 02:00:00:00:01:20 192.0.2.20 DynHost *",        // infinite lease
		"1500 02:00:00:00:01:21 192.0.2.21 ExpiredHost *", // expired
		"3000 02:00:00:00:01:22 2001:db8::22 V6Host *",    // v6 skipped
		"badline",                              // corrupt -> sources[leases]=false
		"3000 invalid-mac 192.0.2.23 BadMAC *", // bad mac -> sources[leases]=false
	}, "\n")
	neighbors := strings.Join([]string{
		"192.0.2.10 lladdr 02:00:00:00:01:10 REACHABLE",
		"192.0.2.20 lladdr 02:00:00:00:01:99 STALE", // IP conflict with 01:20
		"192.0.2.30 FAILED",
		"192.0.2.31 lladdr bad-mac REACHABLE",
		"notanip REACHABLE",
	}, "\n")

	ledger := BuildLedger(secs, prefixes, []byte(leases), []byte(neighbors), now)
	if len(ledger.Pools) != 3 || ledger.Pools[0].Start != "192.0.2.100" || ledger.Pools[0].End != "192.0.2.149" {
		t.Fatalf("Pools = %+v", ledger.Pools)
	}
	if ledger.Sources["leases"] || ledger.Sources["neighbors"] {
		t.Fatalf("expected corrupt lines to mark sources false: %v", ledger.Sources)
	}
	if len(ledger.Entries) == 0 || ledger.Entries[0].Kind != "conflict" {
		t.Fatalf("expected conflict sorted first: %+v", ledger.Entries)
	}

	// ReadLedger with Audit + ClientMaps
	var mu sync.Mutex
	aliases := map[string]string{"02:00:00:00:01:20": "AliasHost"}
	auditStore := &traffic.ClientAuditStore{
		Tracks: map[string]*traffic.ClientLiveTrack{
			"02:00:00:00:01:10": {IP: "192.0.2.10", LastSeen: 9999, Name: "AuditName"},
		},
	}
	cleanLeases := []byte("0 02:00:00:00:01:20 192.0.2.20 DynHost *\n")
	cleanNeigh := []byte("192.0.2.10 lladdr 02:00:00:00:01:10 REACHABLE\n")
	rl := ReadLedger(context.Background(), secs[:4], true, true, LedgerDeps{
		RunCmd: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			if name == "ubus" {
				return ubusJSON, nil
			}
			return cleanNeigh, nil
		},
		ReadLeases: func(path string) ([]byte, error) { return cleanLeases, nil },
		Audit:      auditStore,
		Clients:    ClientMaps{Mu: &mu, Aliases: &aliases},
	})
	if code, _ := rl.CheckPin("192.0.2.10", "02:00:00:00:01:99"); code != 409 {
		t.Fatalf("CheckPin conflict = %d, want 409", code)
	}
	if code, _ := rl.CheckPin("192.0.2.88", "02:00:00:00:01:88"); code != 0 {
		t.Fatalf("CheckPin clean = %d, want 0", code)
	}
	rl.Sources["leases"] = false
	if code, _ := rl.CheckPin("192.0.2.88", "02:00:00:00:01:88"); code != 503 {
		t.Fatalf("CheckPin incomplete = %d, want 503", code)
	}
}

func TestUPnPAuditStatusAndRevoke(t *testing.T) {
	// ReadRuntimeLeases rejects non-tmp path and reads /tmp file.
	if _, err := ReadRuntimeLeases("/etc/passwd"); err == nil {
		t.Fatal("ReadRuntimeLeases should reject /etc")
	}
	tmpFile, err := os.CreateTemp("/tmp", "homelab-upnp-test-*.leases")
	if err != nil {
		t.Fatalf("CreateTemp in /tmp: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	_, _ = tmpFile.WriteString("TCP:8080:192.0.2.10:8080:0:Web\n")
	_ = tmpFile.Close()
	b, rerr := ReadRuntimeLeases(tmpFile.Name())
	if realTmp, _ := filepath.EvalSymlinks("/tmp"); realTmp == "/tmp" {
		if rerr != nil || !strings.Contains(string(b), "TCP:8080") {
			t.Fatalf("ReadRuntimeLeases(/tmp): %v %q", rerr, string(b))
		}
	}

	// parseUPnPLeases
	longDesc := strings.Repeat("x", 100)
	raw := "TCP:8080:192.0.2.10:8080:0:" + longDesc + "\n" +
		"UDP:9000:192.0.2.11:9000:12345:Game\n" +
		"ICMP:1:192.0.2.11:1:0:badproto\n" +
		"TCP:99999:192.0.2.11:80:0:badport\n" +
		"TCP:80:192.0.2.11:80:-5:negexp\n" +
		"short:line\n"
	parsed := parseUPnPLeases([]byte(raw))
	if len(parsed) != 2 || len(parsed[0].Desc) != 80 {
		t.Fatalf("parseUPnPLeases = %+v", parsed)
	}

	// Status & Revoke with in-memory file simulation
	content := "TCP:8080:192.0.2.10:8080:0:Web\nUDP:9000:192.0.2.11:9000:0:Game\n"
	ver := "v1"
	var audits []string
	mkDeps := func() UPnPDeps {
		return UPnPDeps{
			UCI: func(key string) string {
				if key == "upnpd.config.enabled" {
					return "1"
				}
				return "/tmp/miniupnpd.leases"
			},
			Read:         func(path string) ([]byte, error) { return []byte(content), nil },
			Write:        func(path string, data []byte) error { content = string(data); return nil },
			Restart:      func(ctx context.Context) error { return nil },
			Version:      func(path string) (string, error) { return ver, nil },
			AuditOutcome: func(ctx context.Context, suffix, level string) { audits = append(audits, level+":"+suffix) },
		}
	}

	d := mkDeps()
	st := d.Status()
	if !st.Known || !st.Enabled || len(st.Leases) != 2 {
		t.Fatalf("Status = %+v", st)
	}
	// Disabled + ErrNotExist -> Known=true
	dDisabled := mkDeps()
	dDisabled.UCI = func(key string) string { return "" }
	dDisabled.Read = func(path string) ([]byte, error) { return nil, os.ErrNotExist }
	if st2 := dDisabled.Status(); !st2.Known || st2.Enabled {
		t.Fatalf("disabled missing file should be Known=true: %+v", st2)
	}
	// Bad path rejected
	dBadPath := mkDeps()
	dBadPath.UCI = func(key string) string { return "/etc/miniupnpd.leases" }
	if err := dBadPath.Revoke(context.Background(), "TCP", 8080); err == nil {
		t.Fatal("expected error for invalid lease path")
	}

	// Revoke invalid params & missing lease
	if err := d.Revoke(context.Background(), "ICMP", 8080); err == nil {
		t.Fatal("expected invalid proto error")
	}
	if err := d.Revoke(context.Background(), "TCP", 1234); err == nil {
		t.Fatal("expected not found error")
	}

	// Revoke version conflict
	dRace := mkDeps()
	calls := 0
	dRace.Version = func(path string) (string, error) {
		calls++
		if calls == 1 {
			return "v1", nil
		}
		return "v2", nil
	}
	if err := dRace.Revoke(context.Background(), "TCP", 8080); err == nil || !strings.Contains(err.Error(), "更新") {
		t.Fatalf("expected version race error, got %v", err)
	}

	// Revoke write failure
	dWriteFail := mkDeps()
	dWriteFail.Write = func(path string, data []byte) error { return errors.New("rofs") }
	if err := dWriteFail.Revoke(context.Background(), "TCP", 8080); err == nil {
		t.Fatal("expected write error")
	}

	// Revoke restart failure -> clean restore
	origContent := content
	dRestartFail := mkDeps()
	dRestartFail.Restart = func(ctx context.Context) error { return errors.New("init fail") }
	if err := dRestartFail.Revoke(context.Background(), "TCP", 8080); err == nil || !strings.Contains(err.Error(), "已还原") {
		t.Fatalf("expected restored error, got %v", err)
	}
	if content != origContent {
		t.Fatalf("expected original content restored, got %q", content)
	}

	// Revoke restart failure where file mutated underneath -> refuses overwrite
	dRestartMut := mkDeps()
	dRestartMut.Restart = func(ctx context.Context) error {
		content = "UDP:7777:192.0.2.99:7777:0:New\n"
		return errors.New("init fail")
	}
	if err := dRestartMut.Revoke(context.Background(), "TCP", 8080); err == nil || !strings.Contains(err.Error(), "无法安全还原") {
		t.Fatalf("expected refusal to overwrite, got %v", err)
	}

	// Reset and test post-restart lease still present
	content = origContent
	dStillThere := mkDeps()
	dStillThere.Restart = func(ctx context.Context) error {
		content = origContent
		return nil
	}
	if err := dStillThere.Revoke(context.Background(), "TCP", 8080); err == nil || !strings.Contains(err.Error(), "仍然存在") {
		t.Fatalf("expected lease-still-exists error, got %v", err)
	}

	// Reset and test clean Revoke success
	content = origContent
	dOK := mkDeps()
	if err := dOK.Revoke(context.Background(), "TCP", 8080); err != nil {
		t.Fatalf("Revoke success failed: %v", err)
	}
	if strings.Contains(content, "8080") {
		t.Fatalf("expected 8080 removed, got %q", content)
	}

	// CollectUPnPStatus with ClientMaps enrichment
	var mu sync.Mutex
	ipToMAC := map[string]string{"192.0.2.11": "02:00:00:00:01:11"}
	ipToName := map[string]string{"192.0.2.11": "Console"}
	col := CollectUPnPStatus(
		context.Background(),
		func(ctx context.Context, pkg string) ([]InventorySection, error) {
			return []InventorySection{{ID: "config", Options: map[string]string{"enabled": "1", "upnp_lease_file": "/tmp/miniupnpd.leases"}}}, nil
		},
		func(path string) ([]byte, error) { return []byte(content), nil },
		ClientMaps{Mu: &mu, IPToMAC: &ipToMAC, IPToName: &ipToName},
		nil,
	)
	if !col.Known || len(col.Leases) != 1 || col.Leases[0].MAC != "02:00:00:00:01:11" || col.Leases[0].Name != "Console" {
		t.Fatalf("CollectUPnPStatus = %+v", col)
	}
	// CollectUPnPStatus error path
	colErr := CollectUPnPStatus(context.Background(), func(context.Context, string) ([]InventorySection, error) {
		return nil, errors.New("uci fail")
	}, nil, ClientMaps{}, nil)
	if colErr.Known {
		t.Fatal("expected Known=false on uci error")
	}
}

func TestHealthHistoryQueryQualityAndPinger(t *testing.T) {
	// Empty dir & spinning disk guard
	if h0 := NewHealthHistory("", false, nil); h0.HourPath != "" {
		t.Fatal("expected memory-only history for empty dir")
	}
	if hSpin := NewHealthHistory(t.TempDir(), false, func(string) bool { return true }); hSpin.HourPath != "" {
		t.Fatal("expected memory-only history on spinning disk")
	}

	dir := t.TempDir()
	h := NewHealthHistory(dir, false, nil)
	var pushed, pulled atomic.Int32
	h.Attach(func() { pushed.Add(1) }, func() { pulled.Add(1) })

	now := time.Now().Truncate(time.Minute)
	hourStart := now.Truncate(time.Hour)
	// Record samples across 2 hours
	h.RecordWithWAN(hourStart.Add(-2*time.Minute), 120, 40, true, 12.4, true, true)
	h.RecordWithWAN(hourStart.Add(-1*time.Minute), 130, 45, true, 0, false, false)
	rolled := h.RecordWithWAN(hourStart, 140, 50, true, 15.2, true, true)
	if !rolled {
		t.Fatal("expected hour rollover")
	}
	// Duplicate minute is ignored
	if h.RecordWithWAN(hourStart, 150, 55, true, 16.0, true, true) {
		t.Fatal("duplicate minute should not roll")
	}

	h.SetTraffic(hourStart.Add(-time.Hour).Unix(), 1000, 500, 2000, 400, 12, true)
	h.SetTraffic(hourStart.Unix(), 3000, 1000, 4000, 800, 20, true)
	h.SetTraffic(hourStart.Unix(), 9999, 9999, 9999, 9999, 99, false) // overwrite=false keeps old
	h.SetWifi(hourStart.Unix(), []RadioSample{
		{Ts: hourStart.Unix() + 60, Clients5g: 4, Clients24g: 2, AvgSnr5g: 35, AvgSnr24g: 28, WeakClients: 1},
		{Ts: hourStart.Unix() - 60, Clients5g: 9}, // out of hour
	})

	// Record pings & compute Quality
	h.RecordPing("cloudflare", hourStart.Add(10*time.Second), 10.5, PingOK)
	h.RecordPing("cloudflare", hourStart.Add(40*time.Second), 14.5, PingOK)
	h.RecordPing("cloudflare", hourStart.Add(70*time.Second), 0, PingTimeout)
	h.RecordPing("cloudflare", hourStart.Add(100*time.Second), math.NaN(), PingOK)
	h.RecordPing("cloudflare", hourStart.Add(130*time.Second), 0, PingUnavailable)

	quals := h.Quality(hourStart.Add(3*time.Minute), "1h")
	foundCF := false
	for _, q := range quals {
		if q.Target == "cloudflare" {
			foundCF = true
			if q.Measured != 3 || q.Lost != 1 || q.P95 == nil || q.Jitter == nil || q.LossPct == nil {
				t.Fatalf("unexpected cloudflare quality: %+v", q)
			}
		}
	}
	if !foundCF {
		t.Fatal("cloudflare quality missing")
	}

	// Persist & reload from disk
	h.Persist(true)
	h2 := NewHealthHistory(dir, false, nil)
	if len(h2.Hours) < 2 || len(h2.Minutes) < 3 {
		t.Fatalf("reloaded history mismatch: hours=%d minutes=%d", len(h2.Hours), len(h2.Minutes))
	}

	// HealthAcc / Series / Month
	var acc HealthAcc
	acc.Add(HealthHour{Samples: 2, Online: 2, CTN: 2, CTSum: 200, CTMax: 120, HasTraffic: true, ProxyDown: 100})
	pt := acc.Point(hourStart.Unix())
	if pt.Kernel == nil || *pt.Kernel != 100 || pt.Down == nil || *pt.Down != 100 {
		t.Fatalf("HealthAcc.Point = %+v", pt)
	}

	tc := traffic.NewCollectorWithMode(t.TempDir(), false)
	tc.Current = &traffic.TrafficMinuteBucket{MinuteUnix: hourStart.Unix(), ProxyDown: 500, DirectDown: 200, Conns: 3}
	pd, _, dd, _, c, seen := MinuteTraffic(tc, hourStart.Unix(), hourStart.Unix()+3600)
	if !seen || pd != 500 || dd != 200 || c != 3 {
		t.Fatalf("MinuteTraffic mismatch: pd=%d dd=%d c=%d seen=%v", pd, dd, c, seen)
	}

	radio := []RadioSample{{Ts: hourStart.Unix(), Clients5g: 3, Clients24g: 1, AvgSnr5g: 32, AvgSnr24g: 25}}
	for _, w := range []string{"1h", "1d", "1w", "1m"} {
		s := h.Series(hourStart.Add(2*time.Minute), w, tc, radio)
		if len(s) == 0 {
			t.Fatalf("Series(%s) empty", w)
		}
	}
	if s := h.Series(hourStart, "bad", tc, nil); s != nil {
		t.Fatalf("expected nil for bad window")
	}

	month := h.Month(hourStart.Add(2*time.Minute), tc)
	if month == nil || month.Down == 0 {
		t.Fatalf("Month = %+v", month)
	}

	// BuildHealthSample & RunHealthSampler (canceled immediately)
	var wanMu sync.Mutex
	wanAt := now
	wanOn := true
	wanLat := 9.5
	bs := BuildHealthSample(now, &wanMu, &wanAt, &wanOn, &wanLat,
		&ConntrackSnapshot{Total: 88, SampledAt: now},
		&traffic.LiveMihomoConnSummary{MihomoConnections: 12, Online: true, SampledAt: now})
	if bs.CT != 88 || bs.Mihomo != 12 || !bs.WanOnline {
		t.Fatalf("BuildHealthSample = %+v", bs)
	}
	sctx, scancel := context.WithCancel(context.Background())
	scancel()
	RunHealthSampler(sctx, h, HealthSamplerDeps{
		Sample:        func(t time.Time) HealthSample { return bs },
		Traffic:       tc,
		RadioSnapshot: func() []RadioSample { return radio },
	})

	// Backfill
	h.Backfill(context.Background(), tc)
	if !h.Backfilled {
		t.Fatal("expected Backfilled=true after clean Backfill")
	}

	// ClassifyPing
	if ms, st := ClassifyPing("64 bytes from 192.0.2.1: icmp_seq=1 ttl=64 time=12.34 ms", nil, false); st != PingOK || ms != 12.3 {
		t.Fatalf("ClassifyPing ok: ms=%v st=%s", ms, st)
	}
	if _, st := ClassifyPing("1 packets transmitted, 0 received, 100% packet loss", errors.New("exit 1"), false); st != PingTimeout {
		t.Fatalf("ClassifyPing timeout: st=%s", st)
	}
	if _, st := ClassifyPing("", errors.New("killed"), true); st != PingUnavailable {
		t.Fatalf("ClassifyPing timedOut: st=%s", st)
	}
	if _, st := ClassifyPing("ping: bad host", errors.New("exit 2"), false); st != PingUnavailable {
		t.Fatalf("ClassifyPing runErr: st=%s", st)
	}
	if _, st := ClassifyPing("weird output", nil, false); st != PingUnparsed {
		t.Fatalf("ClassifyPing unparsed: st=%s", st)
	}

	// ICMPPing with stub ping binary in PATH
	binDir := t.TempDir()
	installGatewayStub(t, binDir, "ping", `echo "64 bytes from $5: icmp_seq=1 ttl=64 time=4.2 ms"`)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	if _, st := ICMPPing(context.Background(), ""); st != PingUnavailable {
		t.Fatalf("ICMPPing empty = %s", st)
	}
	if ms, st := ICMPPing(context.Background(), "192.0.2.1"); st != PingOK || ms != 4.2 {
		t.Fatalf("ICMPPing stub: ms=%v st=%s", ms, st)
	}

	// MihomoDelayProbe & ProbeHealthTarget
	if _, st := MihomoDelayProbe(context.Background(), GitHubProbeTargetURL, []string{"Dev"}, false, nil); st != PingUnavailable {
		t.Fatalf("MihomoDelayProbe not ready = %s", st)
	}
	mkResp := func(code int, body string) *http.Response {
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
	}
	callIdx := 0
	ms, st := ProbeHealthTarget(context.Background(), "github.com", []string{"Dev", "Proxy"}, true, func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
		callIdx++
		if callIdx == 1 {
			return mkResp(http.StatusNotFound, `{"message":"not found"}`), nil
		}
		return mkResp(http.StatusOK, `{"delay":42.7}`), nil
	})
	if st != PingOK || ms != 42.7 {
		t.Fatalf("ProbeHealthTarget github: ms=%v st=%s", ms, st)
	}
	// Google also routes through Mihomo delay check with GoogleProbeTargetURL.
	var gotGooglePath, gotGoogleURL string
	ms, st = ProbeHealthTarget(context.Background(), "google.com", []string{"GoogleGrp", "Proxy"}, true, func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
		gotGooglePath, gotGoogleURL = path, path
		return mkResp(http.StatusOK, `{"delay":88.4}`), nil
	})
	if st != PingOK || ms != 88.4 || !strings.HasPrefix(gotGooglePath, "/proxies/GoogleGrp/delay?") || !strings.Contains(gotGoogleURL, "gstatic.com%2Fgenerate_204") {
		t.Fatalf("ProbeHealthTarget google: ms=%v st=%s path=%q", ms, st, gotGooglePath)
	}
	// ICMPPingWithRetry retries exactly once on PingTimeout and recovers on second success.
	attempts := 0
	ms, st = ICMPPingWithRetry(context.Background(), "192.0.2.1", func(ctx context.Context, host string) (float64, string) {
		attempts++
		if attempts == 1 {
			return 0, PingTimeout
		}
		return 18.5, PingOK
	})
	if attempts != 2 || st != PingOK || ms != 18.5 {
		t.Fatalf("ICMPPingWithRetry recover: attempts=%d ms=%v st=%s", attempts, ms, st)
	}
	// Double timeout reports PingTimeout.
	attempts = 0
	if _, st = ICMPPingWithRetry(context.Background(), "192.0.2.1", func(ctx context.Context, host string) (float64, string) {
		attempts++
		return 0, PingTimeout
	}); attempts != 2 || st != PingTimeout {
		t.Fatalf("ICMPPingWithRetry double timeout: attempts=%d st=%s", attempts, st)
	}
	// PingUnavailable does not retry.
	attempts = 0
	if _, st = ICMPPingWithRetry(context.Background(), "192.0.2.1", func(ctx context.Context, host string) (float64, string) {
		attempts++
		return 0, PingUnavailable
	}); attempts != 1 || st != PingUnavailable {
		t.Fatalf("ICMPPingWithRetry unavailable: attempts=%d st=%s", attempts, st)
	}
	// Cancelled context stops before calling pingFn.
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	attempts = 0
	if _, st = ICMPPingWithRetry(cancelledCtx, "192.0.2.1", func(ctx context.Context, host string) (float64, string) {
		attempts++
		return 0, PingTimeout
	}); attempts != 1 || st != PingTimeout {
		t.Fatalf("ICMPPingWithRetry cancelled: attempts=%d st=%s", attempts, st)
	}
	if _, st := MihomoDelayProbe(context.Background(), GitHubProbeTargetURL, []string{"G"}, true, func(context.Context, string, string, io.Reader) (*http.Response, error) {
		return mkResp(http.StatusGatewayTimeout, `timeout`), nil
	}); st != PingTimeout {
		t.Fatalf("MihomoDelayProbe timeout = %s", st)
	}
	if _, st := MihomoDelayProbe(context.Background(), GitHubProbeTargetURL, []string{"G"}, true, func(context.Context, string, string, io.Reader) (*http.Response, error) {
		return mkResp(http.StatusOK, `{bad`), nil
	}); st != PingUnparsed {
		t.Fatalf("MihomoDelayProbe bad json = %s", st)
	}
	if _, st := MihomoDelayProbe(context.Background(), GitHubProbeTargetURL, []string{"G"}, true, func(context.Context, string, string, io.Reader) (*http.Response, error) {
		return nil, errors.New("conn refused")
	}); st != PingUnavailable {
		t.Fatalf("MihomoDelayProbe err = %s", st)
	}

	// HealthPinger.View
	site := &config.SiteConfig{ProbeTargets: config.ProbeTargets{PingHosts: []string{"192.0.2.53"}}}
	obsCh := make(chan string, 10)
	pinger := NewHealthPinger(site, func(ctx context.Context, host string) (float64, string) {
		return 7.5, PingOK
	})
	pinger.Attach(func() {}, func() {})
	pinger.Observe = func(id string, at time.Time, ms float64, state string) {
		obsCh <- id
	}
	_ = pinger.View(context.Background(), time.Now())
	for i := 0; i < len(pinger.Targets); i++ {
		select {
		case <-obsCh:
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for HealthPinger observations")
		}
	}
	// Wait briefly for Running=false then verify View returns fresh latencies
	time.Sleep(30 * time.Millisecond)
	gotTargets := pinger.View(context.Background(), time.Now())
	if len(gotTargets) != 5 || gotTargets[0].LatencyMs == nil || *gotTargets[0].LatencyMs != 7.5 {
		t.Fatalf("HealthPinger.View fresh = %+v", gotTargets)
	}
}

func TestWANEventsProbeTraceAndAssignments(t *testing.T) {
	// AuditWAN
	AuditWAN(WANTimelineEvent{Kind: "failure"}, nil)
	var recLevel, recSummary string
	AuditWAN(WANTimelineEvent{Kind: "failure", Source: "icmp", Start: 100, End: 200}, func(kind, level, summary string, fields map[string]string) {
		recLevel, recSummary = level, summary
	})
	if recLevel != "warn" || recSummary == "" {
		t.Fatalf("AuditWAN failure: level=%q summary=%q", recLevel, recSummary)
	}

	// assignmentEvents
	evts := assignmentEvents(WANAssignment{At: 100, Redial: true, NewIP: true, IP: "198.51.100.42", NewPrefix: true})
	if len(evts) != 3 {
		t.Fatalf("assignmentEvents public = %+v", evts)
	}
	evtsCGNAT := assignmentEvents(WANAssignment{At: 100, NewIP: true, IP: "100.64.1.2"})
	if len(evtsCGNAT) != 0 {
		t.Fatalf("CGNAT IP should not emit public ipv4 event: %+v", evtsCGNAT)
	}

	// ProbeTrace Record / Snapshot / Restore / ProbeEvents
	var nilTrace *ProbeTrace
	nilTrace.Record(WANObservation{At: 10, OK: true}, func(WANTimelineEvent) {})
	if nilTrace.Snapshot() != nil {
		t.Fatal("nil ProbeTrace snapshot should be nil")
	}

	var pt ProbeTrace
	var emitted []WANTimelineEvent
	emit := func(e WANTimelineEvent) { emitted = append(emitted, e) }
	base := int64(10000)
	pt.Record(WANObservation{At: base, OK: true}, emit)
	pt.Record(WANObservation{At: base, OK: true}, emit) // duplicate ignored
	pt.Record(WANObservation{At: base + 15, OK: false}, emit)
	pt.Record(WANObservation{At: base + 30, OK: false}, emit) // emits failure
	pt.Record(WANObservation{At: base + 45, OK: true}, emit)  // emits recovered
	pt.Record(WANObservation{At: base + 60, OK: false}, emit)
	pt.Record(WANObservation{At: base + 75, OK: false}, emit) // emits failure
	pt.Record(WANObservation{At: base + 200, OK: true}, emit) // gap > 25s -> interrupted + gap

	if len(emitted) < 5 {
		t.Fatalf("expected >=5 probe events, got %+v", emitted)
	}
	snap := pt.Snapshot()
	var pt2 ProbeTrace
	pt2.Restore(snap, base+250)
	if len(pt2.Snapshot()) != len(snap) {
		t.Fatalf("Restore len = %d want %d", len(pt2.Snapshot()), len(snap))
	}

	pe := ProbeEvents(snap, base-100, base+300)
	if len(pe) < 3 {
		t.Fatalf("ProbeEvents = %+v", pe)
	}
	// Ongoing failure + stale missing failure
	ongoing := ProbeEvents([]WANObservation{{At: base, OK: false}, {At: base + 15, OK: false}}, base, base+20)
	if len(ongoing) != 1 || ongoing[0].EndState != "ongoing" {
		t.Fatalf("ongoing ProbeEvents = %+v", ongoing)
	}
	staleFail := ProbeEvents([]WANObservation{{At: base, OK: false}, {At: base + 15, OK: false}}, base, base+100)
	if len(staleFail) != 2 || staleFail[0].EndState != "missing" {
		t.Fatalf("staleFail ProbeEvents = %+v", staleFail)
	}

	// NoteAssignment / AssignmentGaps / CollectWANEvents
	now := time.Now().Truncate(time.Second)
	h := &HealthHistory{}
	h.NoteAssignment(now.Unix()-300, true)
	h.NoteAssignment(now.Unix()-280, true)
	h.NoteAssignment(now.Unix()-260, false)
	h.NoteAssignment(now.Unix()-60, true)
	gaps := h.AssignmentGaps(now.Unix()-600, now.Unix())
	if len(gaps) < 2 {
		t.Fatalf("AssignmentGaps = %+v", gaps)
	}

	jDir := t.TempDir()
	dayFile := filepath.Join(jDir, now.In(cstZone).Format(time.DateOnly)+".json")
	b, _ := json.Marshal([]WANAssignment{{At: now.Unix() - 120, Redial: true, NewIP: true, IP: "203.0.113.5"}})
	_ = os.WriteFile(dayFile, b, 0o600)
	resp := CollectWANEvents(context.Background(), now, h, jDir, &model.WANAddressSummary{
		Since:    now.Unix() - 90000,
		Observed: now,
	})
	if !resp.AssignmentsKnown || len(resp.Events) == 0 {
		t.Fatalf("CollectWANEvents = %+v", resp)
	}
}

func TestNikkiConfigAndDNSStreamAndHelpers(t *testing.T) {
	// Nikki rule sanitization & rendering
	orig := []byte("mode: rule\nnikki-rules:\n  - DOMAIN,old.example,DIRECT\nlog-level: info\n")
	sum := sha256.Sum256(orig)
	ver := hex.EncodeToString(sum[:8])

	if _, err := RenderNikkiRules(orig, []string{"badrule"}, ver); err == nil {
		t.Fatal("expected error for rule missing comma")
	}
	if _, err := RenderNikkiRules(orig, []string{"DOMAIN,a.example,DIRECT\nX"}, ver); err == nil {
		t.Fatal("expected error for control chars")
	}
	if _, err := RenderNikkiRules(orig, []string{"DOMAIN,a.example,DIRECT"}, ""); err == nil {
		t.Fatal("expected error for missing version")
	}
	if _, err := RenderNikkiRules(orig, []string{"DOMAIN,a.example,DIRECT"}, "deadbeef"); err == nil {
		t.Fatal("expected version conflict error")
	}
	out, err := RenderNikkiRules(orig, []string{"DOMAIN,a.example,DIRECT", "IP-CIDR,192.0.2.0/24,DIRECT # tag:1", ""}, ver)
	if err != nil || !strings.Contains(string(out), `  - "DOMAIN,a.example,DIRECT"`) || !strings.Contains(string(out), `  - "IP-CIDR,192.0.2.0/24,DIRECT # tag:1"`) || !strings.Contains(string(out), "log-level: info") {
		t.Fatalf("RenderNikkiRules replace = %q err=%v", string(out), err)
	}
	for _, bad := range []string{"DOMAIN,a.example\u0085,DIRECT", "DOMAIN,a.example\u2028,DIRECT", "DOMAIN,a.example\u2029,DIRECT", "DOMAIN,a.example\t,DIRECT"} {
		if _, err := RenderNikkiRules(orig, []string{bad}, ver); err == nil {
			t.Fatalf("expected error for control/line-separator rule %q", bad)
		}
	}
	// Empty rules + missing header append
	noHdr := []byte("mode: rule\n")
	s2 := sha256.Sum256(noHdr)
	outEmpty, err := RenderNikkiRules(noHdr, nil, hex.EncodeToString(s2[:8]))
	if err != nil || !strings.Contains(string(outEmpty), "nikki-rules: []") {
		t.Fatalf("RenderNikkiRules empty append = %q err=%v", string(outEmpty), err)
	}

	// ReadNikkiMixedProxyURL with stub uci
	binDir := t.TempDir()
	installGatewayStub(t, binDir, "uci", `
case "$3" in
  nikki.mixin.mixed_port) echo "7891" ;;
  nikki.@authentication\[0\].username) echo "labuser" ;;
  nikki.@authentication\[0\].password) echo "labpass" ;;
esac
`)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	u, err := ReadNikkiMixedProxyURL()
	if err != nil || u.Host != "127.0.0.1:7891" || u.User.Username() != "labuser" {
		t.Fatalf("ReadNikkiMixedProxyURL = %v err=%v", u, err)
	}
	installGatewayStub(t, binDir, "uci", `echo "99999"`)
	if _, err := ReadNikkiMixedProxyURL(); err == nil {
		t.Fatal("expected invalid port error")
	}

	// DNSObserver
	obs := NewDNSObserver()
	var slotCalls int
	obs.Attach(func(idx int, slot DNSSlot, cursor uint64) { slotCalls++ })
	now := time.Now().Truncate(time.Second)

	// Unwatched: updates stats only
	obs.Record(now, now, "1", "192.0.2.10", "02:00:00:00:00:10", []string{"query[A]", "a.example", "from", "192.0.2.10"})
	obs.Record(now, now, "1", "192.0.2.10", "02:00:00:00:00:10", []string{"cached", "a.example", "is", "198.51.100.1"})

	// Watched: records full lifecycle
	obs.Watch(now)
	if !obs.Watched(now) {
		t.Fatal("expected Watched=true")
	}
	obs.Record(now, now, "2", "192.0.2.10", "02:00:00:00:00:10", []string{"query[A]", "b.example", "from", "192.0.2.10"})
	obs.Record(now, now, "2", "192.0.2.10", "02:00:00:00:00:10", []string{"forwarded", "b.example", "to", "198.51.100.53"})
	obs.Record(now, now, "2", "192.0.2.10", "02:00:00:00:00:10", []string{"reply", "b.example", "is", "203.0.113.10"})

	obs.Record(now, now, "3", "192.0.2.10", "02:00:00:00:00:10", []string{"query[AAAA]", "nx.example", "from", "192.0.2.10"})
	obs.Record(now, now, "3", "192.0.2.10", "02:00:00:00:00:10", []string{"reply", "nx.example", "is", "NXDOMAIN"})

	obs.Record(now, now, "4", "192.0.2.10", "02:00:00:00:00:10", []string{"query[A]", "local.example", "from", "192.0.2.10"})
	obs.Record(now, now, "4", "192.0.2.10", "02:00:00:00:00:10", []string{"DHCP", "local.example", "is", "192.0.2.20"})

	obs.Record(now, now, "5", "192.0.2.10", "02:00:00:00:00:10", []string{"query[AAAA]", "nd.example", "from", "192.0.2.10"})
	obs.Record(now, now, "5", "192.0.2.10", "02:00:00:00:00:10", []string{"cached", "nd.example", "is", "NODATA-IPv6"})

	evs, next, _, gaps := obs.Page(0, 2)
	if len(evs) != 2 || next == 0 || len(gaps) == 0 || gaps[len(gaps)-1].Reason != "limit" {
		t.Fatalf("Page limit mismatch: len=%d next=%d gaps=%+v", len(evs), next, gaps)
	}
	// Reset when after > next
	evsReset, _, _, _ := obs.Page(next+50, 10)
	if len(evsReset) != 4 {
		t.Fatalf("Page reset len = %d want 4", len(evsReset))
	}
	obs.Gap(now, now.Add(-time.Second), "truncated")
	stats := obs.Stats(now)
	if stats.Queries != 5 || stats.Forwarded != 1 || stats.Cached < 1 || stats.Local != 1 || stats.NXDomain != 1 {
		t.Fatalf("DNSStats = %+v", stats)
	}

	// Helpers & SelectFallbackWANServers
	if MapSlice[int, int](nil, func(x int) int { return x }) != nil {
		t.Fatal("MapSlice(nil) should be nil")
	}
	ms := MapSlice([]int{1, 2}, func(x int) int { return x * 2 })
	if len(ms) != 2 || ms[1] != 4 {
		t.Fatalf("MapSlice = %v", ms)
	}
	v := 5
	if p := Ptr(&v, func(x *int) *int { y := *x + 1; return &y }); p == nil || *p != 6 {
		t.Fatalf("Ptr = %v", p)
	}
	if Ptr[int, int](nil, nil) != nil || SlicePtr[int, int](nil, nil) != nil {
		t.Fatal("Ptr/SlicePtr(nil) should be nil")
	}
	if sp := SlicePtr(&v, func(x *int) []int { return []int{*x} }); len(sp) != 1 || sp[0] != 5 {
		t.Fatalf("SlicePtr = %v", sp)
	}
	if ErrOnly(1, errors.New("e")) == nil {
		t.Fatal("ErrOnly should return err")
	}
	if m, sec := FindControl([]string{"a", "b"}, func(s string) (string, int64, bool) {
		return "pause", 60, s == "b"
	}); m != "pause" || sec != 60 {
		t.Fatalf("FindControl = %q %d", m, sec)
	}
	if m, sec := FindControl([]string{"a"}, func(string) (string, int64, bool) { return "", 0, false }); m != "" || sec != 0 {
		t.Fatalf("FindControl miss = %q %d", m, sec)
	}

	// ReadFixedFile & cappedBuffer
	fdir := t.TempDir()
	fp := filepath.Join(fdir, "f.txt")
	_ = os.WriteFile(fp, []byte("hello"), 0o600)
	if b, err := ReadFixedFile(fp, 10); err != nil || string(b) != "hello" {
		t.Fatalf("ReadFixedFile ok: %v %q", err, string(b))
	}
	if _, err := ReadFixedFile(fp, 2); err == nil {
		t.Fatal("expected size limit error")
	}
	sym := filepath.Join(fdir, "sym")
	_ = os.Symlink(fp, sym)
	if _, err := ReadFixedFile(sym, 10); err == nil {
		t.Fatal("expected symlink rejection")
	}
	stopped := false
	cb := &cappedBuffer{max: 4, stop: func() { stopped = true }}
	_, _ = cb.Write([]byte("ab"))
	_, _ = cb.Write([]byte("cdef"))
	if !cb.overflow || !stopped {
		t.Fatal("expected cappedBuffer overflow + stop")
	}

	// SelectFallbackWANServers & NewWANClient
	_ = NewWANClient(2, &TrafficMeter{})
	eastSite := config.SpeedTestConfig{ServerID: "3633", PreferredRegions: []string{"hangzhou"}}
	sPrimary := &speedtest.Server{ID: "3633", Sponsor: "China Telecom", Name: "Shanghai"}
	sCampus := &speedtest.Server{ID: "100", Sponsor: "Demo University", Name: "Campus"}
	sEastCT := &speedtest.Server{ID: "101", Sponsor: "China Telecom", Name: "Hangzhou"}
	sOtherCT := &speedtest.Server{ID: "102", Sponsor: "China Telecom", Name: "Chengdu"}
	sUnicom := &speedtest.Server{ID: "103", Sponsor: "China Unicom", Name: "Beijing"}
	sOther := &speedtest.Server{ID: "104", Sponsor: "CloudNet", Name: "Shenzhen"}
	if got := SelectFallbackWANServers(speedtest.Servers{sPrimary, sCampus, sEastCT, sOtherCT}, eastSite, "China Telecom"); len(got) != 1 || got[0].ID != "101" {
		t.Fatalf("SelectFallbackWANServers east telecom = %v", got)
	}
	if got := SelectFallbackWANServers(speedtest.Servers{sCampus, sOtherCT, sUnicom}, eastSite, "China Telecom"); len(got) != 1 || got[0].ID != "102" {
		t.Fatalf("SelectFallbackWANServers any telecom = %v", got)
	}
	if got := SelectFallbackWANServers(speedtest.Servers{sCampus, sUnicom, sOther}, eastSite, "China Telecom"); len(got) != 1 || got[0].ID != "103" {
		t.Fatalf("SelectFallbackWANServers major ISP = %v", got)
	}
	if got := SelectFallbackWANServers(speedtest.Servers{sCampus, sOther}, eastSite, "China Telecom"); len(got) != 1 || got[0].ID != "104" {
		t.Fatalf("SelectFallbackWANServers non-campus = %v", got)
	}
	if got := SelectFallbackWANServers(speedtest.Servers{sCampus}, eastSite, "China Telecom"); len(got) != 1 || got[0].ID != "100" {
		t.Fatalf("SelectFallbackWANServers campus fallback = %v", got)
	}
}
