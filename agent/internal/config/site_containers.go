package config

import (
	"net/url"
	"strings"
)

// ContainerInfo adds a description and a console link to a Docker container, keyed by container name.
type ContainerInfo struct {
	Role   string `json:"role,omitempty"`
	WebURL string `json:"webUrl,omitempty"`
}

// ContainersEnabled reports whether Docker container management/inspection APIs and local Docker polling are enabled.
func (s *SiteConfig) ContainersEnabled() bool {
	return s != nil && s.EnableContainers
}

// Container returns the configured description and link for a container name.
// Only absolute http(s) links are returned, since the console renders them as anchors.
func (s *SiteConfig) Container(name string) ContainerInfo {
	if s == nil {
		return ContainerInfo{}
	}
	info := s.Containers[name]
	info.Role = strings.TrimSpace(info.Role)
	info.WebURL = strings.TrimSpace(info.WebURL)
	if u, err := url.Parse(info.WebURL); err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		info.WebURL = ""
	}
	return info
}
