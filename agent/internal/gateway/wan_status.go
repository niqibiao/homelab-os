package gateway

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"homelab-agent/internal/sysx"
)

var bridgePortsDir = "/sys/class/net"

// WANStatus keeps the device carrying frames separate from the routed link.
// On PPPoE these are typically an Ethernet port and a PPP interface.
type WANStatus struct {
	Device      string `json:"device"`
	L3Device    string `json:"l3_device"`
	Proto       string `json:"proto"`
	Up          bool   `json:"up"`
	FallbackLAN bool   `json:"-"`
	Addresses   []struct {
		Address string `json:"address"`
	} `json:"ipv4-address"`
	Routes []struct {
		Target  string `json:"target"`
		Mask    int    `json:"mask"`
		Nexthop string `json:"nexthop"`
	} `json:"route"`
}

// IsPrivateOrReservedIP reports whether raw is empty, invalid, private, loopback,
// link-local, multicast, unspecified, CGNAT, or benchmark space.
func IsPrivateOrReservedIP(raw string) bool {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
		return true
	}
	if ip.Is4() {
		b := ip.As4()
		if b[0] == 100 && b[1] >= 64 && b[1] <= 127 {
			return true
		}
		if b[0] == 198 && (b[1] == 18 || b[1] == 19) {
			return true
		}
	}
	return false
}

func (s WANStatus) hasDefaultRoute() bool {
	for _, r := range s.Routes {
		if r.Target == "0.0.0.0" && r.Mask == 0 {
			return true
		}
	}
	return false
}

func resolveBridgePort(dev string) string {
	if dev == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(bridgePortsDir, dev, "brif"))
	if err != nil || len(entries) == 0 {
		return dev
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names[0]
}

func (s WANStatus) Port() string {
	if s.Device != "" {
		return s.Device
	}
	return s.L3Device
}

func (s WANStatus) IPv4() string {
	if !s.Up || s.L3Device == "" {
		return ""
	}
	for _, item := range s.Addresses {
		ip, err := netip.ParseAddr(item.Address)
		if err == nil && ip.Is4() && ip.IsGlobalUnicast() {
			return ip.String()
		}
	}
	return ""
}

func ParseWANStatus(raw []byte) WANStatus {
	var status WANStatus
	if json.Unmarshal(raw, &status) != nil {
		return WANStatus{}
	}
	return status
}

func readWANStatusWith(ctx context.Context, runCmd func(ctx context.Context, name string, args ...string) ([]byte, error)) WANStatus {
	if runCmd == nil {
		return WANStatus{}
	}
	if raw, err := runCmd(ctx, "ubus", "call", "network.interface.wan", "status"); err == nil {
		if wan := ParseWANStatus(raw); wan.Up && wan.IPv4() != "" {
			return wan
		}
	}
	// Single-arm side-router fallback: no wan interface; use lan only when it carries a default IPv4 route.
	lanRaw, err := runCmd(ctx, "ubus", "call", "network.interface.lan", "status")
	if err != nil {
		return WANStatus{}
	}
	lan := ParseWANStatus(lanRaw)
	if !lan.Up || !lan.hasDefaultRoute() || lan.IPv4() == "" {
		return WANStatus{}
	}
	dev := lan.Device
	if dev == "" {
		dev = lan.L3Device
	}
	lan.Device = resolveBridgePort(dev)
	lan.FallbackLAN = true
	return lan
}

func ReadWANStatus(ctx context.Context) WANStatus {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return readWANStatusWith(ctx, func(c context.Context, name string, args ...string) ([]byte, error) {
		return sysx.Command(c, name, args...).Output()
	})
}
