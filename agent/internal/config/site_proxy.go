package config

import "strings"

// SpeedTestConfig tunes the WAN and proxy speed tests for one site.
type SpeedTestConfig struct {
	// ServerID is a preferred speedtest.net server. Empty picks one automatically.
	ServerID string `json:"serverId,omitempty"`
	// PreferredRegions are lowercase city or province words that rank servers of the
	// site's own carrier when the preferred server is unavailable.
	PreferredRegions []string `json:"preferredRegions,omitempty"`
	// ProxyGroup is a mihomo Selector reserved for speed tests. It is switched for the
	// test and restored afterwards. Without it only latency is measured.
	ProxyGroup string `json:"proxyGroup,omitempty"`
}

// ProxyViewConfig describes how the console presents this site's proxy groups.
// Group names are compared without a leading emoji and without case.
type ProxyViewConfig struct {
	ExpandedGroups []string          `json:"expandedGroups,omitempty"` // opened by default
	HiddenGroups   []string          `json:"hiddenGroups,omitempty"`   // helper groups, folded away
	NodeProviders  map[string]string `json:"nodeProviders,omitempty"`  // word in a node name -> hosting provider
}

// GatewayDeviceLabel names the gateway in speed-test history.
func (s *SiteConfig) GatewayDeviceLabel() string {
	label := DefaultRouterLabel
	if s != nil && s.RouterLabel != "" {
		label = s.RouterLabel
	}
	return strings.TrimSuffix(label, "本机")
}

// LatencyProxyGroups are the mihomo groups used to measure sites behind the proxy.
func (s *SiteConfig) LatencyProxyGroups() []string {
	if s == nil || len(s.ProbeTargets.ProxyGroups) == 0 {
		return []string{"GLOBAL"}
	}
	return s.ProbeTargets.ProxyGroups
}

// TargetLatencyProxyGroups returns proxy groups prioritized for a specific probe target ID,
// falling back to LatencyProxyGroups (and finally "GLOBAL") without duplicates.
func (s *SiteConfig) TargetLatencyProxyGroups(targetID string) []string {
	key := strings.ToLower(strings.TrimSpace(targetID))
	var overrides []string
	if s != nil && key != "" && len(s.ProbeTargets.TargetProxyGroups) > 0 {
		overrides = s.ProbeTargets.TargetProxyGroups[key]
	}
	if len(overrides) == 0 {
		return s.LatencyProxyGroups()
	}
	base := s.LatencyProxyGroups()
	seen := make(map[string]struct{}, len(overrides)+len(base))
	out := make([]string, 0, len(overrides)+len(base))
	for _, list := range [][]string{overrides, base} {
		for _, g := range list {
			t := strings.TrimSpace(g)
			if t == "" {
				continue
			}
			if _, ok := seen[t]; ok {
				continue
			}
			seen[t] = struct{}{}
			out = append(out, t)
		}
	}
	if len(out) == 0 {
		return []string{"GLOBAL"}
	}
	return out
}
