package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

const inventoryFirewall = `firewall.demo=redirect
firewall.demo.src='wan'
firewall.demo.dest='lan'
firewall.demo.proto='tcp'
firewall.demo.src_dport='8443'
firewall.demo.dest_ip='192.0.2.42'
firewall.demo.dest_port='443'
firewall.v6=rule
firewall.v6.src='wan'
firewall.v6.target='ACCEPT'
firewall.v6.family='ipv6'
firewall.v6.proto='udp'
firewall.v6.dest_port='5353'
firewall.ignored=redirect
firewall.ignored.src='lan'
firewall.ignored.proto='tcp'
firewall.ignored.dest_port='8888'
`
const inventoryNFT = `table inet fw4 {
 chain dstnat {
  type nat hook prerouting priority dstnat; policy accept;
  iifname "br-lan" jump reflection
  iifname "pppoe-wan" jump dstnat_wan
 }
 chain dstnat_wan {
  meta nfproto ipv4 tcp dport 8443 counter packets 3 bytes 240 dnat ip to 192.0.2.42:443 comment "!fw4: fixture"
  jump upnp
  udp dport 9001 dnat ip to 192.0.2.45
 }
 chain upnp {
  udp dport 9000 dnat ip to 192.0.2.43:9002
 }
 chain reflection {
  tcp dport 3333 dnat ip to 192.0.2.55:33
 }
 chain unused {
  tcp dport 4040 dnat ip to 192.0.2.55:44
 }
 chain input {
  type filter hook input priority filter; policy drop;
  ct state vmap { established : accept, related : accept }
  iifname "pppoe-wan" jump input_wan
 }
 chain input_wan {
  meta nfproto ipv6 udp dport 5353 counter packets 0 bytes 0 accept
 }
}`
const inventoryDHCP = `dhcp.lan=dhcp
dhcp.lan.interface='lab'
dhcp.lan.start='32'
dhcp.lan.limit='16'
dhcp.lan.leasetime='6h'
dhcp.sleeping=host
dhcp.sleeping.name='Unseen example'
dhcp.sleeping.mac='02:00:00:00:00:01'
dhcp.sleeping.ip='192.0.2.11'
dhcp.duplicate=host
dhcp.duplicate.mac='02:00:00:00:00:02'
dhcp.duplicate.ip='192.0.2.12'
`

func TestInventoryGETHandlers(t *testing.T) {
	a := &Agent{}
	tools := a.toolbox()
	failed := false
	tools.run = func(_ context.Context, c toolCmd) ([]byte, error) {
		if c.Timeout <= 0 || c.MaxOut <= 0 {
			t.Fatal("unbounded command", c)
		}
		switch c.Name + " " + strings.Join(c.Args, " ") {
		case "uci -X show dhcp":
			return []byte(inventoryDHCP), nil
		case "uci -X show upnpd":
			return []byte("upnpd.config=upnpd\nupnpd.config.enabled='1'"), nil
		case "uci -X show firewall":
			return []byte(inventoryFirewall), nil
		case "ip -4 neigh show dev br-lan":
			return []byte("192.0.2.14 dev br-lan lladdr 02:00:00:00:00:04 STALE\n192.0.2.15 dev br-lan lladdr 02:00:00:00:00:05 REACHABLE"), nil
		case "nft -n list ruleset":
			if failed {
				return nil, errors.New("fixture failed")
			}
			return []byte(inventoryNFT), nil
		case "ubus call network.interface.wan status":
			return []byte(`{"up":true,"l3_device":"pppoe-wan","ipv4-address":[{"address":"198.51.100.1"}]}`), nil
		case "ubus call network.interface dump":
			return []byte(`{"interface":[{"interface":"lab","ipv4-address":[{"address":"192.0.2.1","mask":24}]}]}`), nil
		default:
			t.Fatal("unexpected command", c)
			return nil, nil
		}
	}
	tools.readLeases = func(path string) ([]byte, error) {
		if failed {
			return nil, os.ErrNotExist
		}
		switch path {
		case "/tmp/dhcp.leases":
			return []byte("0 02:00:00:00:00:03 192.0.2.12 rival *\n0 02:00:00:00:00:08 192.0.2.18 active *\n1 02:00:00:00:00:09 192.0.2.19 expired *"), nil
		case "/var/run/miniupnpd.leases":
			return []byte("UDP:9000:192.0.2.43:9002:0:private description"), nil
		default:
			t.Fatal("unexpected path", path)
			return nil, nil
		}
	}
	mux := http.NewServeMux()
	(observeRoutes{a}).register(mux)
	get := func(path string, dst any) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private description") {
			t.Fatal("unexpected lease metadata")
		}
	}
	var x exposureView
	get("/api/v1/gateway/exposure", &x)
	if len(x.Entries) != 4 || !x.Sources["kernel"] {
		t.Fatal(x)
	}
	for _, r := range x.Entries {
		if r.Source == "kernel" {
			if r.Consistency != "mismatch" || r.ExternalPort != "9001" {
				t.Fatal(r)
			}
		} else if r.Consistency != "match" {
			t.Fatal(r)
		}
	}
	var ledger dhcpLedger
	get("/api/v1/dhcp/ledger", &ledger)
	if len(ledger.Pools) != 1 || ledger.Pools[0] != (dhcpPool{Interface: "lab", Start: "192.0.2.32", End: "192.0.2.47", Lease: "6h"}) || len(ledger.Entries) != 6 {
		t.Fatal(ledger)
	}
	if ledger.Entries[0].Kind != "conflict" || ledger.Entries[1].Kind != "conflict" || ledger.Entries[2].LastSeen != 0 {
		t.Fatal(ledger.Entries)
	}
	for _, r := range ledger.Entries {
		switch r.IP {
		case "192.0.2.11":
			if r.Kind != "static" || r.Name != "Unseen example" || r.Expires != nil {
				t.Fatal(r)
			}
		case "192.0.2.14":
			if r.Kind != "observed" || r.LastSeen != 0 {
				t.Fatal(r)
			}
		case "192.0.2.15":
			if r.Kind != "observed" || r.LastSeen == 0 {
				t.Fatal(r)
			}
		case "192.0.2.18":
			if r.Kind != "dynamic" || r.Expires == nil || *r.Expires != 0 {
				t.Fatal(r)
			}
		}
	}
	if code, _ := ledger.checkPin("192.0.2.18", "02:00:00:00:00:09"); code != 409 {
		t.Fatal("dynamic owner ignored")
	}
	if code, _ := ledger.checkPin("192.0.2.18", "02:00:00:00:00:08"); code != 0 {
		t.Fatal("same owner blocked")
	}
	failed = true
	get("/api/v1/gateway/exposure", &x)
	if x.Sources["kernel"] || x.Sources["upnp"] || len(x.Entries) != 2 || x.Entries[0].Consistency != "unknown" {
		t.Fatal(x)
	}
	get("/api/v1/dhcp/ledger", &ledger)
	if code, _ := ledger.checkPin("192.0.2.19", "02:00:00:00:00:09"); code != 503 {
		t.Fatal("missing source permitted write")
	}
	for _, p := range []string{"/api/v1/gateway/exposure", "/api/v1/dhcp/ledger", "/api/v1/gateway/wan-events"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", p, nil))
		if w.Code != 405 {
			t.Fatal(p, w.Code)
		}
	}
}

func TestUPnPEmptyUnreadableAndIncomplete(t *testing.T) {
	d := upnpDeps{uci: func(string) string { return "" }, read: func(string) ([]byte, error) { return nil, nil }}
	if s := d.status(); !s.Known || len(s.Leases) != 0 {
		t.Fatal(s)
	}
	d.read = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	if s := d.status(); !s.Known || len(s.Leases) != 0 {
		t.Fatal("disabled daemon without a lease file must read as a known empty list")
	}
	d.uci = func(k string) string {
		if k == "upnpd.config.enabled" {
			return "1"
		}
		return ""
	}
	if d.status().Known {
		t.Fatal("missing lease file treated as empty while enabled")
	}
	d.uci = func(string) string { return "" }
	d.read = func(string) ([]byte, error) { return []byte("TCP:9000:192.0.2.90:90:0:example\nmalformed"), nil }
	if s := d.status(); s.Known || len(s.Leases) != 1 {
		t.Fatal(s)
	}
}

func TestLedgerReservationMovesAndMultiMAC(t *testing.T) {
	secs, ok := inventoryConfig([]byte(inventoryDHCP+"dhcp.multi=host\ndhcp.multi.ip='192.0.2.90'\ndhcp.multi.mac='02:00:00:00:00:0a' '02:00:00:00:00:0b'"), "dhcp")
	if !ok {
		t.Fatal("config")
	}
	ledger := buildLedger(secs, nil, []byte("0 02:00:00:00:00:01 192.0.2.80 old *"), nil, 100)
	count := 0
	for _, r := range ledger.Entries {
		if r.Kind == "conflict" {
			count++
		}
	}
	if count != 4 {
		t.Fatal(ledger)
	}
}

func TestProbeEventsAndHourlyRestore(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	base := now.Unix() - 1000
	h := NewHealthHistory(t.TempDir(), false)
	var events []string
	for _, p := range []wanObservation{{At: base, OK: true}, {At: base + 15, OK: false}, {At: base + 30, OK: false}, {At: base + 45, OK: true}, {At: base + 60, OK: false}, {At: base + 75, OK: false}, {At: base + 180, OK: false}, {At: base + 195, OK: true}} {
		h.probes.record(p, func(e wanTimelineEvent) { events = append(events, e.Kind) })
	}
	if !reflect.DeepEqual(events, []string{"failure", "recovered", "failure", "interrupted", "gap"}) {
		t.Fatal(events)
	}
	got := probeEvents(h.probes.snapshot(), base, base+195)
	if len(got) != 3 || got[0].Start != base+15 || got[0].End != base+45 || got[1].EndState != "missing" || got[2].Kind != "gap" || got[2].Start != base+90 {
		t.Fatal(got)
	}
	// A single post-gap failure cannot extend the previous incident.
	if got := probeEvents(nil, base, base+195); len(got) != 1 || got[0].Kind != "gap" {
		t.Fatal(got)
	}
	h.persist(true)
	restored := NewHealthHistory(filepath.Dir(h.hourPath), false)
	if !reflect.DeepEqual(restored.probes.snapshot(), h.probes.snapshot()) {
		t.Fatal("lost probe evidence")
	}
}

func TestPingQualityWindows(t *testing.T) {
	dir := t.TempDir()
	h := NewHealthHistory(dir, false)
	now := time.Now()
	h.recordPing("cn", now.Add(-25*time.Hour), 80, pingOK)
	h.recordPing("cn", now.Add(-61*time.Minute), 99, pingOK)
	for i, x := range []struct {
		ms    float64
		state string
	}{{10, pingOK}, {14, pingOK}, {0, pingTimeout}, {22, pingOK}, {0, pingUnavailable}, {95, pingOK}} {
		h.recordPing("cn", now.Add(time.Duration(-6+i)*30*time.Second), x.ms, x.state)
	}
	h.persist(true)
	h = NewHealthHistory(dir, false)
	for window, n := range map[string]int{"1h": 5, "1d": 6, "1w": 7, "1m": 7} {
		all := h.quality(now, window)
		q := all[0]
		if q.Measured != n || q.Lost != 1 || q.P95 == nil || q.Jitter == nil || *q.Jitter != 4 || *q.LossPct != round1(100/float64(n)) {
			t.Fatal(window, q)
		}
		if (window == "1h" && *q.P95 != 95) || (window != "1h" && *q.P95 != 99) {
			t.Fatal(window, q)
		}
		if all[1].LossPct != nil || all[1].P95 != nil || all[1].Jitter != nil {
			t.Fatal("missing target fabricated measurements")
		}
	}
}

func TestWANEventPrivacyAndRestart(t *testing.T) {
	now := time.Now()
	a := &Agent{life: agentLifecycle{cfg: Config{DataDir: t.TempDir()}}, sub: agentSubsystems{health: &HealthHistory{}}}
	var emitted []string
	dir := filepath.Join(a.life.cfg.DataDir, wanJournalName)
	audit := func(e wanTimelineEvent) { emitted = append(emitted, e.Kind) }
	j := wanJournal{dir: dir, audit: audit}
	e := wanAssignment{IP: "192.0.2.10", Session: "fixture-session-one", Prefix: "2001:db8:123::/56"}
	if _, err := j.observe(now.Add(-time.Minute), e); err != nil {
		t.Fatal(err)
	}
	j = wanJournal{dir: dir, audit: audit}
	if _, err := j.observe(now.Add(-45*time.Second), e); err != nil || len(emitted) != 0 {
		t.Fatal("restart recorded", err, emitted)
	}
	e.IP, e.Session, e.Prefix = "192.0.2.20", "fixture-session-two", "2001:db8:124::/56"
	if _, err := j.observe(now.Add(-30*time.Second), e); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(emitted, []string{"redial", "ipv4", "prefix"}) {
		t.Fatal(emitted)
	}
	payload, _ := json.Marshal((gatewayBridge{a}).wanEvents(context.Background(), now))
	for _, secret := range []string{"192.0.2.", "2001:db8:", "fixture-session"} {
		if strings.Contains(string(payload), secret) {
			t.Fatal("private WAN identifier leaked")
		}
	}
	for _, kind := range emitted {
		if !strings.Contains(string(payload), `"kind":"`+kind+`"`) {
			t.Fatal(string(payload))
		}
	}
}

func TestAuditQueryTextPagination(t *testing.T) {
	now := time.Now().UnixMilli()
	a := &Agent{}
	l := a.toolbox().audit
	l.ring = []AuditEvent{
		{ID: "1", Ts: now - 3, Category: "wan", Level: "notice", Summary: "Lab device"},
		{ID: "2", Ts: now - 2, Category: "wan", Level: "warn", Fields: map[string]string{"target": "lab-example"}},
		{ID: "3", Ts: now - 1, Category: "wan", Level: "warn", Fields: map[string]string{"LabField": "observed"}},
		{ID: "4", Ts: now, Category: "wan", Level: "warn", Summary: "unrelated"},
	}
	mux := http.NewServeMux()
	(auditRoutes{a}).register(mux)
	var p auditPage
	for i, path := range []string{"/api/v1/audit?q=LaB&category=wan&limit=2", "/api/v1/audit?q=LaB&category=wan&limit=2&before=2"} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		p = auditPage{}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal(w.Body.String())
		}
		if p.Counts["warn"] != 2 || p.Counts["notice"] != 1 || (i == 0 && (len(p.Events) != 2 || p.Next != "2")) || (i == 1 && (len(p.Events) != 1 || p.Events[0].ID != "1")) {
			t.Fatal(i, p)
		}
	}
}

func TestStaticPinRejectsObservedAddressBeforeStaging(t *testing.T) {
	installTestSite(t)
	a := &Agent{}
	ts := a.toolbox()
	ts.readLeases = func(string) ([]byte, error) { return []byte{}, nil }
	ts.run = func(_ context.Context, c toolCmd) ([]byte, error) {
		switch c.Name {
		case "uci":
			if strings.Join(c.Args, " ") == "-X show dhcp" {
				return []byte(inventoryDHCP), nil
			}
		case "ip":
			return []byte("192.0.2.244 dev br-lan lladdr 02:00:00:00:00:04 STALE"), nil
		}
		t.Fatal("unexpected command", c)
		return nil, nil
	}
	mux := http.NewServeMux()
	(devicesRoutes{a}).registerStaticDHCP(mux, func(string, int64) ([]byte, error) { return []byte("config dhcp 'lab'"), nil })
	request := func(target string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/v1/dhcp/static", strings.NewReader(`{"pin":true,"ip":"`+target+`","mac":"02:00:00:00:00:05"}`)))
		return w.Code
	}
	if code := request("192.0.2.244"); code != 409 {
		t.Fatal(code)
	}
	ts.readLeases = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	if code := request("192.0.2.243"); code != 503 {
		t.Fatal(code)
	}
}
func TestAssignmentCoverageAndProbeCoverageAreIndependent(t *testing.T) {
	h := NewHealthHistory(t.TempDir(), false)
	t0 := time.Now().Unix() - 300
	h.noteAssignment(t0, true)
	h.noteAssignment(t0+30, false)
	h.noteAssignment(t0+90, true)
	h.noteAssignment(t0+120, true)
	h.persist(true)
	h = NewHealthHistory(filepath.Dir(h.hourPath), false)
	want := []wanTimelineEvent{{Kind: "gap", Source: "netifd", Start: t0 + 30, End: t0 + 90, EndState: ""}, {Kind: "gap", Source: "netifd", Start: t0 + 165, End: t0 + 190, EndState: ""}}
	if got := h.assignmentGaps(t0, t0+190); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestKernelExposureSplitsProtocolSet(t *testing.T) {
	got := expandProtoSet(`iifname "wan" meta l4proto { tcp, udp } th dport 8443 counter dnat ip to 192.0.2.10:443`)
	if len(got) != 2 || !strings.Contains(got[0], "meta l4proto tcp th dport") || !strings.Contains(got[1], "meta l4proto udp th dport") {
		t.Fatal(got)
	}
	for i, want := range []string{"tcp", "udp"} {
		r, ok := kernelEntry(got[i], "prerouting", "inet")
		if !ok || r.Protocol != want || r.ExternalPort != "8443" || r.Target != "192.0.2.10" {
			t.Fatal(r, ok)
		}
	}
}

func TestNotifyDialRefusesRouterLocalTargets(t *testing.T) {
	for addr, blocked := range map[string]bool{
		"127.0.0.1:2019": true, "[::1]:80": true, "169.254.1.1:80": true, "0.0.0.0:80": true, "[::ffff:127.0.0.1]:80": true,
		"192.0.2.7:443": false, "192.168.1.20:8123": true,
	} {
		if err := notifyDialControl("tcp", addr, nil); (err != nil) != blocked {
			t.Fatal(addr, err)
		}
	}
}

func TestWANJournalLoadKeepsChangeHook(t *testing.T) {
	called := false
	j := wanJournal{dir: t.TempDir(), onChange: func() { called = true }}
	if err := j.load(time.Now()); err != nil {
		t.Fatal(err)
	}
	if j.onChange == nil {
		t.Fatal("load dropped the address change hook")
	}
	j.onChange()
	if !called {
		t.Fatal("hook not preserved")
	}
}

func TestKernelExposureResolvesInterfaceSetsAndVerdictMaps(t *testing.T) {
	rules := `table inet fw4 {
	chain input {
		type filter hook input priority filter; policy drop;
		ct state vmap { established : accept, related : accept }
		iifname "pppoe-wan" tcp dport 8897 counter accept
	}
}
table inet proxy {
	set lan_inbound_device {
		type ifname
		elements = { "br-lan" }
	}
	chain mangle_prerouting {
		type filter hook prerouting priority mangle; policy accept;
		iifname @lan_inbound_device meta l4proto vmap { tcp : continue, udp : jump lan_tun }
	}
	chain lan_tun {
		meta l4proto udp counter return
	}
}`
	rows, known := kernelExposure([]byte(rules), "pppoe-wan")
	if !known || len(rows) != 1 || rows[0].ExternalPort != "8897" {
		t.Fatal(rows, known)
	}
	if _, known = kernelExposure([]byte(strings.Replace(rules, `elements = { "br-lan" }`, "", 1)), "pppoe-wan"); known {
		t.Fatal("unresolved interface set treated as known")
	}
	if _, known = kernelExposure([]byte(strings.Replace(rules, "tcp : continue", "tcp : accept", 1)), "pppoe-wan"); !known {
		t.Fatal("LAN-only verdict map must not matter")
	}
	negated := strings.Replace(rules, `iifname "pppoe-wan" tcp dport 8897 counter accept`, `iifname != "tailscale0*" udp dport 41641 counter accept`, 1)
	if rows, known = kernelExposure([]byte(negated), "pppoe-wan"); !known || len(rows) != 1 || rows[0].ExternalPort != "41641" {
		t.Fatal("negated interface must still apply to WAN", rows, known)
	}
	wan := strings.Replace(strings.Replace(rules, `"br-lan"`, `"pppoe-wan"`, 1), "tcp : continue", "tcp : accept", 1)
	if _, known = kernelExposure([]byte(wan), "pppoe-wan"); known {
		t.Fatal("accepting verdict map on WAN treated as known")
	}
}
