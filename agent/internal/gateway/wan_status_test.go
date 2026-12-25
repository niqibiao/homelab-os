package gateway

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWANStatusAndAssignment(t *testing.T) {
	for _, tc := range []struct{ proto, device, l3 string }{
		{"dhcp", "eth1", "eth1"},
		{"static", "eth2.10", "eth2.10"},
		{"pppoe", "eth3", "pppoe-wan"},
	} {
		t.Run(tc.proto, func(t *testing.T) {
			raw := fmt.Sprintf(`{"interface":"wan","up":true,"proto":%q,"device":%q,"l3_device":%q,"ipv4-address":[{"address":"192.0.2.5"}]}`, tc.proto, tc.device, tc.l3)
			wan := ParseWANStatus([]byte(raw))
			if wan.Port() != tc.device || wan.L3Device != tc.l3 || wan.IPv4() != "192.0.2.5" || wan.Proto != tc.proto {
				t.Fatal(wan)
			}
			dump := fmt.Sprintf(`{"interface":[
    {"interface":"wan6","up":true,"l3_device":%q,"ipv6-prefix":[{"address":"2001:db8:2::","mask":56}]},
    {"interface":"wan_6","up":true,"l3_device":"other","ipv6-prefix":[{"address":"2001:db8:1::","mask":56}]},
    {"interface":"lan","up":true,"l3_device":"br-lan","ipv4-address":[{"address":"192.0.2.1"}]},%s]}`, tc.l3, raw)
			got := ParseWANAssignment([]byte(dump), "boot/2")
			if got.IP != wan.IPv4() || got.Prefix != "2001:db8:2::/56" {
				t.Fatal(got)
			}
		})
	}
}

func TestMissingWANStatus(t *testing.T) {
	for _, raw := range []string{`{"device":"eth0","up":true,`, `{}`, `{"up":false,"l3_device":"eth1","ipv4-address":[{"address":"192.0.2.2"}]}`} {
		if wan := ParseWANStatus([]byte(raw)); wan.IPv4() != "" || wan.Port() == "eth0" {
			t.Fatal(wan)
		}
	}
}

func TestDHCPExposure(t *testing.T) {
	data := []byte(`table inet fw4 {
 chain input {
 type filter hook input priority filter; policy drop;
 iifname "eth1" tcp dport 443 accept
 iifname "eth0" tcp dport 80 accept
 }
 }`)
	rows, known := KernelExposure(data, "eth1")
	if !known || len(rows) != 1 || rows[0].ExternalPort != "443" {
		t.Fatal(rows, known)
	}
	if _, known := KernelExposure(data, ""); known {
		t.Fatal("missing WAN must leave exposure unknown")
	}
}

func TestAddressChangeWithoutPPPoERedial(t *testing.T) {
	journal := WANJournal{Dir: t.TempDir()}
	now := time.Now()
	first := WANAssignment{Protocol: "dhcp", IP: "192.0.2.1", Session: "boot/1"}
	if _, err := journal.Observe(now, first); err != nil {
		t.Fatal(err)
	}
	next := WANAssignment{Protocol: "dhcp", IP: "192.0.2.2", Session: "boot/2"}
	if _, err := journal.Observe(now.Add(time.Minute), next); err != nil {
		t.Fatal(err)
	}
	if len(journal.today) != 2 || journal.today[1].Redial || !journal.today[1].NewIP {
		t.Fatal(journal.today)
	}
}

func TestSingleArmLANFallback(t *testing.T) {
	dumpWithDefault := []byte(`{"interface":[
		{"interface":"lan","up":true,"proto":"static","device":"br-lan","l3_device":"br-lan",
		 "ipv4-address":[{"address":"192.0.2.102","mask":24}],
		 "route":[{"target":"0.0.0.0","mask":0,"nexthop":"192.0.2.1"}]}
	]}`)
	got := ParseWANAssignment(dumpWithDefault, "boot/3")
	if got.IP != "192.0.2.102" || got.Protocol != "static" {
		t.Fatalf("expected single-arm lan fallback assignment, got %+v", got)
	}

	dumpWithoutDefault := []byte(`{"interface":[
		{"interface":"lan","up":true,"proto":"static","device":"br-lan","l3_device":"br-lan",
		 "ipv4-address":[{"address":"192.0.2.102","mask":24}],
		 "route":[]}
	]}`)
	if empty := ParseWANAssignment(dumpWithoutDefault, "boot/3"); empty.IP != "" {
		t.Fatalf("lan without default route must not be treated as WAN, got %+v", empty)
	}

	tmp := t.TempDir()
	brif := filepath.Join(tmp, "br-lan", "brif")
	if err := os.MkdirAll(brif, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(brif, "eth0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	oldDir := bridgePortsDir
	bridgePortsDir = tmp
	t.Cleanup(func() { bridgePortsDir = oldDir })

	if port := resolveBridgePort("br-lan"); port != "eth0" {
		t.Fatalf("expected resolved bridge port eth0, got %q", port)
	}
	if same := resolveBridgePort("eth1"); same != "eth1" {
		t.Fatalf("expected non-bridge port unchanged, got %q", same)
	}
}

func TestPrivateWANRejectedAndSingleArmExposure(t *testing.T) {
	priv10 := netip.AddrFrom4([4]byte{10, 0, 0, 2}).String()
	priv172 := netip.AddrFrom4([4]byte{172, 16, 0, 2}).String()
	priv192 := netip.AddrFrom4([4]byte{192, 168, 1, 2}).String()
	priv192Side := netip.AddrFrom4([4]byte{192, 168, 1, 102}).String()
	for _, priv := range []string{priv10, priv172, priv192, "127.0.0.1", "169.254.1.2", "100.64.0.5", "198.18.0.1", ""} {
		if !IsPrivateOrReservedIP(priv) {
			t.Fatalf("expected IsPrivateOrReservedIP(%q) = true", priv)
		}
	}
	for _, pub := range []string{"192.0.2.10", "198.51.100.20", "203.0.113.30"} {
		if IsPrivateOrReservedIP(pub) {
			t.Fatalf("expected IsPrivateOrReservedIP(%q) = false", pub)
		}
	}

	dir := t.TempDir()
	j := WANJournal{Dir: dir}
	if sum, err := j.Observe(time.Now(), WANAssignment{Protocol: "static", IP: priv192Side, Session: "boot/1"}); err != nil || sum != nil {
		t.Fatalf("expected private WAN IP ignored, got sum=%+v err=%v", sum, err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("private WAN IP must not write journal files, got %v err=%v", entries, err)
	}

	// Single-arm exposure falls back to lan and audits src="lan" DNAT rules.
	lanRuleset := "table inet fw4 {\n chain dstnat {\n  type nat hook prerouting priority dstnat; policy accept;\n  iifname \"br-lan\" tcp dport 8088 dnat ip to 192.0.2.20:8088\n }\n}\n"
	view := CollectExposure(context.Background(), ExposureDeps{
		ReadUCI: func(context.Context, string) ([]InventorySection, error) {
			return []InventorySection{
				{Kind: "redirect", Options: map[string]string{"src": "lan", "src_dport": "8088", "dest_ip": "192.0.2.20", "dest_port": "8088", "proto": "tcp"}},
			}, nil
		},
		ReadUPnP: func(context.Context) UPnPStatus { return UPnPStatus{Known: true} },
		RunCmd: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "ubus" && strings.Join(args, " ") == "call network.interface.wan status" {
				return nil, fmt.Errorf("not found")
			}
			if name == "ubus" && strings.Join(args, " ") == "call network.interface.lan status" {
				return []byte(`{"up":true,"proto":"static","device":"br-lan","l3_device":"br-lan","ipv4-address":[{"address":"192.0.2.102"}],"route":[{"target":"0.0.0.0","mask":0,"nexthop":"192.0.2.1"}]}`), nil
			}
			return []byte(lanRuleset), nil
		},
	})
	if !view.Sources["kernel"] {
		t.Fatalf("expected kernel exposure known via single-arm lan fallback: %+v", view)
	}
	found := false
	for _, e := range view.Entries {
		if e.ExternalPort == "8088" && e.Consistency == "match" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected single-arm LAN DNAT match in entries: %+v", view.Entries)
	}
}
