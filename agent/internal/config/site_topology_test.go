package config

import "testing"

func TestTopologyLayoutNormalization(t *testing.T) {
	cfg := &SiteConfig{
		LANSubnet: "192.0.2.0/24",
		TopologyLayout: &TopologyLayoutConfig{
			OpticalModem: &TopologyOpticalModem{
				Name:              " Optical-Modem ",
				Model:             " ONT-Bridge ",
				IP:                "198.51.100.1",
				MAC:               "02-00-00-00-01-00",
				DownlinkPortLabel: " 1GbE PPPoE ",
			},
			PrimaryRouter: &TopologyPrimaryRouter{
				APNodeID: "ap-main",
				Name:     " Primary-Router ",
				Model:    "Router-AX",
				IP:       "192.0.2.1",
				MAC:      "02-00-00-00-01-01",
			},
			Switches: []TopologySwitch{
				{ID: "sw-1", Name: "Switch-L1", Model: "Switch-2008", IP: "192.0.2.2", MAC: "02-00-00-00-01-10", UplinkPortLabel: "1GbE"},
				{ID: "sw-1", Name: "Duplicate Switch"},
				{ID: "sw-2", Model: "Switch-106", IP: "192.0.2.3", MAC: "02:00:00:00:01:11", Uplink: "sw-1"},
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
	if tl == nil || tl.OpticalModem == nil || tl.PrimaryRouter == nil {
		t.Fatal("expected normalized opticalModem and primaryRouter")
	}
	if tl.OpticalModem.ID != "optical-modem" || tl.OpticalModem.EffectiveProbePort() != 80 || tl.OpticalModem.MAC != "02:00:00:00:01:00" || tl.OpticalModem.DownlinkPortLabel != "1GbE PPPoE" {
		t.Fatalf("unexpected opticalModem defaults: %+v", tl.OpticalModem)
	}
	if !cfg.IsInfraMAC("02:00:00:00:01:00") {
		t.Fatal("optical modem MAC must be registered as infra MAC")
	}
	if got := cfg.LookupTopologyModel("02:00:00:00:01:10"); got != "Switch-2008" {
		t.Fatalf("expected explicit switch model Switch-2008, got %q", got)
	}
	if got := cfg.LookupTopologyModel("02:00:00:00:01:00"); got != "ONT-Bridge" {
		t.Fatalf("expected explicit modem model ONT-Bridge, got %q", got)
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

	empty := &SiteConfig{TopologyLayout: &TopologyLayoutConfig{OpticalModem: &TopologyOpticalModem{}, PrimaryRouter: &TopologyPrimaryRouter{}}}
	empty.Normalize()
	if empty.TopologyLayout != nil {
		t.Fatalf("expected empty topologyLayout collapsed to nil, got %+v", empty.TopologyLayout)
	}

	fallbackModem := &SiteConfig{
		ModemIP: "198.51.100.1",
		TopologyLayout: &TopologyLayoutConfig{
			OpticalModem: &TopologyOpticalModem{Name: "Bridge-Modem", ProbePort: 99999},
		},
	}
	fallbackModem.Normalize()
	if fallbackModem.TopologyLayout == nil || fallbackModem.TopologyLayout.OpticalModem == nil {
		t.Fatal("expected opticalModem with modemIp fallback")
	}
	if fallbackModem.TopologyLayout.OpticalModem.IP != "198.51.100.1" || fallbackModem.TopologyLayout.OpticalModem.EffectiveProbePort() != 80 {
		t.Fatalf("unexpected fallback opticalModem: %+v", fallbackModem.TopologyLayout.OpticalModem)
	}
	if (&TopologyOpticalModem{ProbePort: 8080}).EffectiveProbePort() != 8080 {
		t.Fatal("expected explicit probePort 8080 preserved")
	}
}
