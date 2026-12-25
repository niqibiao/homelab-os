package config

import "testing"

func TestTopologyLayoutNormalization(t *testing.T) {
	cfg := &SiteConfig{
		LANSubnet: "192.0.2.0/24",
		TopologyLayout: &TopologyLayoutConfig{
			PrimaryRouter: &TopologyPrimaryRouter{
				APNodeID: "ap-main",
				Name:     " Primary-Router ",
				IP:       "192.0.2.1",
				MAC:      "02-00-00-00-01-01",
			},
			Switches: []TopologySwitch{
				{ID: "sw-1", Name: "Switch-L1", IP: "192.0.2.20", MAC: "02-00-00-00-01-10", UplinkPortLabel: "2.5GbE"},
				{ID: "sw-1", Name: "Duplicate Switch"},
				{ID: "sw-2", IP: "192.0.2.21", MAC: "02:00:00:00:01:11", Uplink: "sw-1"},
				{ID: "", Name: "Invalid No ID"},
				{ID: "sw-empty"},
			},
			VirtualizationHosts: []TopologyVirtualizationHost{
				{
					ID:     "hv-1",
					Name:   "Hypervisor-1",
					IP:     "192.0.2.30",
					MAC:    "02:00:00:00:01:20",
					Uplink: "sw-2",
					Members: []TopologyVirtualMember{
						{Name: "Side-GW", SelfGateway: true},
						{Name: "App-Host", IP: "192.0.2.40", MAC: "02-00-00-00-01-40", Role: "server"},
						{Name: "Empty-Drop"},
					},
				},
				{ID: "hv-1", Name: "Duplicate HV"},
			},
			WiredAttachments: []TopologyWiredAttachment{
				{IP: "192.0.2.50", MAC: "02-00-00-00-01-50", Uplink: "ap-main", PortLabel: "1GbE"},
				{IP: "192.0.2.51"}, // missing uplink -> dropped
			},
			DefaultWiredUplink: " sw-2 ",
		},
	}
	cfg.Normalize()

	tl := cfg.TopologyLayout
	if tl == nil || tl.PrimaryRouter == nil {
		t.Fatal("expected normalized primaryRouter")
	}
	if tl.PrimaryRouter.ID != "ap-main" || tl.PrimaryRouter.Uplink != "isp" {
		t.Fatalf("unexpected primaryRouter defaults: %+v", tl.PrimaryRouter)
	}
	if !cfg.IsInfraMAC("02:00:00:00:01:01") || !cfg.IsInfraMAC("02:00:00:00:01:10") || !cfg.IsInfraMAC("02:00:00:00:01:11") {
		t.Fatal("primary router and switch MACs must be registered as infra MACs")
	}
	if cfg.IsInfraMAC("02:00:00:00:01:40") {
		t.Fatal("virtual member MAC must not be forced into infraMACSet")
	}
	if len(tl.Switches) != 2 {
		t.Fatalf("expected 2 deduplicated switches, got %+v", tl.Switches)
	}
	if tl.Switches[0].Uplink != "ap-main" || tl.Switches[0].MAC != "02:00:00:00:01:10" {
		t.Fatalf("unexpected switch 0: %+v", tl.Switches[0])
	}
	if tl.Switches[1].Name != "sw-2" || tl.Switches[1].Uplink != "sw-1" {
		t.Fatalf("unexpected switch 1: %+v", tl.Switches[1])
	}
	if len(tl.VirtualizationHosts) != 1 || len(tl.VirtualizationHosts[0].Members) != 2 {
		t.Fatalf("unexpected virtualizationHosts: %+v", tl.VirtualizationHosts)
	}
	if len(tl.WiredAttachments) != 1 || tl.WiredAttachments[0].MAC != "02:00:00:00:01:50" {
		t.Fatalf("unexpected wiredAttachments: %+v", tl.WiredAttachments)
	}
	if tl.DefaultWiredUplink != "sw-2" {
		t.Fatalf("expected trimmed defaultWiredUplink, got %q", tl.DefaultWiredUplink)
	}

	empty := &SiteConfig{TopologyLayout: &TopologyLayoutConfig{PrimaryRouter: &TopologyPrimaryRouter{}}}
	empty.Normalize()
	if empty.TopologyLayout != nil {
		t.Fatalf("expected empty topologyLayout collapsed to nil, got %+v", empty.TopologyLayout)
	}
}
