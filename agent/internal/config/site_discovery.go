package config

import (
	"net/netip"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

const (
	// DefaultLANDiscoveryIntervalSec is the default periodic subnet sweep interval.
	DefaultLANDiscoveryIntervalSec = 180
	minLANDiscoveryIntervalSec     = 60
	maxLANDiscoveryIntervalSec     = 3600

	// DefaultPublicIPCacheMinutes is the minimum and default cache TTL for public egress IP lookups.
	DefaultPublicIPCacheMinutes = 15
	// DefaultPublicIPTimeoutSec is the default hard timeout for executing the public IP probe command.
	DefaultPublicIPTimeoutSec = 12
	minPublicIPTimeoutSec     = 3
	maxPublicIPTimeoutSec     = 30
)

// LANDiscoveryConfig enables periodic lightweight subnet neighbor discovery for non-DHCP side-routers.
type LANDiscoveryConfig struct {
	Enabled     bool `json:"enabled,omitempty"`
	IntervalSec int  `json:"intervalSec,omitempty"`
}

// KnownHost provides a static local hostname hint for a LAN host without fabricating online status.
type KnownHost struct {
	MAC  string `json:"mac,omitempty"`
	IP   string `json:"ip,omitempty"`
	Name string `json:"name"`
	Role string `json:"role,omitempty"`
}

// PublicIPConfig specifies a controlled local executable used to discover the real egress public IPv4
// when a single-arm gateway only holds a private LAN address on its interface.
type PublicIPConfig struct {
	CommandPath  string `json:"commandPath,omitempty"`
	CacheMinutes int    `json:"cacheMinutes,omitempty"`
	TimeoutSec   int    `json:"timeoutSec,omitempty"`
}

// TailscaleRouter describes an external LAN host acting as a Tailscale subnet router.
type TailscaleRouter struct {
	Name        string `json:"name"`
	IP          string `json:"ip"`
	TailscaleIP string `json:"tailscaleIp,omitempty"`
	Role        string `json:"role,omitempty"`
	ProbePort   int    `json:"probePort,omitempty"`
}

func canonicalAddrString(raw string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return ""
	}
	return addr.Unmap().String()
}

func hasUnsafePathRune(s string) bool {
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func cleanCommandPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" || hasUnsafePathRune(p) || !filepath.IsAbs(p) {
		return ""
	}
	if strings.Contains(p, "..") || filepath.Clean(p) != p {
		return ""
	}
	return p
}

func (s *SiteConfig) normalizeSingleArm() {
	if s.LANDiscovery.IntervalSec <= 0 {
		s.LANDiscovery.IntervalSec = DefaultLANDiscoveryIntervalSec
	} else if s.LANDiscovery.IntervalSec < minLANDiscoveryIntervalSec {
		s.LANDiscovery.IntervalSec = minLANDiscoveryIntervalSec
	} else if s.LANDiscovery.IntervalSec > maxLANDiscoveryIntervalSec {
		s.LANDiscovery.IntervalSec = maxLANDiscoveryIntervalSec
	}

	s.knownHostByMAC = make(map[string]KnownHost, len(s.KnownHosts))
	s.knownHostByIP = make(map[string]KnownHost, len(s.KnownHosts))
	cleanedHosts := make([]KnownHost, 0, len(s.KnownHosts))
	for _, kh := range s.KnownHosts {
		kh.Name = strings.TrimSpace(kh.Name)
		kh.Role = strings.TrimSpace(kh.Role)
		kh.MAC = normalizeMAC(kh.MAC)
		kh.IP = canonicalAddrString(kh.IP)
		if kh.Name == "" || (kh.MAC == "" && kh.IP == "") {
			continue
		}
		cleanedHosts = append(cleanedHosts, kh)
		if kh.MAC != "" {
			s.knownHostByMAC[kh.MAC] = kh
		}
		if kh.IP != "" {
			s.knownHostByIP[kh.IP] = kh
		}
	}
	if len(cleanedHosts) == 0 {
		s.KnownHosts = nil
	} else {
		s.KnownHosts = cleanedHosts
	}

	s.PublicIP.CommandPath = cleanCommandPath(s.PublicIP.CommandPath)
	if s.PublicIP.CacheMinutes < DefaultPublicIPCacheMinutes {
		s.PublicIP.CacheMinutes = DefaultPublicIPCacheMinutes
	}
	if s.PublicIP.TimeoutSec <= 0 {
		s.PublicIP.TimeoutSec = DefaultPublicIPTimeoutSec
	} else if s.PublicIP.TimeoutSec < minPublicIPTimeoutSec {
		s.PublicIP.TimeoutSec = minPublicIPTimeoutSec
	} else if s.PublicIP.TimeoutSec > maxPublicIPTimeoutSec {
		s.PublicIP.TimeoutSec = maxPublicIPTimeoutSec
	}

	cleanedRouters := make([]TailscaleRouter, 0, len(s.TailscaleRouters))
	for _, tr := range s.TailscaleRouters {
		tr.Name = strings.TrimSpace(tr.Name)
		tr.IP = canonicalAddrString(tr.IP)
		tr.TailscaleIP = canonicalAddrString(tr.TailscaleIP)
		tr.Role = strings.TrimSpace(tr.Role)
		if tr.ProbePort < 0 || tr.ProbePort > 65535 {
			tr.ProbePort = 0
		}
		if tr.Name == "" || tr.IP == "" {
			continue
		}
		cleanedRouters = append(cleanedRouters, tr)
	}
	if len(cleanedRouters) == 0 {
		s.TailscaleRouters = nil
	} else {
		s.TailscaleRouters = cleanedRouters
	}
}

// LookupKnownHost resolves a static hostname hint by MAC first, then by IP.
// When falling back to IP, an entry that binds a different MAC is rejected to avoid IP drift mislabeling.
func (s *SiteConfig) LookupKnownHost(mac, ip string) (KnownHost, bool) {
	if s == nil {
		return KnownHost{}, false
	}
	normMAC := normalizeMAC(mac)
	if normMAC != "" {
		if kh, ok := s.knownHostByMAC[normMAC]; ok {
			return kh, true
		}
	}
	normIP := canonicalAddrString(ip)
	if normIP != "" {
		if kh, ok := s.knownHostByIP[normIP]; ok {
			if kh.MAC != "" && normMAC != "" && kh.MAC != normMAC {
				return KnownHost{}, false
			}
			return kh, true
		}
	}
	return KnownHost{}, false
}

// LANDiscoveryInterval returns the normalized periodic LAN sweep interval.
func (s *SiteConfig) LANDiscoveryInterval() time.Duration {
	if s == nil || s.LANDiscovery.IntervalSec <= 0 {
		return DefaultLANDiscoveryIntervalSec * time.Second
	}
	return time.Duration(s.LANDiscovery.IntervalSec) * time.Second
}

// PublicIPCacheTTL returns the cache lifetime for discovered public egress IPv4 addresses (>= 15 minutes).
func (s *SiteConfig) PublicIPCacheTTL() time.Duration {
	if s == nil || s.PublicIP.CacheMinutes < DefaultPublicIPCacheMinutes {
		return DefaultPublicIPCacheMinutes * time.Minute
	}
	return time.Duration(s.PublicIP.CacheMinutes) * time.Minute
}

// PublicIPTimeout returns the normalized timeout for executing the public IP probe command.
func (s *SiteConfig) PublicIPTimeout() time.Duration {
	if s == nil || s.PublicIP.TimeoutSec <= 0 {
		return DefaultPublicIPTimeoutSec * time.Second
	}
	return time.Duration(s.PublicIP.TimeoutSec) * time.Second
}
