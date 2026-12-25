package main

import (
	"testing"

	"homelab-agent/internal/config"
	gw "homelab-agent/internal/gateway"
)

func TestBuildTopologyLayoutTelemetry(t *testing.T) {
	if got := buildTopologyLayoutTelemetry(nil, nil, nil, SystemTelemetry{}, nil); got != nil {
		t.Fatalf("expected nil for nil site, got %+v", got)
	}
	if got := buildTopologyLayoutTelemetry(config.Default(), nil, nil, SystemTelemetry{}, nil); got != nil {
		t.Fatalf("expected nil when topologyLayout unconfigured, got %+v", got)
	}

	site := &config.SiteConfig{
		GatewayIP: "192.0.2.102",
		LANSubnet: "192.0.2.0/24",
		TopologyLayout: &config.TopologyLayoutConfig{
			OpticalModem: &config.TopologyOpticalModem{
				ID:                "optical-modem",
				Name:              "Optical-Modem",
				Model:             "ONT-Bridge",
				IP:                "198.51.100.1",
				MAC:               "02:00:00:00:01:00",
				ProbePort:         80,
				DownlinkPortLabel: "1GbE PPPoE",
			},
			PrimaryRouter: &config.TopologyPrimaryRouter{
				ID:       "primary-router",
				APNodeID: "ap-main",
				Name:     "Primary-Router",
				IP:       "192.0.2.1",
				MAC:      "02:00:00:00:01:01",
			},
			Switches: []config.TopologySwitch{
				{ID: "sw-1", Name: "Switch-L1", Model: "Switch-Model-A", IP: "192.0.2.2", MAC: "02:00:00:00:01:10", Uplink: "primary-router", UplinkPortLabel: "1GbE"},
				{ID: "sw-2", Name: "Switch-L2", Model: "Switch-Model-B", IP: "192.0.2.3", MAC: "02:00:00:00:01:11", Uplink: "sw-1"},
			},
			VirtualizationHosts: []config.TopologyVirtualizationHost{
				{
					ID:     "hv-1",
					Name:   "Hypervisor-1",
					IP:     "192.0.2.30",
					MAC:    "02:00:00:00:01:20",
					Uplink: "sw-2",
					Members: []config.TopologyVirtualMember{
						{Name: "Side-Gateway", IP: "192.0.2.102", MAC: "02:00:00:00:01:99", SelfGateway: true},
						{Name: "App-Host", IP: "192.0.2.40", MAC: "02:00:00:00:01:40", Role: "server"},
						{Name: "Offline-VM", IP: "192.0.2.41", MAC: "02:00:00:00:01:41", Role: "monitor"},
					},
				},
			},
			WiredAttachments: []config.TopologyWiredAttachment{
				{IP: "192.0.2.50", MAC: "02:00:00:00:01:50", Uplink: "primary-router", PortLabel: "1GbE"},
			},
			DefaultWiredUplink: "sw-2",
		},
	}
	site.Normalize()

	apNodes := []APNodeTelemetry{
		{ID: "ap-main", Name: "Primary-Router", Model: "Router-AX", IP: "192.0.2.1", MAC: "02:00:00:00:01:01", Channel5g: "CH 44 / 80 MHz", Channel24g: "CH 8 / 20 MHz", Online: true},
	}
	clients := []ClientTelemetry{
		{MAC: "02:00:00:00:01:10", IP: "192.0.2.73", Hostname: "sw1", Model: "EXAMPLE NETWORKING TECHNOLOGIES CO.,LTD.", Online: true, RxMbps: 1.5, TxMbps: 0.4},
		{MAC: "02:00:00:00:01:11", IP: "192.0.2.3", Hostname: "sw2", Online: false},
		{MAC: "02:00:00:00:01:20", IP: "192.0.2.30", Hostname: "hv1", Alias: "Hypervisor-Custom", Online: true},
		{MAC: "02:00:00:00:01:40", IP: "192.0.2.40", Hostname: "app", Online: true},
		{MAC: "02:00:00:00:01:ff", IP: "192.0.2.41", Hostname: "impostor", Online: true},
	}
	sys := SystemTelemetry{Host: "Side-GW-Live", LanIP: "192.0.2.101"}
	probeLat := 1.6
	modemProbe := &gw.OpticalModemProbeResult{Online: true, ProbeStatus: "tcp_ok", LatencyMs: &probeLat}

	got := buildTopologyLayoutTelemetry(site, clients, apNodes, sys, modemProbe)
	if got == nil || got.OpticalModem == nil || got.PrimaryRouter == nil {
		t.Fatal("expected populated topologyLayout telemetry")
	}
	if !got.OpticalModem.Online || got.OpticalModem.ProbeStatus != "tcp_ok" || got.OpticalModem.IP != "198.51.100.1" || got.OpticalModem.Model != "ONT-Bridge" || got.OpticalModem.DownlinkPortLabel != "1GbE PPPoE" {
		t.Fatalf("unexpected opticalModem telemetry: %+v", got.OpticalModem)
	}
	if gotNoProbe := buildTopologyLayoutTelemetry(site, clients, apNodes, sys, nil); gotNoProbe.OpticalModem.Online || gotNoProbe.OpticalModem.ProbeStatus != "pending" {
		t.Fatalf("nil probe must never fabricate online modem, got %+v", gotNoProbe.OpticalModem)
	}
	if !got.PrimaryRouter.Online || got.PrimaryRouter.Channel5g != "CH 44 / 80 MHz" || got.PrimaryRouter.Channel24g != "CH 8 / 20 MHz" {
		t.Fatalf("unexpected primary router telemetry: %+v", got.PrimaryRouter)
	}
	if !got.Switches[0].Online || got.Switches[0].IP != "192.0.2.73" || got.Switches[0].Model != "Switch-Model-A" || got.Switches[0].RxMbps == nil || *got.Switches[0].RxMbps != 1.5 {
		t.Fatalf("expected switch 0 to follow live IP 192.0.2.73 and keep explicit model Switch-Model-A, got %+v", got.Switches[0])
	}
	if got.Switches[1].Online || got.Switches[1].IP != "192.0.2.3" || got.Switches[1].Model != "Switch-Model-B" {
		t.Fatalf("offline switch must stay online=false with fallback IP and explicit model, got %+v", got.Switches[1])
	}
	// After DHCP renewal to reserved IP, switch follows the new live IP.
	clients[0].IP = "192.0.2.2"
	gotRenewed := buildTopologyLayoutTelemetry(site, clients, apNodes, sys, modemProbe)
	if !gotRenewed.Switches[0].Online || gotRenewed.Switches[0].IP != "192.0.2.2" || gotRenewed.Switches[0].Model != "Switch-Model-A" {
		t.Fatalf("expected renewed switch IP 192.0.2.2, got %+v", gotRenewed.Switches[0])
	}
	hv := got.VirtualizationHosts[0]
	if !hv.Online || hv.Name != "Hypervisor-Custom" {
		t.Fatalf("unexpected hypervisor telemetry: %+v", hv)
	}
	if !hv.Members[0].SelfGateway || !hv.Members[0].Online || hv.Members[0].IP != "192.0.2.101" {
		t.Fatalf("selfGateway must track runtime sys.LanIP, got %+v", hv.Members[0])
	}
	if !hv.Members[1].Online {
		t.Fatalf("expected App-Host online, got %+v", hv.Members[1])
	}
	if hv.Members[2].Online {
		t.Fatalf("Offline-VM must reject IP match with conflicting MAC and stay offline, got %+v", hv.Members[2])
	}
}
