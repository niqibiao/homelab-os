package main

import (
	"os"
	"path/filepath"
	"testing"

	"homelab-agent/internal/config"
)

func TestLeaselessClientsStayWhileAssociated(t *testing.T) {
	installTestSite(t)
	const (
		quiet, gone, wired, moved, renewed = "02:00:00:00:00:71", "02:00:00:00:00:72", "02:00:00:00:00:73", "02:00:00:00:00:74", "02:00:00:00:00:75"
	)
	neigh := "192.0.2.71 lladdr " + quiet + " STALE\n" +
		"192.0.2.72 lladdr " + gone + " STALE\n" +
		"192.0.2.73 lladdr " + wired + " STALE\n" +
		"192.0.2.74 lladdr " + moved + " STALE\n" +
		"192.0.2.75 lladdr " + moved + " REACHABLE\n" +
		"192.0.2.76 lladdr " + renewed + " STALE\n" +
		"192.0.2.77 lladdr " + renewed + " STALE\n"
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ip"), []byte("#!/bin/sh\ncat <<'EOF'\n"+neigh+"EOF\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	aps := map[string]apClientInfo{
		quiet:   {Online: true, UplinkNode: "ap-main"},
		gone:    {Online: false, UplinkNode: "ap-main"},
		moved:   {Online: true, UplinkNode: "ap-main"},
		renewed: {Online: true, UplinkNode: "ap-main"},
	}
	byMAC := map[string]*ClientTelemetry{}
	mergeIPv4Neighbors(byMAC, nil, aps, map[string]int{"192.0.2.72": 1, "192.0.2.73": 2, "192.0.2.76": 1, "192.0.2.77": 30}, activeSite())
	if c := byMAC[quiet]; c == nil || !c.Online {
		t.Errorf("a quiet device still on Wi-Fi dropped out: %+v", c)
	}
	if c := byMAC[gone]; c != nil {
		t.Errorf("a device that left Wi-Fi is listed: %+v", c)
	}
	if c := byMAC[wired]; c == nil || c.Conns != 2 {
		t.Errorf("a wired device with connections dropped out: %+v", c)
	}
	if c := byMAC[renewed]; c == nil || c.IP != "192.0.2.77" {
		t.Errorf("the address in use must win over leftovers: %+v", c)
	}
	if c := byMAC[moved]; c == nil || c.IP != "192.0.2.75" {
		t.Errorf("the reachable address must win over the old one: %+v", c)
	}
}

func TestSingleArmLANDiscoveryAndHostnamePriority(t *testing.T) {
	site := &config.SiteConfig{
		GatewayIP:    "192.0.2.102",
		LANSubnet:    "192.0.2.0/24",
		LANDiscovery: config.LANDiscoveryConfig{Enabled: true, IntervalSec: 180},
		KnownHosts: []config.KnownHost{
			{MAC: "02:00:00:00:00:81", IP: "192.0.2.81", Name: "Core Server"},
			{MAC: "02:00:00:00:00:89", IP: "192.0.2.89", Name: "Offline Box"},
		},
	}
	site.Normalize()

	neigh := "192.0.2.81 lladdr 02:00:00:00:00:81 STALE\n" +
		"192.0.2.82 lladdr 02:00:00:00:00:82 FAILED\n" +
		"192.0.2.83 lladdr 00:00:00:00:00:00 STALE\n"
	byMAC := map[string]*ClientTelemetry{}
	mergeIPv4NeighborLinesWithVerified(neigh, byMAC, nil, nil, map[string]int{}, site, func(ip string) bool {
		return ip == "192.0.2.81"
	})
	if c := byMAC["02:00:00:00:00:81"]; c == nil || !c.Online {
		t.Fatalf("verified STALE host must stay online in single-arm mode: %+v", c)
	}
	if byMAC["02:00:00:00:00:82"] != nil {
		t.Fatal("FAILED host must not be listed")
	}
	if byMAC["00:00:00:00:00:00"] != nil {
		t.Fatal("zero MAC must not be listed")
	}
	if byMAC["02:00:00:00:00:89"] != nil {
		t.Fatal("offline knownHost absent from neighbor table must never be fabricated online")
	}

	a := &Agent{life: agentLifecycle{site: site}}
	applyMultiSourceHostnames(a, byMAC, nil, nil)
	if byMAC["02:00:00:00:00:81"].Hostname != "Core Server" {
		t.Fatalf("expected knownHost name Core Server, got %q", byMAC["02:00:00:00:00:81"].Hostname)
	}
}
