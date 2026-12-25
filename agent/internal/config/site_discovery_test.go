package config

import (
	"testing"
	"time"
)

func TestSingleArmConfigNormalization(t *testing.T) {
	cfg := &SiteConfig{
		LANSubnet: "192.0.2.0/24",
		LANDiscovery: LANDiscoveryConfig{
			Enabled:     true,
			IntervalSec: 10, // below min 60 -> clamped
		},
		KnownHosts: []KnownHost{
			{MAC: "02-00-00-00-02-01", IP: "192.0.2.10", Name: "Server A", Role: "server"},
			{IP: "192.0.2.11", Name: "Host B"},
			{IP: "bad-ip", Name: "Drop Me"},
			{MAC: "02:00:00:00:02:09", Name: "   "},
		},
		PublicIP: PublicIPConfig{
			CommandPath:  "/usr/local/bin/probe-public-ip",
			CacheMinutes: 5, // clamped to >= 15
			TimeoutSec:   99,
		},
		TailscaleRouters: []TailscaleRouter{
			{Name: "router-a", IP: "192.0.2.20", TailscaleIP: "100.64.0.10", Role: "primary", ProbePort: 443},
			{Name: "router-b", IP: "192.0.2.21", TailscaleIP: "100.64.0.11", Role: "standby", ProbePort: 99999},
			{Name: "invalid", IP: "not-an-ip"},
		},
	}
	cfg.Normalize()

	if cfg.LANDiscoveryInterval() != 60*time.Second {
		t.Fatalf("interval clamp failed: %v", cfg.LANDiscoveryInterval())
	}
	if cfg.PublicIPCacheTTL() != 15*time.Minute {
		t.Fatalf("publicIp cache TTL clamp failed: %v", cfg.PublicIPCacheTTL())
	}
	if cfg.PublicIPTimeout() != 30*time.Second {
		t.Fatalf("publicIp timeout clamp failed: %v", cfg.PublicIPTimeout())
	}
	if len(cfg.KnownHosts) != 2 {
		t.Fatalf("expected 2 valid knownHosts, got %+v", cfg.KnownHosts)
	}
	if kh, ok := cfg.LookupKnownHost("02:00:00:00:02:01", "192.0.2.99"); !ok || kh.Name != "Server A" {
		t.Fatalf("MAC lookup should win: ok=%v kh=%+v", ok, kh)
	}
	if _, ok := cfg.LookupKnownHost("02:00:00:00:02:ff", "192.0.2.10"); ok {
		t.Fatal("IP lookup must reject conflicting bound MAC")
	}
	if kh, ok := cfg.LookupKnownHost("02:00:00:00:02:ff", "192.0.2.11"); !ok || kh.Name != "Host B" {
		t.Fatalf("IP-only knownHost should match: ok=%v kh=%+v", ok, kh)
	}
	if len(cfg.TailscaleRouters) != 2 || cfg.TailscaleRouters[1].ProbePort != 0 {
		t.Fatalf("unexpected tailscaleRouters: %+v", cfg.TailscaleRouters)
	}

	// Reject unsafe command paths (relative, whitespace, traversal).
	for _, bad := range []string{"bin/cmd", "/usr/bin/cmd arg", "/usr/../bin/cmd", "/tmp/bad\npath"} {
		c := &SiteConfig{PublicIP: PublicIPConfig{CommandPath: bad}}
		c.Normalize()
		if c.PublicIP.CommandPath != "" {
			t.Fatalf("expected unsafe commandPath %q cleared, got %q", bad, c.PublicIP.CommandPath)
		}
	}
}
