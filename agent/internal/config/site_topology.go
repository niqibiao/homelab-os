package config

import (
	"strings"
)

// TopologyPrimaryRouter declares the physical upstream router when the console
// runs on a virtualized or single-arm side gateway downstream of it.
type TopologyPrimaryRouter struct {
	ID       string `json:"id,omitempty"`
	APNodeID string `json:"apNodeId,omitempty"`
	Name     string `json:"name,omitempty"`
	Model    string `json:"model,omitempty"`
	IP       string `json:"ip,omitempty"`
	MAC      string `json:"mac,omitempty"`
	Role     string `json:"role,omitempty"`
	Uplink   string `json:"uplink,omitempty"`
}

// TopologySwitch describes a managed or unmanaged Ethernet switch in the physical cascade.
type TopologySwitch struct {
	ID              string `json:"id"`
	Name            string `json:"name,omitempty"`
	Model           string `json:"model,omitempty"`
	IP              string `json:"ip,omitempty"`
	MAC             string `json:"mac,omitempty"`
	Uplink          string `json:"uplink,omitempty"`
	UplinkPortLabel string `json:"uplinkPortLabel,omitempty"`
}

// TopologyVirtualMember maps a VM or container hosted on a virtualization host.
// Setting SelfGateway marks the entry representing the current console gateway itself.
type TopologyVirtualMember struct {
	Name        string `json:"name,omitempty"`
	IP          string `json:"ip,omitempty"`
	MAC         string `json:"mac,omitempty"`
	Role        string `json:"role,omitempty"`
	SelfGateway bool   `json:"selfGateway,omitempty"`
}

// TopologyVirtualizationHost declares a hypervisor host and the virtual members it runs.
type TopologyVirtualizationHost struct {
	ID              string                  `json:"id"`
	Name            string                  `json:"name,omitempty"`
	Model           string                  `json:"model,omitempty"`
	IP              string                  `json:"ip,omitempty"`
	MAC             string                  `json:"mac,omitempty"`
	Uplink          string                  `json:"uplink,omitempty"`
	UplinkPortLabel string                  `json:"uplinkPortLabel,omitempty"`
	Members         []TopologyVirtualMember `json:"members,omitempty"`
}

// TopologyWiredAttachment pins a specific wired endpoint to an explicit upstream node.
type TopologyWiredAttachment struct {
	MAC       string `json:"mac,omitempty"`
	IP        string `json:"ip,omitempty"`
	Name      string `json:"name,omitempty"`
	Uplink    string `json:"uplink"`
	PortLabel string `json:"portLabel,omitempty"`
}

// TopologyLayoutConfig describes an optional physical cascade topology for sites
// with an upstream primary router, cascaded switches, hypervisors, or pinned wired ports.
type TopologyLayoutConfig struct {
	PrimaryRouter       *TopologyPrimaryRouter       `json:"primaryRouter,omitempty"`
	Switches            []TopologySwitch             `json:"switches,omitempty"`
	VirtualizationHosts []TopologyVirtualizationHost `json:"virtualizationHosts,omitempty"`
	WiredAttachments    []TopologyWiredAttachment    `json:"wiredAttachments,omitempty"`
	DefaultWiredUplink  string                       `json:"defaultWiredUplink,omitempty"`
}

func (s *SiteConfig) normalizeTopologyLayout() {
	tl := s.TopologyLayout
	if tl == nil {
		return
	}

	if pr := tl.PrimaryRouter; pr != nil {
		pr.ID = strings.TrimSpace(pr.ID)
		pr.APNodeID = strings.TrimSpace(pr.APNodeID)
		pr.Name = strings.TrimSpace(pr.Name)
		pr.Model = strings.TrimSpace(pr.Model)
		pr.IP = canonicalAddrString(pr.IP)
		pr.MAC = normalizeMAC(pr.MAC)
		pr.Role = strings.TrimSpace(pr.Role)
		pr.Uplink = strings.TrimSpace(pr.Uplink)
		if pr.Name == "" && pr.APNodeID == "" && pr.IP == "" && pr.MAC == "" {
			tl.PrimaryRouter = nil
		} else {
			if pr.ID == "" {
				if pr.APNodeID != "" {
					pr.ID = pr.APNodeID
				} else {
					pr.ID = "primary-router"
				}
			}
			if pr.Uplink == "" {
				pr.Uplink = "isp"
			}
			if pr.MAC != "" {
				s.infraMACSet[pr.MAC] = true
			}
		}
	}

	defaultSwitchUplink := "gateway"
	if tl.PrimaryRouter != nil && tl.PrimaryRouter.ID != "" {
		defaultSwitchUplink = tl.PrimaryRouter.ID
	}

	seenSwitches := make(map[string]bool, len(tl.Switches))
	switches := make([]TopologySwitch, 0, len(tl.Switches))
	for _, sw := range tl.Switches {
		sw.ID = strings.TrimSpace(sw.ID)
		sw.Name = strings.TrimSpace(sw.Name)
		sw.Model = strings.TrimSpace(sw.Model)
		sw.IP = canonicalAddrString(sw.IP)
		sw.MAC = normalizeMAC(sw.MAC)
		sw.Uplink = strings.TrimSpace(sw.Uplink)
		sw.UplinkPortLabel = strings.TrimSpace(sw.UplinkPortLabel)
		if sw.ID == "" || seenSwitches[sw.ID] || (sw.Name == "" && sw.IP == "" && sw.MAC == "") {
			continue
		}
		seenSwitches[sw.ID] = true
		if sw.Name == "" {
			sw.Name = sw.ID
		}
		if sw.Uplink == "" {
			sw.Uplink = defaultSwitchUplink
		}
		if sw.MAC != "" {
			s.infraMACSet[sw.MAC] = true
		}
		switches = append(switches, sw)
	}
	if len(switches) == 0 {
		tl.Switches = nil
	} else {
		tl.Switches = switches
	}

	seenHosts := make(map[string]bool, len(tl.VirtualizationHosts))
	hosts := make([]TopologyVirtualizationHost, 0, len(tl.VirtualizationHosts))
	for _, vh := range tl.VirtualizationHosts {
		vh.ID = strings.TrimSpace(vh.ID)
		vh.Name = strings.TrimSpace(vh.Name)
		vh.Model = strings.TrimSpace(vh.Model)
		vh.IP = canonicalAddrString(vh.IP)
		vh.MAC = normalizeMAC(vh.MAC)
		vh.Uplink = strings.TrimSpace(vh.Uplink)
		vh.UplinkPortLabel = strings.TrimSpace(vh.UplinkPortLabel)
		if vh.ID == "" || seenHosts[vh.ID] || (vh.Name == "" && vh.IP == "" && vh.MAC == "") {
			continue
		}
		seenHosts[vh.ID] = true
		if vh.Name == "" {
			vh.Name = vh.ID
		}
		members := make([]TopologyVirtualMember, 0, len(vh.Members))
		for _, m := range vh.Members {
			m.Name = strings.TrimSpace(m.Name)
			m.IP = canonicalAddrString(m.IP)
			m.MAC = normalizeMAC(m.MAC)
			m.Role = strings.TrimSpace(m.Role)
			if !m.SelfGateway && m.MAC == "" && m.IP == "" {
				continue
			}
			members = append(members, m)
		}
		if len(members) == 0 {
			vh.Members = nil
		} else {
			vh.Members = members
		}
		hosts = append(hosts, vh)
	}
	if len(hosts) == 0 {
		tl.VirtualizationHosts = nil
	} else {
		tl.VirtualizationHosts = hosts
	}

	attachments := make([]TopologyWiredAttachment, 0, len(tl.WiredAttachments))
	for _, wa := range tl.WiredAttachments {
		wa.MAC = normalizeMAC(wa.MAC)
		wa.IP = canonicalAddrString(wa.IP)
		wa.Name = strings.TrimSpace(wa.Name)
		wa.Uplink = strings.TrimSpace(wa.Uplink)
		wa.PortLabel = strings.TrimSpace(wa.PortLabel)
		if wa.Uplink == "" || (wa.MAC == "" && wa.IP == "") {
			continue
		}
		attachments = append(attachments, wa)
	}
	if len(attachments) == 0 {
		tl.WiredAttachments = nil
	} else {
		tl.WiredAttachments = attachments
	}

	tl.DefaultWiredUplink = strings.TrimSpace(tl.DefaultWiredUplink)
	if tl.PrimaryRouter == nil &&
		len(tl.Switches) == 0 &&
		len(tl.VirtualizationHosts) == 0 &&
		len(tl.WiredAttachments) == 0 &&
		tl.DefaultWiredUplink == "" {
		s.TopologyLayout = nil
	}
}
