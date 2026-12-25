package policy

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/safeops"
)

func installStubBin(t *testing.T, dir, name, script string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatalf("write stub %s: %v", name, err)
	}
	return p
}

func TestCollectIoTMACsAndConverters(t *testing.T) {
	if got := CollectIoTMACsFrom(nil); got != nil {
		t.Fatalf("CollectIoTMACsFrom(nil) = %v, want nil", got)
	}
	ctlEmpty := &ControlPlane{}
	if got := CollectIoTMACsFrom(ctlEmpty); got != nil {
		t.Fatalf("CollectIoTMACsFrom(no devices) = %v, want nil", got)
	}

	topo := Topology{
		LAN:    "br-lan",
		Immune: []string{"02:00:00:00:00:99"},
	}
	roles := map[string]string{
		"02:00:00:00:00:0b": "iot",
		"02:00:00:00:00:0A": "iot",
		"02:00:00:00:00:99": "iot", // immune
		"02:00:00:00:00:0c": "lan", // non-iot
		"invalid-mac":       "iot", // invalid
	}
	got := CollectIoTMACs(roles, topo)
	want := []string{"02:00:00:00:00:0a", "02:00:00:00:00:0b"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("CollectIoTMACs = %v, want %v", got, want)
	}

	dir := t.TempDir()
	db := NewDeviceBookAt(filepath.Join(dir, "devices.json"))
	if err := db.SetRole("02:00:00:00:00:12", "iot"); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	if err := db.SetRole("02:00:00:00:00:11", "iot"); err != nil {
		t.Fatalf("SetRole: %v", err)
	}
	ctl := &ControlPlane{Devices: db, topology: testTopology}
	fromCtl := CollectIoTMACsFrom(ctl)
	if len(fromCtl) != 2 || fromCtl[0] != "02:00:00:00:00:11" || fromCtl[1] != "02:00:00:00:00:12" {
		t.Fatalf("CollectIoTMACsFrom = %v", fromCtl)
	}

	cm := ConvertMap(map[string]int{"a": 1, "b": 2}, func(v int) int { return v * 10 })
	if cm["a"] != 10 || cm["b"] != 20 {
		t.Fatalf("ConvertMap = %v", cm)
	}
	cs := ConvertSlice([]int{1, 2, 3}, func(v int) int { return v + 1 })
	if len(cs) != 3 || cs[0] != 2 || cs[2] != 4 {
		t.Fatalf("ConvertSlice = %v", cs)
	}
}

func TestReconcileZBFAndRunReconciler(t *testing.T) {
	var applyMu, mu sync.Mutex
	rules := []ZoneFirewallRule{
		{ID: "r1", SrcZone: "iot", DstZone: "vpn", Action: "block", Enabled: true},
		{ID: "r2", SrcZone: "iot", DstZone: "internal", Action: "block", Enabled: false},
	}
	lastKey := ""
	applied, msg, out := ReconcileZBF(
		context.Background(),
		&applyMu,
		&mu,
		&rules,
		&lastKey,
		func() []string { return []string{"02:00:00:00:00:21", "02:00:00:00:00:22"} },
		func(ctx context.Context, rs []ZoneFirewallRule, macs []string) (bool, string, map[string]bool) {
			return true, "ok", map[string]bool{"r1": true}
		},
		func(r *ZoneFirewallRule, m map[string]bool) {
			r.KernelEnforced = m[r.ID]
		},
	)
	if !applied || msg != "ok" || len(out) != 2 || !out[0].KernelEnforced || out[1].KernelEnforced {
		t.Fatalf("ReconcileZBF mismatch: applied=%v msg=%q out=%+v", applied, msg, out)
	}
	if lastKey != "02:00:00:00:00:21,02:00:00:00:00:22" {
		t.Fatalf("lastKey = %q", lastKey)
	}

	ctx, cancel := context.WithCancel(context.Background())
	var refreshed, reconciled atomic.Int32
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunReconciler(
			ctx,
			&mu,
			&lastKey,
			func(context.Context) { refreshed.Add(1) },
			func() []string { return []string{"02:00:00:00:00:21"} },
			func(context.Context) {
				reconciled.Add(1)
				cancel()
			},
		)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("RunReconciler did not exit on context cancel")
	}
	if refreshed.Load() < 1 || reconciled.Load() < 1 {
		t.Fatalf("expected initial refresh & reconcile, got %d/%d", refreshed.Load(), reconciled.Load())
	}
}

func TestWOLAndBroadcastAddrs(t *testing.T) {
	site := testSiteConfig()
	addrs := LANBroadcastAddrs(site)
	if len(addrs) == 0 {
		t.Fatal("expected at least one broadcast addr from site fallback")
	}
	found := false
	for _, a := range addrs {
		if a == "192.0.2.255:9" {
			found = true
		}
	}
	if !found {
		t.Logf("addrs=%v (br-lan may exist on host)", addrs)
	}

	// Nil site with no br-lan returns empty slice or host br-lan.
	emptyAddrs := LANBroadcastAddrs(nil)
	mac, _ := net.ParseMAC("02:00:00:00:02:99")
	if len(emptyAddrs) == 0 {
		if err := SendWOL(nil, mac); err == nil {
			t.Fatal("expected error when no broadcast targets exist")
		}
	}

	// With loopback broadcast target (127.0.0.1/32 -> 127.0.0.1:9) UDP dial+write succeeds locally.
	loopSite := &config.SiteConfig{LANSubnet: "127.0.0.1/32"}
	if err := SendWOL(func() *config.SiteConfig { return loopSite }, mac); err != nil {
		t.Logf("SendWOL loopback returned: %v", err)
	}
}

func TestZBFVariantsAndApplyWithStubNFT(t *testing.T) {
	// Test disabled rules and BlockIoTExternal + nil site fallbacks.
	rules := []ZoneFirewallRule{
		{ID: "zbf-ext-gw-drop", SrcZone: "external", DstZone: "gateway", Action: "block", Enabled: true},
		{ID: "zbf-iot-ext-block", SrcZone: "iot", DstZone: "external", Action: "block", Enabled: true},
		{ID: "zbf-iot-gw-lim", SrcZone: "iot", DstZone: "gateway", Action: "limit", Enabled: true},
		{ID: "zbf-iot-int-block", SrcZone: "iot", DstZone: "internal", Action: "block", Enabled: true},
		{ID: "zbf-disabled", SrcZone: "iot", DstZone: "vpn", Action: "block", Enabled: false},
	}
	flags := SummarizeZoneFlags(rules)
	if !flags.BlockIoTExternal || !flags.LimitIoTGateway || !flags.BlockIoTInternal || flags.BlockIoTVPN {
		t.Fatalf("unexpected flags: %+v", flags)
	}

	macs := []string{"02:00:00:00:02:01"}
	inetNoSite := BuildZBFInetNFT(nil, flags, macs)
	if !strings.Contains(inetNoSite, "fib daddr type local meta l4proto { tcp, udp } th dport { 22, 80, 443, 1080, 4180, 4443, 7890, 7891, 7892, 8080, 8443, 8444, 9090 } counter drop") {
		t.Fatalf("expected dual-stack fib daddr rule:\n%s", inetNoSite)
	}
	if !strings.Contains(inetNoSite, `oifname != "br-lan" ip daddr != 100.64.0.0/10 counter drop`) {
		t.Fatalf("expected BlockIoTExternal rule:\n%s", inetNoSite)
	}
	bridgeNoSite := BuildZBFBridgeNFT(nil, false, macs)
	if strings.Contains(bridgeNoSite, "tcp dport 8123") || !strings.Contains(bridgeNoSite, rfc1918CIDRs) {
		t.Fatalf("unexpected bridge nft without site:\n%s", bridgeNoSite)
	}

	// MarkEnforcedZoneRules with disabled and partial flags.
	enforced := map[string]bool{}
	MarkEnforcedZoneRules(rules, true, false, enforced)
	if !enforced["zbf-iot-ext-block"] || !enforced["zbf-iot-gw-lim"] || enforced["zbf-iot-int-block"] || enforced["zbf-disabled"] {
		t.Fatalf("unexpected enforced map: %v", enforced)
	}

	// Stub nft binary succeeding for all calls.
	binDir := t.TempDir()
	logFile := filepath.Join(binDir, "nft.log")
	installStubBin(t, binDir, "nft", `
echo "ARGS:$*" >> "`+logFile+`"
if [ "$1" = "-f" ]; then
  cat >> "`+logFile+`"
fi
exit 0
`)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))
	site := testSiteConfig()

	// Case 1: No IoT MACs -> cleans tables and reports saved.
	applied, msg, enf := ApplyZoneFirewallNFT(context.Background(), site, true, rules, nil)
	if applied || !strings.Contains(msg, "尚未标记 IoT") || !enf["zbf-ext-gw-drop"] {
		t.Fatalf("no-mac apply mismatch: applied=%v msg=%q enf=%v", applied, msg, enf)
	}

	// Case 2: IoT MACs present, but no active IoT rules -> clears custom rules.
	noIoTRules := []ZoneFirewallRule{
		{ID: "zbf-vpn-int-ok", SrcZone: "vpn", DstZone: "internal", Action: "allow", Enabled: true},
	}
	applied, msg, enf = ApplyZoneFirewallNFT(context.Background(), site, true, noIoTRules, macs)
	if !applied || !strings.Contains(msg, "已清空") || !enf["zbf-vpn-int-ok"] {
		t.Fatalf("empty-rules apply mismatch: applied=%v msg=%q enf=%v", applied, msg, enf)
	}

	// Case 3: Both inet and bridge succeed.
	applied, msg, enf = ApplyZoneFirewallNFT(context.Background(), site, true, rules, macs)
	if !applied || !strings.Contains(msg, "生效") || !enf["zbf-iot-ext-block"] || !enf["zbf-iot-int-block"] {
		t.Fatalf("full apply mismatch: applied=%v msg=%q enf=%v", applied, msg, enf)
	}

	// Case 4: Stub nft fails on bridge stdin but succeeds on inet.
	failDir := t.TempDir()
	installStubBin(t, failDir, "nft", `
if [ "$1" = "-f" ]; then
  BODY="$(cat)"
  case "$BODY" in
    *"table bridge"*)
      echo "bridge error" >&2
      exit 1
      ;;
  esac
fi
exit 0
`)
	t.Setenv("PATH", failDir+":"+os.Getenv("PATH"))
	applied, msg, enf = ApplyZoneFirewallNFT(context.Background(), site, true, rules, macs)
	if applied || !strings.Contains(msg, "bridge: bridge error") || !enf["zbf-iot-ext-block"] || enf["zbf-iot-int-block"] {
		t.Fatalf("partial fail mismatch: applied=%v msg=%q enf=%v", applied, msg, enf)
	}

	// Case 5: Stub nft fails on both inet and bridge.
	failBothDir := t.TempDir()
	installStubBin(t, failBothDir, "nft", `
echo "nft boom" >&2
exit 1
`)
	t.Setenv("PATH", failBothDir+":"+os.Getenv("PATH"))
	applied, msg, enf = ApplyZoneFirewallNFT(context.Background(), site, true, rules, macs)
	if applied || !strings.Contains(msg, "inet: nft boom") || !strings.Contains(msg, "bridge: nft boom") {
		t.Fatalf("both fail mismatch: applied=%v msg=%q enf=%v", applied, msg, enf)
	}
}

func TestDeviceKernelAndCommandExecution(t *testing.T) {
	// Test RunDeviceCommand with stub binary in PATH.
	binDir := t.TempDir()
	installStubBin(t, binDir, "echo_stdin", `cat; echo ":$1"`)
	installStubBin(t, binDir, "fail_cmd", `echo "bad arg" >&2; exit 2`)
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	out, err := RunDeviceCommand(context.Background(), "hello", "echo_stdin", "world")
	if err != nil || strings.TrimSpace(out) != "hello:world" {
		t.Fatalf("RunDeviceCommand ok = %q err=%v", out, err)
	}
	if _, err := RunDeviceCommand(context.Background(), "", "fail_cmd"); err == nil || !strings.Contains(err.Error(), "bad arg") {
		t.Fatalf("RunDeviceCommand fail = %v", err)
	}

	// DeviceTCBatch
	batch := DeviceTCBatch(map[string]int{"02:00:00:00:00:31": 25}, "999")
	if !strings.Contains(batch, "dst_mac 02:00:00:00:00:31") || !strings.Contains(batch, "rate 25mbit ceil 25mbit") {
		t.Fatalf("DeviceTCBatch unexpected:\n%s", batch)
	}

	// DeviceRoot
	if own, err := DeviceRoot("qdisc noqueue 0: root refcnt 2\n", false); err != nil || own {
		t.Fatalf("DeviceRoot noqueue: own=%v err=%v", own, err)
	}
	if own, err := DeviceRoot("qdisc htb 6a10: root refcnt 2 r2q 100 default 0x999 \nqdisc fq_codel 6a11: parent 6a10:999 \n", false); err != nil || !own {
		t.Fatalf("DeviceRoot owned: own=%v err=%v", own, err)
	}
	if _, err := DeviceRoot("qdisc cake 8001: root refcnt 2\n", false); err == nil {
		t.Fatal("expected error for foreign root qdisc")
	}
	if _, err := DeviceRoot("nothing here\n", false); err == nil {
		t.Fatal("expected error when no root line found")
	}

	// DeviceNFT
	now := time.Unix(1700000000, 0)
	emptyNFT := DeviceNFT(DevicePlan{}, now)
	if strings.Contains(emptyNFT, "chain uplink") {
		t.Fatalf("empty plan should only delete table:\n%s", emptyNFT)
	}
	plan := DevicePlan{
		Down:    map[string]int{"02:00:00:00:00:31": 20},
		Up:      map[string]int{"02:00:00:00:00:31": 10},
		Blocked: []string{"02:00:00:00:00:32"},
		Until:   map[string]int64{"02:00:00:00:00:32": now.Unix() + 60},
	}
	fullNFT := DeviceNFT(plan, now)
	if !strings.Contains(fullNFT, "@capped") || !strings.Contains(fullNFT, "@curfew") || !strings.Contains(fullNFT, "limit rate over 1250000 bytes/second") {
		t.Fatalf("DeviceNFT unexpected:\n%s", fullNFT)
	}
	curfewOnlyNFT := DeviceNFT(DevicePlan{
		Blocked: []string{"02:00:00:00:00:32"},
		Until:   map[string]int64{"02:00:00:00:00:32": now.Unix() + 30},
	}, now)
	if strings.Contains(curfewOnlyNFT, "@capped") || !strings.Contains(curfewOnlyNFT, "ether saddr != @curfew return") {
		t.Fatalf("curfew-only DeviceNFT unexpected:\n%s", curfewOnlyNFT)
	}

	// Stub DeviceCommand for Download, CheckDownload, Uplink, CheckUplink, ApplyDevicePlan.
	var qdiscState string
	qdiscState = "qdisc noqueue 0: root refcnt 2\n"
	var filtersState, tableState, tablesList string
	stub := DeviceCommand(func(ctx context.Context, input, bin string, args ...string) (string, error) {
		key := bin + " " + strings.Join(args, " ")
		switch key {
		case "tc qdisc show dev br-lan":
			return qdiscState, nil
		case "tc qdisc add dev br-lan root handle 6a10: htb default 999 r2q 100":
			qdiscState = "qdisc htb 6a10: root refcnt 2 r2q 100 default 0x999 \nqdisc fq_codel 6a11: parent 6a10:999 \n"
			return "", nil
		case "tc qdisc del dev br-lan root handle 6a10:":
			qdiscState = "qdisc noqueue 0: root refcnt 2\n"
			return "", nil
		case "tc -batch -":
			filtersState = input
			return "", nil
		case "tc filter show dev br-lan parent 6a10:":
			return filtersState, nil
		case "nft -f -":
			if strings.Contains(input, "chain uplink") {
				tableState = input
				tablesList = "table inet " + PolicyTable + "\n"
			} else {
				tableState = ""
				tablesList = ""
			}
			return "", nil
		case "nft list tables":
			return tablesList, nil
		case "nft list table inet " + PolicyTable:
			return tableState, nil
		default:
			return "", nil
		}
	})

	// Nil runner -> ErrUnavailable
	if _, err := ApplyDevicePlan(context.Background(), nil, DevicePlan{}, plan, nil, true, false); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}

	// Apply full plan
	applied, err := ApplyDevicePlan(context.Background(), stub, DevicePlan{}, plan, nil, false, false)
	if err != nil {
		t.Fatalf("ApplyDevicePlan failed: %v", err)
	}

	// Re-apply identical plan (triggers CheckUplink / CheckDownload / Blocked refresh)
	if _, err := ApplyDevicePlan(context.Background(), stub, applied, plan, nil, false, false); err != nil {
		t.Fatalf("re-apply failed: %v", err)
	}

	// Apply up-only unchanged plan to hit CheckUplink branch
	upOnly := DevicePlan{Up: map[string]int{"02:00:00:00:00:31": 10}, Down: map[string]int{"02:00:00:00:00:31": 20}}
	if _, err := ApplyDevicePlan(context.Background(), stub, upOnly, upOnly, nil, false, false); err != nil {
		t.Fatalf("check-only apply failed: %v", err)
	}

	// Clear plan (deletes tc root and nft table)
	if _, err := ApplyDevicePlan(context.Background(), stub, applied, DevicePlan{}, nil, true, false); err != nil {
		t.Fatalf("clear plan failed: %v", err)
	}

	// Download rollback path when tc -batch fails
	failBatch := DeviceCommand(func(ctx context.Context, input, bin string, args ...string) (string, error) {
		key := bin + " " + strings.Join(args, " ")
		switch key {
		case "tc qdisc show dev br-lan":
			return qdiscState, nil
		case "tc qdisc add dev br-lan root handle 6a10: htb default 999 r2q 100":
			qdiscState = "qdisc htb 6a10: root refcnt 2 r2q 100 default 0x999 \nqdisc fq_codel 6a11: parent 6a10:999 \n"
			return "", nil
		case "tc qdisc del dev br-lan root handle 6a10:":
			qdiscState = "qdisc noqueue 0: root refcnt 2\n"
			return "", nil
		case "tc -batch -":
			return "", errors.New("batch fail")
		default:
			return "", nil
		}
	})
	if err := failBatch.Download(context.Background(), map[string]int{"02:00:00:00:00:31": 10}, nil, false); err == nil {
		t.Fatal("expected Download failure when batch fails")
	}

	// CheckUplink / CheckDownload mismatch errors
	badRead := DeviceCommand(func(ctx context.Context, input, bin string, args ...string) (string, error) {
		return "empty", nil
	})
	if err := badRead.CheckDownload(context.Background(), map[string]int{"02:00:00:00:00:31": 10}); err == nil {
		t.Fatal("expected CheckDownload error")
	}
	if err := badRead.CheckUplink(context.Background(), plan); err == nil {
		t.Fatal("expected CheckUplink error for missing blocked")
	}
	if err := badRead.CheckUplink(context.Background(), DevicePlan{Up: map[string]int{"02:00:00:00:00:31": 10}}); err == nil {
		t.Fatal("expected CheckUplink error for missing uplink")
	}
}

func TestDeviceRescueAndPlanHelpers(t *testing.T) {
	dir := t.TempDir()
	ctlPath := filepath.Join(dir, "ctl.json")
	devs := map[string]DevicePolicyRecord{
		"02:00:00:00:00:41": {
			PolicyVersion: DeviceVersion,
			MAC:           "02:00:00:00:00:41",
			Enabled:       true,
			DownMbps:      50,
			UpMbps:        10,
			DailyQuotaGB:  1.0,
			QuotaAction:   "throttle_1m",
			OverrideUntil: time.Now().Unix() + 300,
			UpdatedAt:     100,
		},
	}

	// InitDeviceRescue without journal or savedOwners
	rp, pending, owners, dis := InitDeviceRescue(ctlPath, true, devs, nil)
	if pending || owners != nil || dis != nil || rp == "" {
		t.Fatalf("unexpected idle init: rp=%q pending=%v", rp, pending)
	}

	// DisableDeviceMap
	ds := DeviceControlStore{Devices: DisableDeviceMap(devs)}
	if ds.Devices["02:00:00:00:00:41"].Enabled || ds.Devices["02:00:00:00:00:41"].OverrideUntil != 0 {
		t.Fatalf("DisableDeviceMap did not clear: %+v", ds.Devices)
	}

	// InitRescueFor with saved owners
	var releasePath string
	var releasePending atomic.Bool
	var releaseOwners map[string]DevicePolicyRecord
	idFn := func(d DevicePolicyRecord) DevicePolicyRecord { return d }
	saved := devs
	devsCopy := map[string]DevicePolicyRecord{"02:00:00:00:00:41": devs["02:00:00:00:00:41"]}
	InitRescueFor(&releasePath, &releasePending, &releaseOwners, &devsCopy, &saved, nil, idFn, idFn)
	if !releasePending.Load() || devsCopy["02:00:00:00:00:41"].Enabled {
		t.Fatalf("InitRescueFor did not activate pending rescue")
	}

	// PlanFor + PlanDevicesWithQuota + ValidateGeneric + DeviceValidationError
	now := time.Now()
	plan := PlanFor(
		context.Background(),
		devs,
		nil,
		testSiteConfig,
		func(ctx context.Context, at time.Time, macs []string) (map[string]int64, error) {
			return map[string]int64{"02:00:00:00:00:41": 2_000_000_000}, nil
		},
		now,
		idFn,
	)
	if plan.Status["02:00:00:00:00:41"].State != "override" {
		t.Fatalf("expected override state, got %+v", plan.Status)
	}
	// Query error fallback
	planErr := PlanDevicesWithQuota(
		context.Background(),
		map[string]DevicePolicyRecord{
			"02:00:00:00:00:41": {
				PolicyVersion: DeviceVersion,
				MAC:           "02:00:00:00:00:41",
				Enabled:       true,
				DailyQuotaGB:  1.0,
				QuotaAction:   "block",
			},
		},
		DefaultTopology(testSiteConfig),
		now,
		func(context.Context, time.Time, []string) (map[string]int64, error) {
			return nil, errors.New("db down")
		},
	)
	if !planErr.Status["02:00:00:00:00:41"].QuotaUnknown {
		t.Fatalf("expected QuotaUnknown on query error, got %+v", planErr.Status)
	}
	rec := DevicePolicyRecord{MAC: "02:00:00:00:00:42", DownMbps: -1}
	err := ValidateGeneric(&rec, DefaultTopology(testSiteConfig), idFn, idFn)
	if err == nil || !strings.Contains(err.Error(), "限速范围") {
		t.Fatalf("ValidateGeneric err = %v", err)
	}

	// ApplyPlanFor
	var appliedPlan DevicePlan
	okCmd := DeviceCommand(func(ctx context.Context, input, bin string, args ...string) (string, error) {
		if bin == "tc" && len(args) > 0 && args[0] == "qdisc" && args[1] == "show" {
			return "qdisc noqueue 0: root refcnt 2\n", nil
		}
		return "", nil
	})
	if err := ApplyPlanFor(context.Background(), okCmd, &appliedPlan, DevicePlan{}, devs, &releasePending, releaseOwners, true, false, idFn); err != nil {
		t.Fatalf("ApplyPlanFor: %v", err)
	}

	// ReleaseFor (with real releasePath in temp dir)
	var mu sync.Mutex
	store := DeviceControlStore{Devices: devs}
	releasePending.Store(false)
	rp2 := filepath.Join(dir, "device-policy-release")
	var publishedErr error
	disabledStore := store
	disabledStore.Devices = DisableDeviceMap(store.Devices)
	err = ReleaseFor(
		context.Background(),
		&mu,
		rp2,
		&releasePending,
		&releaseOwners,
		&store,
		&store.ReleaseOwners,
		devs,
		disabledStore,
		func() error { return nil },
		func(context.Context, DevicePlan, bool) error { return nil },
		func(_ DevicePlan, e error) { publishedErr = e },
		DevicePlan{},
	)
	if err != nil || publishedErr != nil || releasePending.Load() {
		t.Fatalf("ReleaseFor err=%v publishedErr=%v pending=%v", err, publishedErr, releasePending.Load())
	}

	// ReleaseFor when kernel fails -> keeps pending true
	err = ReleaseFor(
		context.Background(),
		&mu,
		rp2,
		&releasePending,
		&releaseOwners,
		&store,
		&store.ReleaseOwners,
		devs,
		disabledStore,
		func() error { return errors.New("disk full") },
		func(context.Context, DevicePlan, bool) error { return errors.New("nft fail") },
		func(_ DevicePlan, e error) { publishedErr = e },
		DevicePlan{},
	)
	if err == nil || !releasePending.Load() {
		t.Fatalf("expected failure and releasePending=true, got err=%v", err)
	}

	// ClearFor & ClearDevices
	gate := &Gate{}
	var kernelUnknown atomic.Bool
	// hasCmd = false -> no-op
	if err := ClearDevices(context.Background(), false, gate, func() bool { return false }, func(context.Context) error {
		t.Fatal("should not commit when hasCmd=false")
		return nil
	}); err != nil {
		t.Fatalf("ClearDevices no-op: %v", err)
	}
	// idle -> no-op
	releasePending.Store(false)
	emptyStore := DeviceControlStore{Devices: map[string]DevicePolicyRecord{}}
	committed := false
	err = ClearFor(
		context.Background(), true, gate, &releasePending, &kernelUnknown, 1,
		func() DeviceControlStore { return emptyStore },
		func(s DeviceControlStore) map[string]DevicePolicyRecord { return s.Devices },
		func(s *DeviceControlStore, m map[string]DevicePolicyRecord) { s.Devices = m },
		func(context.Context, DeviceControlStore, DeviceControlStore) error { committed = true; return nil },
		idFn, idFn,
	)
	if err != nil || committed {
		t.Fatalf("expected idle ClearFor no-op: err=%v committed=%v", err, committed)
	}
	// non-idle -> commits disabled map
	err = ClearFor(
		context.Background(), true, gate, &releasePending, &kernelUnknown, 0,
		func() DeviceControlStore { return DeviceControlStore{Devices: devs} },
		func(s DeviceControlStore) map[string]DevicePolicyRecord { return s.Devices },
		func(s *DeviceControlStore, m map[string]DevicePolicyRecord) { s.Devices = m },
		func(_ context.Context, _, next DeviceControlStore) error {
			committed = true
			if next.Devices["02:00:00:00:00:41"].Enabled {
				t.Error("expected disabled device in ClearFor commit")
			}
			return nil
		},
		idFn, idFn,
	)
	if err != nil || !committed {
		t.Fatalf("expected ClearFor commit: err=%v committed=%v", err, committed)
	}
}

func TestRescueCertAndHandlerPaths(t *testing.T) {
	site := testSiteConfig()
	if ip := RescueGatewayIP("192.0.2.1:4443", site); ip != "192.0.2.1" {
		t.Fatalf("RescueGatewayIP explicit = %q", ip)
	}
	if ip := RescueGatewayIP("bad-host", site); ip != "192.0.2.1" {
		t.Fatalf("RescueGatewayIP site fallback = %q", ip)
	}
	if ip := RescueGatewayIP("bad-host", nil); ip != "127.0.0.1" {
		t.Fatalf("RescueGatewayIP default fallback = %q", ip)
	}

	certPath := filepath.Join(t.TempDir(), "rescue.pem")
	cfg := RescueConfig{
		Host:          func() string { return "192.0.2.1:4443" },
		Site:          func() *config.SiteConfig { return site },
		GuardianAlive: func() bool { return true },
	}
	c1, err := RescueCert(certPath, cfg.host(), cfg.site())
	if err != nil || len(c1.Certificate) == 0 {
		t.Fatalf("RescueCert generate: %v", err)
	}
	// Reload cached cert from disk
	c2, err := RescueCert(certPath, cfg.host(), cfg.site())
	if err != nil || len(c2.Certificate) == 0 {
		t.Fatalf("RescueCert reload: %v", err)
	}

	// Handler tests
	st := &safeops.Store{Dir: t.TempDir()}
	h := RescueHandler(st, cfg)

	// Non-TLS forbidden
	req := httptest.NewRequest(http.MethodGet, "http://192.0.2.1:4443/", nil)
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-TLS status = %d, want 403", rec.Code)
	}

	// Valid TLS GET /
	req = httptest.NewRequest(http.MethodGet, "https://192.0.2.1:4443/", nil)
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	req.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "HomeLab 恢复") {
		t.Fatalf("GET / status=%d body=%q", rec.Code, rec.Body.String())
	}

	// 404 on unknown path
	req = httptest.NewRequest(http.MethodGet, "https://192.0.2.1:4443/nope", nil)
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	req.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /nope status=%d want 404", rec.Code)
	}

	// POST /undo bad origin -> 403
	req = httptest.NewRequest(http.MethodPost, "https://192.0.2.1:4443/undo", strings.NewReader("id=abc"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	req.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /undo bad origin status=%d want 403", rec.Code)
	}

	// POST /undo valid origin but no pending -> 409
	req = httptest.NewRequest(http.MethodPost, "https://192.0.2.1:4443/undo", strings.NewReader("id=abc"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://192.0.2.1:4443")
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	req.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("POST /undo no pending status=%d want 409", rec.Code)
	}

	// POST /clear bad origin -> 403
	req = httptest.NewRequest(http.MethodPost, "https://192.0.2.1:4443/clear", nil)
	req.Host = "192.0.2.1:4443"
	req.RemoteAddr = "192.0.2.20:12345"
	req.TLS = &tls.ConnectionState{}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /clear bad origin status=%d want 403", rec.Code)
	}
}
