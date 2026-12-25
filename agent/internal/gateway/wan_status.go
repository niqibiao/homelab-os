package gateway

import (
	"context"
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"time"

	"homelab-agent/internal/sysx"
)

var bridgePortsDir = "/sys/class/net"

// WANStatus keeps the device carrying frames separate from the routed link.
// On PPPoE these are typically an Ethernet port and a PPP interface.
type WANStatus struct {
	Device    string `json:"device"`
	L3Device  string `json:"l3_device"`
	Proto     string `json:"proto"`
	Up        bool   `json:"up"`
	Addresses []struct {
		Address string `json:"address"`
	} `json:"ipv4-address"`
	Routes []struct {
		Target  string `json:"target"`
		Mask    int    `json:"mask"`
		Nexthop string `json:"nexthop"`
	} `json:"route"`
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

func ReadWANStatus(ctx context.Context) WANStatus {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if raw, err := sysx.Command(ctx, "ubus", "call", "network.interface.wan", "status").Output(); err == nil {
		if wan := ParseWANStatus(raw); wan.Up && wan.IPv4() != "" {
			return wan
		}
	}
	// Single-arm side-router fallback: no wan interface; use lan only when it carries a default IPv4 route.
	lanRaw, err := sysx.Command(ctx, "ubus", "call", "network.interface.lan", "status").Output()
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
	return lan
}
