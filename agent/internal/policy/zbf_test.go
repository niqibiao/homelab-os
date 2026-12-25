package policy

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
)

func TestBuildMagicPacket(t *testing.T) {
	hw, err := net.ParseMAC("02:00:00:00:02:92")
	if err != nil {
		t.Fatal(err)
	}
	pkt := BuildMagicPacket(hw)
	if len(pkt) != 102 {
		t.Fatalf("len=%d want 102", len(pkt))
	}
	for i := 0; i < 6; i++ {
		if pkt[i] != 0xff {
			t.Fatalf("header byte %d=%x want 0xff", i, pkt[i])
		}
	}
	for i := 0; i < 16; i++ {
		if !bytes.Equal(pkt[6+i*6:12+i*6], hw) {
			t.Fatalf("rep %d mismatch", i)
		}
	}
}

func TestZBFBuildNFTAndNonRouterApply(t *testing.T) {
	site := testSiteConfig()
	rules := []ZoneFirewallRule{
		{ID: "zbf-iot-int-ha", SrcZone: "iot", DstZone: "internal", Action: "allow", ProtoPort: "TCP 8123 / UDP 5353", Enabled: true},
		{ID: "zbf-iot-int-drop", SrcZone: "iot", DstZone: "internal", Action: "block", Enabled: true},
		{ID: "zbf-iot-vpn-drop", SrcZone: "iot", DstZone: "vpn", Action: "block", Enabled: true},
		{ID: "zbf-iot-ext-lim", SrcZone: "iot", DstZone: "external", Action: "limit", Enabled: true},
		{ID: "zbf-iot-gw-lim", SrcZone: "iot", DstZone: "gateway", Action: "limit", Enabled: true},
	}
	flags := SummarizeZoneFlags(rules)
	if !flags.AllowIoTHA || !flags.BlockIoTInternal || !flags.BlockIoTVPN || !flags.LimitIoTExternal || !flags.LimitIoTGateway {
		t.Fatalf("unexpected flags: %+v", flags)
	}
	macs := []string{"02:00:00:00:02:03"}
	inetNFT := BuildZBFInetNFT(site, flags, macs)
	for _, want := range []string{
		"table inet homelab_zbf",
		"100.64.0.0/10 counter drop",
		"tcp dport { 443, 8883 } accept",
		"fib daddr type local meta l4proto { tcp, udp } th dport { " + formatIntList(defaultMgmtPorts(site)) + " } counter drop",
	} {
		if !strings.Contains(inetNFT, want) {
			t.Errorf("inet nft missing %q:\n%s", want, inetNFT)
		}
	}
	customSite := testSiteConfig()
	customSite.RescuePort = 5443
	customNFT := BuildZBFInetNFT(customSite, flags, macs)
	if !strings.Contains(customNFT, "5443") {
		t.Errorf("expected custom rescue port 5443 in dual-stack rule:\n%s", customNFT)
	}
	bridgeNFT := BuildZBFBridgeNFT(site, flags.AllowIoTHA, macs)
	for _, want := range []string{
		"table bridge homelab_zbf_l2",
		"tcp dport 8123 accept",
		"ip daddr 192.0.2.0/24 counter drop",
	} {
		if !strings.Contains(bridgeNFT, want) {
			t.Errorf("bridge nft missing %q:\n%s", want, bridgeNFT)
		}
	}
	enforced := map[string]bool{}
	MarkEnforcedZoneRules(rules, true, true, enforced)
	for _, r := range rules {
		if !enforced[r.ID] {
			t.Errorf("expected rule %s enforced", r.ID)
		}
	}
	applied, msg, out := ApplyZoneFirewallNFT(context.Background(), site, false, rules, macs)
	if applied || !strings.Contains(msg, "非实机网关") || len(out) != 0 {
		t.Fatalf("non-router apply mismatch: applied=%v msg=%q out=%v", applied, msg, out)
	}
}
