package main

import (
	"strings"

	"homelab-agent/internal/config"
	"homelab-agent/internal/model"
)

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func matchTopologyClient(byMAC, byIP map[string]*ClientTelemetry, mac, ip string) *ClientTelemetry {
	normMAC := strings.ToUpper(strings.TrimSpace(mac))
	normIP := strings.TrimSpace(ip)
	if normMAC != "" {
		if c := byMAC[normMAC]; c != nil {
			return c
		}
	}
	if normIP != "" {
		if c := byIP[normIP]; c != nil {
			// Avoid mis-attributing an IP when both sides carry distinct bound MACs.
			if normMAC != "" && c.MAC != "" && !strings.EqualFold(c.MAC, normMAC) {
				return nil
			}
			return c
		}
	}
	return nil
}

func matchTopologyAP(
	byID, byMAC, byIP map[string]*APNodeTelemetry,
	id, mac, ip string,
) *APNodeTelemetry {
	if id = strings.TrimSpace(id); id != "" {
		if ap := byID[id]; ap != nil {
			return ap
		}
	}
	if normMAC := strings.ToUpper(strings.TrimSpace(mac)); normMAC != "" {
		if ap := byMAC[normMAC]; ap != nil {
			return ap
		}
	}
	if normIP := strings.TrimSpace(ip); normIP != "" {
		if ap := byIP[normIP]; ap != nil {
			return ap
		}
	}
	return nil
}

func buildTopologyLayoutTelemetry(
	site *config.SiteConfig,
	clients []ClientTelemetry,
	apNodes []APNodeTelemetry,
	sys SystemTelemetry,
) *model.TopologyLayoutTelemetry {
	if site == nil || site.TopologyLayout == nil {
		return nil
	}
	tl := site.TopologyLayout
	clientByMAC := make(map[string]*ClientTelemetry, len(clients))
	clientByIP := make(map[string]*ClientTelemetry, len(clients))
	for i := range clients {
		c := &clients[i]
		if m := strings.ToUpper(strings.TrimSpace(c.MAC)); m != "" {
			clientByMAC[m] = c
		}
		if ip := strings.TrimSpace(c.IP); ip != "" {
			if prev := clientByIP[ip]; prev == nil || (!prev.Online && c.Online) {
				clientByIP[ip] = c
			}
		}
	}
	apByID := make(map[string]*APNodeTelemetry, len(apNodes))
	apByMAC := make(map[string]*APNodeTelemetry, len(apNodes))
	apByIP := make(map[string]*APNodeTelemetry, len(apNodes))
	for i := range apNodes {
		ap := &apNodes[i]
		if id := strings.TrimSpace(ap.ID); id != "" {
			apByID[id] = ap
		}
		if m := strings.ToUpper(strings.TrimSpace(ap.MAC)); m != "" {
			apByMAC[m] = ap
		}
		if ip := strings.TrimSpace(ap.IP); ip != "" {
			apByIP[ip] = ap
		}
	}

	out := &model.TopologyLayoutTelemetry{
		DefaultWiredUplink: tl.DefaultWiredUplink,
	}

	if pr := tl.PrimaryRouter; pr != nil {
		matchedAP := matchTopologyAP(apByID, apByMAC, apByIP, pr.APNodeID, pr.MAC, pr.IP)
		matchedClient := matchTopologyClient(clientByMAC, clientByIP, pr.MAC, pr.IP)
		node := &model.TopologyPrimaryRouterTelemetry{
			ID:       pr.ID,
			APNodeID: pr.APNodeID,
			Name:     pr.Name,
			Model:    pr.Model,
			IP:       pr.IP,
			MAC:      pr.MAC,
			Role:     pr.Role,
			Uplink:   pr.Uplink,
			Online:   (matchedAP != nil && matchedAP.Online) || (matchedClient != nil && matchedClient.Online),
		}
		if matchedAP != nil {
			node.Name = firstNonEmptyStr(node.Name, matchedAP.Name)
			node.Model = firstNonEmptyStr(node.Model, matchedAP.Model)
			node.IP = firstNonEmptyStr(node.IP, matchedAP.IP)
			node.MAC = firstNonEmptyStr(node.MAC, matchedAP.MAC)
			node.Channel5g = matchedAP.Channel5g
			node.Channel24g = matchedAP.Channel24g
		}
		if matchedClient != nil {
			node.Name = firstNonEmptyStr(matchedClient.Alias, node.Name, matchedClient.Hostname)
			node.IP = firstNonEmptyStr(node.IP, matchedClient.IP)
			node.MAC = firstNonEmptyStr(node.MAC, strings.ToUpper(matchedClient.MAC))
		}
		out.PrimaryRouter = node
	}

	if len(tl.Switches) > 0 {
		out.Switches = make([]model.TopologySwitchTelemetry, 0, len(tl.Switches))
		for _, sw := range tl.Switches {
			matched := matchTopologyClient(clientByMAC, clientByIP, sw.MAC, sw.IP)
			item := model.TopologySwitchTelemetry{
				ID:              sw.ID,
				Name:            sw.Name,
				Model:           sw.Model,
				IP:              sw.IP,
				MAC:             sw.MAC,
				Uplink:          sw.Uplink,
				UplinkPortLabel: sw.UplinkPortLabel,
				Online:          matched != nil && matched.Online,
			}
			if matched != nil {
				item.Name = firstNonEmptyStr(matched.Alias, item.Name, matched.Hostname)
				item.Model = firstNonEmptyStr(item.Model, matched.Model)
				item.IP = firstNonEmptyStr(item.IP, matched.IP)
				item.MAC = firstNonEmptyStr(item.MAC, strings.ToUpper(matched.MAC))
				if matched.Online && (matched.RxMbps > 0 || matched.TxMbps > 0) {
					rx, tx := matched.RxMbps, matched.TxMbps
					item.RxMbps = &rx
					item.TxMbps = &tx
				}
			}
			out.Switches = append(out.Switches, item)
		}
	}

	if len(tl.VirtualizationHosts) > 0 {
		out.VirtualizationHosts = make([]model.TopologyVirtualizationHostTelemetry, 0, len(tl.VirtualizationHosts))
		for _, vh := range tl.VirtualizationHosts {
			matchedHost := matchTopologyClient(clientByMAC, clientByIP, vh.MAC, vh.IP)
			hostItem := model.TopologyVirtualizationHostTelemetry{
				ID:              vh.ID,
				Name:            vh.Name,
				Model:           vh.Model,
				IP:              vh.IP,
				MAC:             vh.MAC,
				Uplink:          vh.Uplink,
				UplinkPortLabel: vh.UplinkPortLabel,
				Online:          matchedHost != nil && matchedHost.Online,
			}
			if matchedHost != nil {
				hostItem.Name = firstNonEmptyStr(matchedHost.Alias, hostItem.Name, matchedHost.Hostname)
				hostItem.Model = firstNonEmptyStr(hostItem.Model, matchedHost.Model)
				hostItem.IP = firstNonEmptyStr(hostItem.IP, matchedHost.IP)
				hostItem.MAC = firstNonEmptyStr(hostItem.MAC, strings.ToUpper(matchedHost.MAC))
			}
			if len(vh.Members) > 0 {
				hostItem.Members = make([]model.TopologyVirtualMemberTelemetry, 0, len(vh.Members))
				for _, m := range vh.Members {
					if m.SelfGateway {
						hostItem.Members = append(hostItem.Members, model.TopologyVirtualMemberTelemetry{
							Name:        firstNonEmptyStr(m.Name, sys.Host),
							IP:          firstNonEmptyStr(sys.LanIP, site.GatewayIP, m.IP),
							MAC:         m.MAC,
							Role:        firstNonEmptyStr(m.Role, "router"),
							SelfGateway: true,
							Online:      true,
						})
						continue
					}
					mc := matchTopologyClient(clientByMAC, clientByIP, m.MAC, m.IP)
					mem := model.TopologyVirtualMemberTelemetry{
						Name:   m.Name,
						IP:     m.IP,
						MAC:    m.MAC,
						Role:   m.Role,
						Online: mc != nil && mc.Online,
					}
					if mc != nil {
						mem.Name = firstNonEmptyStr(mc.Alias, mem.Name, mc.Hostname)
						mem.IP = firstNonEmptyStr(mem.IP, mc.IP)
						mem.MAC = firstNonEmptyStr(mem.MAC, strings.ToUpper(mc.MAC))
						mem.Role = firstNonEmptyStr(mem.Role, mc.Role)
					}
					hostItem.Members = append(hostItem.Members, mem)
				}
			}
			out.VirtualizationHosts = append(out.VirtualizationHosts, hostItem)
		}
	}

	if len(tl.WiredAttachments) > 0 {
		out.WiredAttachments = make([]model.TopologyWiredAttachmentTelemetry, 0, len(tl.WiredAttachments))
		for _, wa := range tl.WiredAttachments {
			out.WiredAttachments = append(out.WiredAttachments, model.TopologyWiredAttachmentTelemetry{
				MAC:       wa.MAC,
				IP:        wa.IP,
				Name:      wa.Name,
				Uplink:    wa.Uplink,
				PortLabel: wa.PortLabel,
			})
		}
	}

	return out
}
