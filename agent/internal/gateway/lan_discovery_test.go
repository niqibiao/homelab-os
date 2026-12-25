package gateway

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab-agent/internal/config"
)

func TestHostnameFusionAndFiles(t *testing.T) {
	dir := t.TempDir()
	hostsFile := filepath.Join(dir, "hosts")
	ethersFile := filepath.Join(dir, "ethers")
	_ = os.WriteFile(hostsFile, []byte("127.0.0.1 localhost\n192.0.2.10 host-from-hosts.example\n# comment\n192.0.2.11 192.0.2.11\n"), 0o600)
	_ = os.WriteFile(ethersFile, []byte("02:00:00:00:00:10 host-from-ethers\n02:00:00:00:00:11 192.0.2.11\n"), 0o600)

	hosts := ReadHostsFile(hostsFile)
	ethers := ReadEthersFile(ethersFile)
	if hosts["192.0.2.10"] != "host-from-hosts.example" || hosts["127.0.0.1"] != "" || hosts["192.0.2.11"] != "" {
		t.Fatalf("unexpected hosts map: %+v", hosts)
	}
	if ethers["02:00:00:00:00:10"] != "host-from-ethers" || ethers["02:00:00:00:00:11"] != "" {
		t.Fatalf("unexpected ethers map: %+v", ethers)
	}

	// Priority: knownHosts > ethers > hosts > dhcp > ptr > ip
	cases := []struct {
		in   HostnameInput
		want string
	}{
		{HostnameInput{IP: "192.0.2.10", KnownHostName: "Known", EthersName: "Ethers", HostsName: "Hosts", DHCPName: "DHCP", ReverseDNSName: "PTR"}, "Known"},
		{HostnameInput{IP: "192.0.2.10", EthersName: "Ethers", HostsName: "Hosts", DHCPName: "DHCP", ReverseDNSName: "PTR"}, "Ethers"},
		{HostnameInput{IP: "192.0.2.10", HostsName: "Hosts", DHCPName: "DHCP", ReverseDNSName: "PTR"}, "Hosts"},
		{HostnameInput{IP: "192.0.2.10", DHCPName: "DHCP", ReverseDNSName: "PTR"}, "DHCP"},
		{HostnameInput{IP: "192.0.2.10", DHCPName: "*", ReverseDNSName: "ptr.example."}, "ptr.example"},
		{HostnameInput{IP: "192.0.2.10", DHCPName: "192.0.2.10"}, "192.0.2.10"},
	}
	for _, tc := range cases {
		if got := ResolveHostname(tc.in); got != tc.want {
			t.Fatalf("ResolveHostname(%+v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReverseDNSCacheNonBlocking(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	cache := NewReverseDNSCache(func(_ context.Context, ip string) ([]string, error) {
		defer close(done)
		if ip == "192.0.2.33" {
			return []string{"box.example."}, nil
		}
		return nil, nil
	})
	if first := cache.LookupCached(ctx, "192.0.2.33"); first != "" {
		t.Fatalf("first miss should return empty without blocking, got %q", first)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async PTR lookup")
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if got := cache.LookupCached(ctx, "192.0.2.33"); got == "box.example" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected cached PTR box.example, got %q", cache.LookupCached(ctx, "192.0.2.33"))
}

func TestLANDiscovererOnlyKeepsVerifiedKernelNeighbors(t *testing.T) {
	_, subnet, err := net.ParseCIDR("192.0.2.0/24")
	if err != nil {
		t.Fatal(err)
	}
	hosts := EnumerateSubnetHosts(subnet, map[string]bool{"192.0.2.1": true})
	if len(hosts) != 253 {
		t.Fatalf("expected 253 hosts after skipping gateway, got %d", len(hosts))
	}

	site := &config.SiteConfig{
		GatewayIP:    "192.0.2.102",
		LANSubnet:    "192.0.2.0/24",
		LANDiscovery: config.LANDiscoveryConfig{Enabled: true, IntervalSec: 180},
		KnownHosts: []config.KnownHost{
			{MAC: "02:00:00:00:00:99", IP: "192.0.2.99", Name: "Offline Host"},
		},
	}
	site.Normalize()

	disc := NewLANDiscoverer()
	disc.settleDelay = 0
	disc.probeFunc = func(_ context.Context, ip string) bool {
		return ip == "192.0.2.20"
	}
	disc.readNeighFunc = func(context.Context) (string, error) {
		return "192.0.2.20 dev br-lan lladdr 02:00:00:00:00:20 STALE\n" +
			"192.0.2.21 dev br-lan lladdr 02:00:00:00:00:21 REACHABLE\n" +
			"192.0.2.22 dev br-lan lladdr 02:00:00:00:00:22 FAILED\n" +
			"192.0.2.23 dev br-lan lladdr 00:00:00:00:00:00 STALE\n", nil
	}
	disc.SweepOnce(context.Background(), site)

	now := time.Now()
	if !disc.IsRecentlyVerified("192.0.2.20", now) {
		t.Fatal("responded STALE host with valid MAC must be verified")
	}
	if !disc.IsRecentlyVerified("192.0.2.21", now) {
		t.Fatal("REACHABLE host with valid MAC must be verified")
	}
	if disc.IsRecentlyVerified("192.0.2.22", now) {
		t.Fatal("FAILED host must not be verified")
	}
	if disc.IsRecentlyVerified("192.0.2.23", now) {
		t.Fatal("zero MAC host must not be verified")
	}
	if disc.IsRecentlyVerified("192.0.2.99", now) {
		t.Fatal("offline knownHost absent from neighbor table must never be verified")
	}
}
