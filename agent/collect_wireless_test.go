package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"homelab-agent/internal/config"
)

func installWirelessTestEnv(t *testing.T, site *config.SiteConfig, dataDir string) {
	t.Helper()
	prevSite := activeSite()
	prevDataDir := activeDataDir()
	if site != nil {
		site.Normalize()
	}
	setActiveSite(site)
	setActiveDataDir(dataDir)
	t.Cleanup(func() {
		setActiveSite(prevSite)
		setActiveDataDir(prevDataDir)
	})
}

func makeSyntheticWirelessSite(sshKeyPath string) *config.SiteConfig {
	site := &config.SiteConfig{
		GatewayIP: "192.0.2.1",
		LANSubnet: "192.0.2.0/24",
		APNodes: []config.APNode{
			{
				ID:             "ap-main",
				Name:           "Lab Primary AP",
				Model:          "LabAP-AX6000",
				IP:             "192.0.2.10",
				MAC:            "02:00:00:00:00:01",
				SSHHost:        "192.0.2.10",
				SSHUser:        "apadmin",
				SSHKeyPath:     sshKeyPath,
				RadioMACPrefix: "02:00:00:00:00:",
				Radios: []config.APRadioRule{
					{Ifname: "wl0", UplinkNode: "ap-main", Band: "5g", SSID: "LabNet-5G"},
					{Ifname: "wl1", UplinkNode: "ap-main", Band: "2.4g", SSID: "LabNet-2.4G"},
					{Ifname: "wl16", UplinkNode: "ap-main", Band: "iot", SSID: "LabNet-IoT"},
					{IfnamePrefix: "wl2", UplinkNode: "ap-main", Band: "5g", SSID: "LabNet-Guest"},
				},
			},
			{
				ID:             "ap-mesh-1",
				Name:           "Lab Mesh Satellite",
				Model:          "LabAP-Mesh",
				IP:             "192.0.2.11",
				MAC:            "02:00:00:00:01:01",
				IsMesh:         true,
				RadioMACPrefix: "02:00:00:00:01:",
				UplinkNode:     "ap-main",
				UplinkBand:     "5g",
				UplinkSSID:     "Lab-Mesh-Backhaul",
			},
		},
		InfraMACs: []string{
			"02:00:00:00:00:01",
			"02:00:00:00:01:01",
		},
	}
	site.Normalize()
	return site
}

func TestCollectWireless_SSHArgsSecurity(t *testing.T) {
	baseTmp := t.TempDir()
	dataDir := filepath.Join(baseTmp, "agent-data")
	keyPath := filepath.Join(baseTmp, "ap_test_key")
	if err := os.WriteFile(keyPath, []byte("synthetic-key-placeholder"), 0o600); err != nil {
		t.Fatalf("write synthetic key: %v", err)
	}

	site := makeSyntheticWirelessSite(keyPath)
	installWirelessTestEnv(t, site, dataDir)

	script := "iwinfo wl0 info"
	args := apSSHArgs(script, 3)

	expectedSSHDir := filepath.Join(dataDir, "ssh")
	expectedKnownHosts := filepath.Join(expectedSSHDir, "known_hosts")
	expectedControlPrefix := expectedSSHDir + string(filepath.Separator)

	info, err := os.Stat(expectedSSHDir)
	if err != nil {
		t.Fatalf("expected ssh state dir %s to be created: %v", expectedSSHDir, err)
	}
	if !info.IsDir() {
		t.Fatalf("expected %s to be a directory", expectedSSHDir)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("ssh state dir perm = %o, want 0700", perm)
	}

	hasAcceptNew := false
	hasKnownHosts := false
	hasControlPath := false
	hasBatchMode := false
	hasTimeout3 := false
	hasIdentity := false

	for i, arg := range args {
		// Security invariants: never disable host key verification, never sink to /dev/null,
		// and never hardcode /tmp paths outside DataDir.
		if strings.Contains(arg, "StrictHostKeyChecking=no") {
			t.Fatalf("forbidden insecure SSH option in args: %q", arg)
		}
		if strings.Contains(arg, "/dev/null") {
			t.Fatalf("forbidden /dev/null path in SSH args: %q", arg)
		}
		sanitized := strings.ReplaceAll(arg, dataDir, "<DATA_DIR>")
		// The test key itself lives in a temporary directory, which is /tmp on Linux.
		sanitized = strings.ReplaceAll(sanitized, keyPath, "<KEY>")
		if strings.Contains(sanitized, "/tmp") {
			t.Fatalf("forbidden hardcoded /tmp path in SSH args: %q", arg)
		}

		switch arg {
		case "StrictHostKeyChecking=accept-new":
			hasAcceptNew = true
		case "BatchMode=yes":
			hasBatchMode = true
		case "ConnectTimeout=3":
			hasTimeout3 = true
		case "UserKnownHostsFile=" + expectedKnownHosts:
			hasKnownHosts = true
		case "-i":
			if i+1 < len(args) && args[i+1] == keyPath {
				hasIdentity = true
			}
		}
		if val, ok := strings.CutPrefix(arg, "ControlPath="); ok {
			if !strings.HasPrefix(val, expectedControlPrefix) {
				t.Fatalf("ControlPath = %q, want prefix %q", val, expectedControlPrefix)
			}
			hasControlPath = true
		}
	}

	if !hasAcceptNew {
		t.Fatalf("missing StrictHostKeyChecking=accept-new in args: %v", args)
	}
	if !hasKnownHosts {
		t.Fatalf("missing UserKnownHostsFile=%s in args: %v", expectedKnownHosts, args)
	}
	if !hasControlPath {
		t.Fatalf("missing ControlPath under %s in args: %v", expectedSSHDir, args)
	}
	if !hasBatchMode {
		t.Fatalf("missing BatchMode=yes in args: %v", args)
	}
	if !hasTimeout3 {
		t.Fatalf("missing ConnectTimeout=3 in args: %v", args)
	}
	if !hasIdentity {
		t.Fatalf("missing -i %s in args: %v", keyPath, args)
	}
	if got := args[len(args)-2]; got != "apadmin@192.0.2.10" {
		t.Fatalf("SSH target = %q, want %q", got, "apadmin@192.0.2.10")
	}
	if got := args[len(args)-1]; got != script {
		t.Fatalf("SSH script = %q, want %q", got, script)
	}

	// Verify primaryAPArgs and non-positive connectTimeoutSec default to ConnectTimeout=2.
	for _, pair := range []struct {
		name string
		args []string
	}{
		{"primaryAPArgs", primaryAPArgs("ubus call trafficd hw")},
		{"nonPositiveTimeout", apSSHArgs("echo ok", 0)},
		{"negativeTimeout", apSSHArgs("echo ok", -5)},
	} {
		foundDefault := false
		for _, a := range pair.args {
			if a == "ConnectTimeout=2" {
				foundDefault = true
				break
			}
		}
		if !foundDefault {
			t.Errorf("%s: expected ConnectTimeout=2, got %v", pair.name, pair.args)
		}
	}

	// Verify apSSHKeyPath is empty when PrimaryAP has no SSHKeyPath.
	siteNoKey := makeSyntheticWirelessSite("")
	setActiveSite(siteNoKey)
	if got := apSSHKeyPath(); got != "" {
		t.Fatalf("apSSHKeyPath without a configured key = %q, want empty", got)
	}
}

func TestWireless_SingleIfaceParsersAndMissingFields(t *testing.T) {
	sampleInfo := strings.Join([]string{
		`wl0       ESSID: "LabNet-5G"`,
		`          Access Point: 02:00:00:00:00:02`,
		`          Mode: Master  Channel: 36 (5.180 GHz)`,
		`          Tx-Power: 20 dBm  Link Quality: 70/70`,
		`          Signal: -54 dBm  Noise: -95 dBm`,
		`          Bit Rate: 1201.0 MBit/s`,
	}, "\n")

	if m := reSingleESSID.FindStringSubmatch(sampleInfo); len(m) < 2 || m[1] != "LabNet-5G" {
		t.Fatalf("reSingleESSID failed on valid info: %v", m)
	}
	if m := reSingleTxPwr.FindStringSubmatch(sampleInfo); len(m) < 2 || m[1] != "20" {
		t.Fatalf("reSingleTxPwr failed on valid info: %v", m)
	}

	// Missing-field honesty: incomplete info must not fabricate SSID or TxPower.
	incompleteInfo := "wl0 Mode: Master Channel: 36 (5.180 GHz)\n"
	if m := reSingleESSID.FindStringSubmatch(incompleteInfo); m != nil {
		t.Fatalf("expected nil ESSID match on missing field, got %v", m)
	}
	if m := reSingleTxPwr.FindStringSubmatch(incompleteInfo); m != nil {
		t.Fatalf("expected nil Tx-Power match on missing field, got %v", m)
	}

	cases := []struct {
		name      string
		line      string
		wantMatch bool
		wantMAC   string
		wantRSSI  string
		wantNoise string
		wantSNR   string
		wantRate  string
	}{
		{
			name:      "standard_5g_station",
			line:      "02:00:00:11:22:33  192.0.2.50  0x1  -52 dBm  -95 dBm  43  1201M  80  0  0  0  866M",
			wantMatch: true,
			wantMAC:   "02:00:00:11:22:33",
			wantRSSI:  "-52",
			wantNoise: "-95",
			wantSNR:   "43",
			wantRate:  "1201",
		},
		{
			name:      "lowercase_24g_station",
			line:      "02:00:00:44:55:66  198.51.100.12  0x1  -71 dBm  -92 dBm  21  144M  20  0  0  0  72M",
			wantMatch: true,
			wantMAC:   "02:00:00:44:55:66",
			wantRSSI:  "-71",
			wantNoise: "-92",
			wantSNR:   "21",
			wantRate:  "144",
		},
		{
			name:      "missing_signal_columns",
			line:      "02:00:00:77:88:99  203.0.113.5  0x1  unknown  unknown",
			wantMatch: false,
		},
		{
			name:      "header_or_malformed_mac",
			line:      "MAC               IP           Flags  RSSI     Noise    SNR",
			wantMatch: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := reSingleAssoc.FindStringSubmatch(strings.TrimSpace(tc.line))
			if !tc.wantMatch {
				if m != nil {
					t.Fatalf("expected no match for %q, got %v", tc.line, m)
				}
				return
			}
			if len(m) < 6 {
				t.Fatalf("expected 6 capture groups for %q, got %v", tc.line, m)
			}
			if m[1] != tc.wantMAC || m[2] != tc.wantRSSI || m[3] != tc.wantNoise || m[4] != tc.wantSNR || m[5] != tc.wantRate {
				t.Fatalf("parsed (%s, %s, %s, %s, %s), want (%s, %s, %s, %s, %s)",
					m[1], m[2], m[3], m[4], m[5],
					tc.wantMAC, tc.wantRSSI, tc.wantNoise, tc.wantSNR, tc.wantRate)
			}
		})
	}
}

func TestWireless_SiteConfigAPAndMeshMapping(t *testing.T) {
	site := makeSyntheticWirelessSite("/nonexistent/synthetic.key")
	installWirelessTestEnv(t, site, t.TempDir())

	// Primary AP metadata & SSH target
	if got := site.PrimaryAPSSHTarget(); got != "apadmin@192.0.2.10" {
		t.Fatalf("PrimaryAPSSHTarget = %q, want apadmin@192.0.2.10", got)
	}
	if got := site.PrimaryAPSourceLabel(); got != "LabAP-AX6000 (192.0.2.10) / iwinfo" {
		t.Fatalf("PrimaryAPSourceLabel = %q, want LabAP-AX6000 (192.0.2.10) / iwinfo", got)
	}
	// Custom SSH port, firmware normalization, and strict known_hosts mode.
	asusSite := &config.SiteConfig{
		APNodes: []config.APNode{
			{
				ID:         "ap-asus",
				Name:       "Example ASUS AP",
				Model:      "Example-AX",
				IP:         "192.0.2.20",
				SSHHost:    "192.0.2.20",
				SSHPort:    222,
				SSHUser:    "apreader",
				SSHKeyPath: "/opt/hl-home/ssh/ap_ed25519",
				Firmware:   "ASUSWRT",
			},
		},
	}
	asusSite.Normalize()
	if asusSite.PrimaryAPSSHPort() != 222 || asusSite.PrimaryAPFirmware() != "asuswrt" {
		t.Fatalf("unexpected asus site port/firmware: %d / %q", asusSite.PrimaryAPSSHPort(), asusSite.PrimaryAPFirmware())
	}
	if got := asusSite.PrimaryAPSourceLabel(); got != "Example-AX (192.0.2.20) / wl" {
		t.Fatalf("PrimaryAPSourceLabel(asuswrt) = %q", got)
	}
	badSite := &config.SiteConfig{
		APNodes: []config.APNode{
			{ID: "ap-bad1", SSHPort: -1, SSHKeyPath: "-oProxyCommand=bad", Firmware: "unknown-fw"},
			{ID: "ap-bad2", SSHPort: 70000, SSHKeyPath: "/opt/hl/../secret"},
			{ID: "ap-bad3", SSHKeyPath: "/opt/hl/bad path\nkey"},
		},
	}
	badSite.Normalize()
	for i, ap := range badSite.APNodes {
		if ap.EffectiveSSHPort() != 22 || ap.SSHKeyPath != "" || ap.EffectiveFirmware() != "auto" {
			t.Fatalf("badSite AP[%d] not sanitized: %+v", i, ap)
		}
	}
	strictDataDir := t.TempDir()
	sshDir := filepath.Join(strictDataDir, "ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "known_hosts"), []byte("[192.0.2.20]:222 ssh-ed25519 AAAATEST\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setActiveDataDir(strictDataDir)
	setActiveSite(asusSite)
	strictArgs := apSSHArgs("echo ok", 3)
	hasStrictYes := false
	hasPort222 := false
	for i, a := range strictArgs {
		if a == "StrictHostKeyChecking=yes" {
			hasStrictYes = true
		}
		if a == "-p" && i+1 < len(strictArgs) && strictArgs[i+1] == "222" {
			hasPort222 = true
		}
	}
	if !hasStrictYes || !hasPort222 {
		t.Fatalf("expected StrictHostKeyChecking=yes and -p 222 in %v", strictArgs)
	}
	// Restore test env for subsequent checks.
	setActiveSite(site)

	// Exact + prefix radio interface classification and wired fallback
	ifaceTests := []struct {
		ifname      string
		wantUplink  string
		wantBand    string
		wantSSID    string
		wantMatched bool
	}{
		{"wl0", "ap-main", "5g", "LabNet-5G", true},
		{"wl1", "ap-main", "2.4g", "LabNet-2.4G", true},
		{"wl16", "ap-main", "iot", "LabNet-IoT", true},
		{"wl2.1", "ap-main", "5g", "LabNet-Guest", true},
		{"eth1", "ap-main", "wired", "LAN", false},
	}
	for _, tc := range ifaceTests {
		u, b, s, ok := site.ClassifyRadioIface(tc.ifname)
		if u != tc.wantUplink || b != tc.wantBand || s != tc.wantSSID || ok != tc.wantMatched {
			t.Errorf("ClassifyRadioIface(%q) = (%q, %q, %q, %v), want (%q, %q, %q, %v)",
				tc.ifname, u, b, s, ok, tc.wantUplink, tc.wantBand, tc.wantSSID, tc.wantMatched)
		}
	}

	if got := site.FindRadioIfaceBySSID("LabNet-5G"); got != "wl0" {
		t.Fatalf("FindRadioIfaceBySSID(LabNet-5G) = %q, want wl0", got)
	}

	// Mesh backhaul MAC -> satellite AP LAN MAC resolution
	meshAP, matched := site.ResolveMeshBackhaulAP("02:00:00:00:01:55")
	if !matched {
		t.Fatal("expected mesh backhaul MAC 02:00:00:00:01:55 to resolve to ap-mesh-1")
	}
	if meshAP.ID != "ap-mesh-1" || meshAP.MAC != "02:00:00:00:01:01" || meshAP.UplinkNode != "ap-main" || meshAP.UplinkBand != "5g" || meshAP.UplinkSSID != "Lab-Mesh-Backhaul" {
		t.Fatalf("unexpected resolved mesh AP: %+v", meshAP)
	}
	if _, matched := site.ResolveMeshBackhaulAP("02:00:DE:AD:00:01"); matched {
		t.Fatal("expected external MAC not to match any mesh AP")
	}
	if !site.IsMeshUplinkNode("ap-mesh-1") || site.IsMeshUplinkNode("ap-main") {
		t.Fatal("unexpected IsMeshUplinkNode classification")
	}

	// Own BSSID filtering (including iw scan dump "(on wl0)" suffix)
	if !isOwnMeshBSSID("02:00:00:00:00:02(on wl0)") {
		t.Error("expected primary AP radio BSSID to be recognized as own mesh BSSID")
	}
	if !isOwnMeshBSSID("02:00:00:00:01:09(on wl5)") {
		t.Error("expected mesh satellite radio BSSID to be recognized as own mesh BSSID")
	}
	if !isOwnMeshBSSID("02:00:00:00:00:01") {
		t.Error("expected primary AP infra MAC to be recognized as own mesh BSSID")
	}
	if isOwnMeshBSSID("02:00:DE:AD:12:34(on wl0)") {
		t.Error("expected external neighbor BSSID not to be treated as own mesh BSSID")
	}
}

func TestWireless_BandClassificationAndRadioHistoryHonesty(t *testing.T) {
	if !is5GClient(apClientInfo{Ifname: "wl0"}) {
		t.Error("wl0 should classify as 5G")
	}
	if !is5GClient(apClientInfo{Ifname: "wl16"}) {
		t.Error("wl16 should classify as 5G")
	}
	if !is5GClient(apClientInfo{Ifname: "wl0.1"}) {
		t.Error("wl0.1 should classify as 5G")
	}
	if is5GClient(apClientInfo{Ifname: "wl1", Band: "5g"}) {
		t.Error("wl1 must classify as 2.4G even if Band string says 5g")
	}
	if is5GClient(apClientInfo{Ifname: "wl17"}) {
		t.Error("wl17 should classify as 2.4G")
	}
	if !is5GClient(apClientInfo{Ifname: "custom0", Band: "5g"}) {
		t.Error("custom ifname with Band=5g should fall back to 5G")
	}
	if is5GClient(apClientInfo{Ifname: "eth0", Band: "wired"}) {
		t.Error("wired client should not classify as 5G")
	}

	store := NewRadioHistoryStore(t.TempDir())
	now := time.Now()
	radios := []RadioTelemetry{
		{
			Iface:             "wl0",
			SSID:              "LabNet-5G",
			Band:              "5 GHz",
			Channel:           36,
			FreqGHz:           "5.180 GHz",
			WidthMHz:          80,
			TxPowerDbm:        20,
			NoiseFloorDbm:     -95,
			MaxRateMbps:       1201,
			CoChannelExternal: 2,
			StrongNeighbors:   1,
			StrongestDbm:      -70,
			ClientsCount:      2,
		},
		{
			Iface:             "wl1",
			SSID:              "LabNet-2.4G",
			Band:              "2.4 GHz",
			Channel:           6,
			FreqGHz:           "2.437 GHz",
			WidthMHz:          20,
			TxPowerDbm:        18,
			NoiseFloorDbm:     -91,
			MaxRateMbps:       286.8,
			CoChannelExternal: 5,
			StrongNeighbors:   3,
			StrongestDbm:      -62,
			ClientsCount:      1,
		},
	}
	apClients := map[string]apClientInfo{
		"02:00:00:11:22:01": {Ifname: "wl0", Band: "5g", Online: true, SignalDbm: -55, SNR: 40, LinkSpeedMbps: 866},
		// Unmeasured station (missing SignalDbm & SNR) must be skipped honestly, not averaged as 0.
		"02:00:00:11:22:02": {Ifname: "wl0", Band: "5g", Online: true, SignalDbm: 0, SNR: 0},
		// 2.4G station with SignalDbm only (SNR derived from radio noise floor -91).
		"02:00:00:11:22:03": {Ifname: "wl1", Band: "2.4g", Online: true, SignalDbm: -66, SNR: 0},
		// Offline station must be ignored.
		"02:00:00:11:22:04": {Ifname: "wl0", Band: "5g", Online: false, SignalDbm: -90, SNR: 5},
	}

	store.Record(now, radios, apClients)
	pts := store.Snapshot()
	if len(pts) != 1 {
		t.Fatalf("expected 1 radio history bucket, got %d", len(pts))
	}
	pt := pts[0]
	if pt.Noise5g != -95 || pt.CoChan5g != 2 || pt.Neighbors5g != 1 || pt.Clients5g != 2 {
		t.Fatalf("unexpected 5G radio history point: %+v", pt)
	}
	if pt.Noise24g != -91 || pt.CoChan24g != 5 || pt.Neighbors24g != 3 || pt.Clients24g != 1 {
		t.Fatalf("unexpected 2.4G radio history point: %+v", pt)
	}
	if pt.AvgSnr5g != 40 {
		t.Fatalf("AvgSnr5g = %d, want 40 (unmeasured and offline stations must not dilute average)", pt.AvgSnr5g)
	}
	if pt.AvgSnr24g != 25 {
		t.Fatalf("AvgSnr24g = %d, want 25 (-66 - (-91))", pt.AvgSnr24g)
	}
}

func TestCollectWireless_NeutralSiteAndErrorHandling(t *testing.T) {
	installWirelessTestEnv(t, config.Default(), t.TempDir())
	ctx := context.Background()

	if target := activeSite().PrimaryAPSSHTarget(); target != "" {
		t.Fatalf("neutral SiteConfig PrimaryAPSSHTarget = %q, want empty", target)
	}
	if isOwnMeshBSSID("02:00:00:00:00:01") {
		t.Fatal("neutral SiteConfig must not claim any BSSID as own mesh")
	}

	// Graceful empty handling when no AP is configured.
	clients, ok := fetchXiaomiAPTrafficd(ctx)
	if ok {
		t.Fatal("fetchXiaomiAPTrafficd should return ok=false when no AP is configured")
	}
	if clients == nil || len(clients) != 0 {
		t.Fatalf("fetchXiaomiAPTrafficd should return empty non-nil map, got %v", clients)
	}

	radios, ok := fetchXiaomiAPRadios(ctx)
	if ok || len(radios) != 0 {
		t.Fatalf("fetchXiaomiAPRadios should return nil, false when no AP is configured; got (%v, %v)", radios, ok)
	}

	if sample, ok := fetchXiaomiAPSingleIfaceSample(ctx, "wl0", "02:00:00:11:22:33"); ok || sample != (apStationSample{}) {
		t.Fatalf("fetchXiaomiAPSingleIfaceSample should return zero, false with neutral site; got (%+v, %v)", sample, ok)
	}

	// Missing SSH key file fails closed before invoking SSH.
	missingKey := filepath.Join(t.TempDir(), "does-not-exist.key")
	setActiveSite(makeSyntheticWirelessSite(missingKey))

	if clients, ok := fetchXiaomiAPTrafficd(ctx); ok || len(clients) != 0 {
		t.Fatalf("fetchXiaomiAPTrafficd should fail closed when SSH key is missing; got (%v, %v)", clients, ok)
	}
	if radios, ok := fetchXiaomiAPRadios(ctx); ok || len(radios) != 0 {
		t.Fatalf("fetchXiaomiAPRadios should fail closed when SSH key is missing; got (%v, %v)", radios, ok)
	}
	if sample, ok := fetchXiaomiAPSingleIfaceSample(ctx, "wl0", "02:00:00:11:22:33"); ok || sample != (apStationSample{}) {
		t.Fatalf("fetchXiaomiAPSingleIfaceSample should fail closed when SSH key is missing; got (%+v, %v)", sample, ok)
	}

	// Interface whitelist and empty MAC guards reject invalid inputs even when key exists.
	existingKey := filepath.Join(t.TempDir(), "present.key")
	if err := os.WriteFile(existingKey, []byte("synthetic"), 0o600); err != nil {
		t.Fatalf("write dummy key: %v", err)
	}
	setActiveSite(makeSyntheticWirelessSite(existingKey))

	for _, badIface := range []string{"", "wl5", "eth0", "wl0; id", "../wl0"} {
		if _, ok := fetchXiaomiAPSingleIfaceSample(ctx, badIface, "02:00:00:11:22:33"); ok {
			t.Errorf("fetchXiaomiAPSingleIfaceSample accepted non-whitelisted iface %q", badIface)
		}
	}
	if _, ok := fetchXiaomiAPSingleIfaceSample(ctx, "wl0", "   "); ok {
		t.Error("fetchXiaomiAPSingleIfaceSample accepted blank target MAC")
	}
}

func TestCollectWireless_RefreshRadiosCacheAndNeutralFallback(t *testing.T) {
	installWirelessTestEnv(t, config.Default(), t.TempDir())

	a := &Agent{life: agentLifecycle{ctx: context.Background()}}

	// Unforced and forced refreshes under neutral SiteConfig fail gracefully without panicking.
	if got, ts := a.refreshRadios(false); len(got) != 0 || ts != "" {
		t.Fatalf("unforced refresh under neutral site returned (%+v, %q), want empty", got, ts)
	}
	if got, ts := a.refreshRadios(true); len(got) != 0 || ts != "" {
		t.Fatalf("forced refresh under neutral site returned (%+v, %q), want empty", got, ts)
	}
}

func TestBuildAPNodesTelemetry(t *testing.T) {
	if got := buildAPNodesTelemetry(nil, nil, nil, nil); got != nil {
		t.Fatalf("nil site should return nil, got %+v", got)
	}
	site := &config.SiteConfig{
		APNodes: []config.APNode{
			{
				ID:             "ap-main",
				Name:           "Main AP",
				Model:          "AP-Model-A",
				IP:             "192.0.2.2",
				MAC:            "02:00:00:AA:01:01",
				Location:       "Hall",
				RadioMACPrefix: ":00:aa:01:",
				UplinkSSID:     "ETH1 2.5G",
			},
			{
				ID:         "ap-sat",
				Name:       "Mesh AP",
				Model:      "AP-Model-B",
				MAC:        "02:00:00:BB:02:02",
				IsMesh:     true,
				Location:   "North",
				UplinkSSID: "5G Mesh Backhaul",
			},
		},
		InfraMACs: []string{"02:00:00:AA:01:01", "02:00:00:AA:01:02", "02:00:00:BB:02:02"},
	}
	site.Normalize()

	clients := []ClientTelemetry{
		// Primary AP matched by IP even when LAN bridge MAC differs from configured MAC.
		{MAC: "02:00:00:AA:01:02", IP: "192.0.2.2", Alias: "Custom Main AP", Online: true, Band: "wired", UplinkNode: "router"},
		// Mesh AP matched by MAC with wireless backhaul signal & speed.
		{MAC: "02:00:00:BB:02:02", IP: "192.0.2.3", Alias: "Custom Mesh AP", Online: true, Band: "5g", UplinkNode: "ap-main", SignalDbm: -52, LinkSpeedMbps: 1297},
		// Regular clients attached to each AP.
		{MAC: "02:00:00:CC:00:01", IP: "192.0.2.10", Online: true, Band: "5g", UplinkNode: "ap-main"},
		{MAC: "02:00:00:CC:00:02", IP: "192.0.2.11", Online: true, Band: "2.4g", UplinkNode: "ap-main"},
		{MAC: "02:00:00:CC:00:03", IP: "192.0.2.12", Online: true, Band: "iot", UplinkNode: "ap-main"},
		{MAC: "02:00:00:CC:00:04", IP: "192.0.2.13", Online: true, Band: "5g", UplinkNode: "ap-sat"},
		{MAC: "02:00:00:CC:00:05", IP: "192.0.2.14", Online: false, Band: "5g", UplinkNode: "ap-sat"},
	}
	speed2500 := 2500
	ports := []PortTelemetry{
		{ID: "eth1", Status: "up-2.5g", SpeedMbps: &speed2500},
	}
	radios := []RadioTelemetry{
		{Iface: "wl0", Band: "5 GHz", Channel: 36, WidthMHz: 160},
		{Iface: "wl1", Band: "2.4 GHz", Channel: 1, WidthMHz: 40},
	}

	got := buildAPNodesTelemetry(site, clients, ports, radios)
	if len(got) != 2 {
		t.Fatalf("len(apNodes) = %d, want 2: %+v", len(got), got)
	}
	mainAP, satAP := got[0], got[1]
	if mainAP.ID != "ap-main" || mainAP.Name != "Custom Main AP" || mainAP.BackhaulSpeedMbps != 2500 || !mainAP.Online {
		t.Fatalf("unexpected mainAP: %+v", mainAP)
	}
	if mainAP.Channel5g != "CH 36 / 160 MHz" || mainAP.Channel24g != "CH 1 / 40 MHz" {
		t.Fatalf("unexpected mainAP channels: %+v", mainAP)
	}
	if mainAP.Clients5g != 1 || mainAP.Clients24g != 1 || mainAP.ClientsIot != 1 {
		t.Fatalf("mainAP client counts should exclude mesh infra MAC; got %+v", mainAP)
	}
	if satAP.ID != "ap-sat" || satAP.Name != "Custom Mesh AP" || satAP.BackhaulSignalDbm != -52 || satAP.BackhaulSpeedMbps != 1297 || satAP.Clients5g != 1 || !satAP.Online {
		t.Fatalf("unexpected satAP: %+v", satAP)
	}
	if satAP.Channel5g != "" || satAP.Channel24g != "" {
		t.Fatalf("mesh satellite should not copy primary AP channels: %+v", satAP)
	}
}
