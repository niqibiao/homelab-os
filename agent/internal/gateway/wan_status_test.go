package gateway

import (
	"fmt"
	"os"
	"path/filepath"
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
