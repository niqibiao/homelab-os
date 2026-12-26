package wireless

import (
	"testing"

	"homelab-agent/internal/config"
)

func makeAsuswrtTestSite() *config.SiteConfig {
	s := &config.SiteConfig{
		GatewayIP: "192.0.2.1",
		LANSubnet: "192.0.2.0/24",
		APNodes: []config.APNode{
			{
				ID:       "ap-main",
				Name:     "Example Main AP",
				Model:    "ExampleAP-AX",
				IP:       "192.0.2.2",
				MAC:      "02:00:00:00:01:01",
				SSHHost:  "192.0.2.2",
				SSHPort:  222,
				SSHUser:  "apreader",
				Firmware: "asuswrt",
			},
		},
	}
	s.Normalize()
	return s
}

func TestParseAsuswrtBatch_RadiosStationsAndHints(t *testing.T) {
	raw := `===IFMETA===
WL_IFNAMES=eth6 eth7
LAN_IFNAMES=eth1 eth2 eth6 eth7 wl0.1
wl0	eth6	1	2	Example-Home-24G
wl1	eth7	1	1	Example-Home-5G
wl0.1	wl0.1	1	2	Example-IoT
wl1.1	wl1.1	0	1	Example-Guest-Off
===WL_IF:eth6===
SSID: "Example-Home-24G"
Mode: Managed	RSSI: 0 dBm	SNR: 0 dB	noise: -86 dBm	Channel: 8
BSSID: 02:00:00:00:01:02	Capability: ESS RRM
HE Capable:
	Chanspec: 2.4GHz channel 8 20MHz (0x1008)
	Primary channel: 8
===WL_CHANSPEC:eth6===
8 (0x1008)
===WL_TXPWR:eth6===
Maximum Tx Power Target (chanspec:0x1008):	26.00  26.00  26.00
===WL_ASSOC:eth6===
===STA:02:00:00:AA:00:01===
RSSI=-54
	 in network 3600 seconds
	 tx ucast bytes: 1073741824
	 rx ucast bytes: 536870912
	 rate of last tx pkt: 72200 kbps - 19500 kbps
	 rate of last rx pkt: 6000 kbps
===WL_IF:eth7===
SSID: "Example-Home-5G"
Mode: Managed	RSSI: 0 dBm	SNR: 0 dB	noise: -87 dBm	Channel: 44/80
HE Capable:
	Chanspec: 5GHz channel 42 80MHz (0xe22a)
	Primary channel: 44
===WL_CHANSPEC:eth7===
44/80 (0xe22a)
===WL_TXPWR:eth7===
TxPower is 127 qdbm, 25.25 dbm, 335 mW  Override is Off
===WL_ASSOC:eth7===
===STA:02:00:00:AA:00:02===
RSSI=0
	 in network 7200 seconds
	 tx ucast bytes: 2147483648
	 rx ucast bytes: 1073741824
	 rate of last tx pkt: 1020830 kbps - 612500 kbps
	 rate of last rx pkt: 864000 kbps
	 per antenna average rssi of rx data frames: -49 -46 -51 0
===STA:02:00:00:AA:00:03===
RSSI=0
	 in network 120 seconds
===WL_IF:wl0.1===
SSID: "Example-IoT"
Mode: Managed	RSSI: 0 dBm	SNR: 0 dB	noise: -85 dBm	Channel: 8
===WL_CHANSPEC:wl0.1===
8 (0x1008)
===WL_TXPWR:wl0.1===
Maximum Tx Power Target (chanspec:0x1008):	20.00
===WL_ASSOC:wl0.1===
===STA:02:00:00:AA:00:04===
RSSI=-62
	 in network 900 seconds
===DNSMASQ_LEASES===
43200 02:00:00:aa:00:01 192.0.2.31 smart-plug-a *
18000 02:00:00:aa:00:02 192.0.2.32 DisplayPanel *
25000 02:00:00:aa:00:03 192.0.2.33 * *
19000 02:00:00:aa:00:04 192.0.2.34 sensor-node *
12000 02:00:00:bb:00:01 192.0.2.50 office-nas *
===DHCP_STATICLIST===
<02:00:00:BB:00:01>192.0.2.50>>StaticNAS><02:00:00:AA:00:02>192.0.2.32>>
===CUSTOM_CLIENTLIST===
Bedroom-Plug>02:00:00:AA:00:01>0>70>>>>><Example Vendor Corp>02:00:00:AA:00:02>0>0>>>>><MyPhone>02:00:00:AA:00:03>0>10>>>>>
===CLIENTLIST_JSON===
{"02:00:00:00:01:02":{"5G":{"02:00:00:AA:00:03":{"ip":"192.0.2.33","rssi":"-59"}},"2G":{"02:00:00:AA:00:01":{"ip":"192.0.2.99","rssi":"-70"}}}}
===NMP_CL_JSON===
{"02:00:00:AA:00:01":{"name":"plug","vendor":"Example Plug Inc","vendorclass":"Example Plug","type":70,"os_type":0},"02:00:00:AA:00:02":{"name":"DisplayPanel","vendor":"Example Vendor Corp Ltd","vendorclass":"Example Vendor Corp","type":0,"os_type":0},"02:00:00:AA:00:04":{"name":"IEEE Registration Authority","vendor":"IEEE Registration Authority","vendorclass":"IEEE Registration Authority","type":0,"os_type":0}}
`

	snap, ok := ParseAsuswrtBatch(makeAsuswrtTestSite(), raw)
	if !ok {
		t.Fatal("expected ParseAsuswrtBatch to succeed")
	}
	if len(snap.Radios) != 3 {
		t.Fatalf("len(Radios) = %d, want 3: %+v", len(snap.Radios), snap.Radios)
	}
	if snap.Radios[0].Band != "2.4 GHz" || snap.Radios[0].Channel != 8 || snap.Radios[0].WidthMHz != 20 || snap.Radios[0].TxPowerDbm != 26 || snap.Radios[0].ClientsCount != 1 {
		t.Fatalf("unexpected 2.4G radio: %+v", snap.Radios[0])
	}
	if snap.Radios[1].Band != "5 GHz" || snap.Radios[1].Channel != 44 || snap.Radios[1].WidthMHz != 80 || snap.Radios[1].TxPowerDbm != 25 || snap.Radios[1].ClientsCount != 2 {
		t.Fatalf("unexpected 5G radio: %+v", snap.Radios[1])
	}

	// Station 1: 2.4G, custom nickname wins, DHCP IP wins over stale clientlist.json IP.
	s1 := snap.Stations["02:00:00:AA:00:01"]
	if s1.Band != "2.4g" || s1.SSID != "Example-Home-24G" || s1.IP != "192.0.2.31" || s1.Hostname != "Bedroom-Plug" {
		t.Fatalf("unexpected s1: %+v", s1)
	}
	if s1.SignalDbm != -54 || s1.SNR != 32 || s1.LinkSpeedMbps != 72 || s1.UptimeSec != 3600 || s1.TotalRxGB != 1 || s1.TotalTxGB != 0.5 {
		t.Fatalf("unexpected s1 metrics: %+v", s1)
	}
	if s1.Model != "Smart Plug" {
		t.Fatalf("s1.Model = %q, want Smart Plug", s1.Model)
	}
	if !snap.Hints["02:00:00:AA:00:01"].CustomExplicit {
		t.Fatal("expected user-defined custom_clientlist name to set CustomExplicit=true")
	}
	if snap.Hints["02:00:00:AA:00:02"].CustomExplicit {
		t.Fatal("expected vendorclass copy in custom_clientlist to set CustomExplicit=false")
	}

	// Station 2: 5G, custom_clientlist equals vendorclass so real DHCP hostname wins; per-antenna RSSI fallback.
	s2 := snap.Stations["02:00:00:AA:00:02"]
	if s2.Band != "5g" || s2.Hostname != "DisplayPanel" || !s2.FixedIP || s2.SignalDbm != -46 || s2.SNR != 41 || s2.LinkSpeedMbps != 1021 {
		t.Fatalf("unexpected s2: %+v", s2)
	}

	// Station 3: 5G, fallback RSSI from clientlist.json, custom name & iPhone typeID=10.
	s3 := snap.Stations["02:00:00:AA:00:03"]
	if s3.Band != "5g" || s3.Hostname != "MyPhone" || s3.Model != "Apple iPhone" || s3.SignalDbm != -59 || s3.SNR != 28 {
		t.Fatalf("unexpected s3: %+v", s3)
	}

	// Station 4: Guest/IoT sub-interface classified as iot; IEEE Registration Authority placeholder ignored.
	s4 := snap.Stations["02:00:00:AA:00:04"]
	if s4.Band != "iot" || s4.Hostname != "sensor-node" || s4.Model != "" {
		t.Fatalf("unexpected s4: %+v", s4)
	}

	// Wired hint present in Hints with static flag and hostname, never added to wireless Stations.
	if _, isWireless := snap.Stations["02:00:00:BB:00:01"]; isWireless {
		t.Fatal("wired DHCP lease must not be added to wireless Stations")
	}
	hWired := snap.Hints["02:00:00:BB:00:01"]
	if hWired.IP != "192.0.2.50" || hWired.Hostname != "StaticNAS" || !hWired.FixedIP {
		t.Fatalf("unexpected wired hint: %+v", hWired)
	}
}

func TestParseAsuswrtRadios_AndInvalidInput(t *testing.T) {
	if _, ok := ParseAsuswrtBatch(makeAsuswrtTestSite(), ""); ok {
		t.Fatal("empty batch output must fail")
	}
	if _, ok := ParseAsuswrtRadios(makeAsuswrtTestSite(), "===IFMETA===\n"); ok {
		t.Fatal("missing interfaces must fail radios parse")
	}

	raw := `===IFMETA===
wl0	eth6	1	2	Example-24G
wl1	eth7	1	1	Example-5G
===WL_IF:eth6===
SSID: "Example-24G"
Mode: Managed	noise: -88 dBm	Channel: 1
===WL_CHANSPEC:eth6===
1 (0x1001)
===WL_TXPWR:eth6===
Maximum Tx Power Target (chanspec:0x1001):	22.00
===WL_STACOUNT:eth6===
9
===WL_IF:eth7===
SSID: "Example-5G"
Mode: Managed	noise: -90 dBm	Channel: 36/80
===WL_CHANSPEC:eth7===
36/80 (0xe02a)
===WL_TXPWR:eth7===
Maximum Tx Power Target (chanspec:0xe02a):	24.00
===WL_STACOUNT:eth7===
4
`
	radios, ok := ParseAsuswrtRadios(makeAsuswrtTestSite(), raw)
	if !ok || len(radios) != 2 {
		t.Fatalf("expected 2 radios, got (%+v, %v)", radios, ok)
	}
	if radios[0].ClientsCount != 9 || radios[1].ClientsCount != 4 || radios[1].FreqGHz != "5.180 GHz" {
		t.Fatalf("unexpected radios: %+v", radios)
	}
}

func TestParseRouterHints_RawAndTruncatedVendorNotExplicit(t *testing.T) {
	sections := map[string]string{
		"DNSMASQ_LEASES": "3600 02:00:00:cc:00:01 192.0.2.41 SC-AI15 *\n" +
			"3600 02:00:00:cc:00:02 192.0.2.42 aupu-bhf_light-se2_mibt0001 *\n" +
			"3600 02:00:00:cc:00:03 192.0.2.43 user-desk *\n",
		"CUSTOM_CLIENTLIST": "Guangzhou Shiyuan Electronic Te>02:00:00:CC:00:01>0>0>>>>>" +
			"<aupu-bhf_light-se2_mibt0001>02:00:00:CC:00:02>0>0>>>>>" +
			"<Studio-Box>02:00:00:CC:00:03>0>0>>>>>",
		"NMP_CL_JSON": `{"02:00:00:CC:00:01":{"name":"SC-AI15","vendor":"Guangzhou Shiyuan Electronic Technology Company Limited","vendorclass":""}}`,
	}
	hints, _ := parseRouterHints(sections)
	if h := hints["02:00:00:CC:00:01"]; h.Hostname != "SC-AI15" || h.CustomExplicit {
		t.Fatalf("truncated vendor should defer to dhcp hostname and CustomExplicit=false: %+v", h)
	}
	if h := hints["02:00:00:CC:00:02"]; h.CustomExplicit {
		t.Fatalf("raw protocol name in custom_clientlist must not be explicit: %+v", h)
	}
	if h := hints["02:00:00:CC:00:03"]; h.Hostname != "Studio-Box" || !h.CustomExplicit {
		t.Fatalf("real user custom name should win with CustomExplicit=true: %+v", h)
	}
}
