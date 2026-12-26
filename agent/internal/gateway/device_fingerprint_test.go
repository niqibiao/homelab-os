package gateway

import "testing"

func TestFingerprintDevice_PublicPatternsAndPreservation(t *testing.T) {
	syn := func(oui string) string { return oui + ":00:00:01" }

	cases := []struct {
		name           string
		mac            string
		rawHost        string
		curModel       string
		vendor         string
		customExplicit bool
		protoName      string
		protoModel     string
		wantDisplay    string
		wantModel      string
	}{
		{
			name:        "haier unverified 4-digit code preserved without guessing",
			mac:         syn("34:29:EF"),
			rawHost:     "uplus-haier-0501-abcd-v5-sapz",
			curModel:    "Qingdao Haier Technology Co.,Ltd",
			wantDisplay: "Haier Smart Appliance (0501)",
			wantModel:   "Haier Smart Appliance (0501)",
		},
		{
			name:        "haier ac code maps to smart ac",
			mac:         syn("34:29:EF"),
			rawHost:     "uplus-haier-ac-abcd-v6-sapz",
			wantDisplay: "Haier Smart AC",
			wantModel:   "Haier Smart AC",
		},
		{
			name:        "aupu bath heater se2",
			mac:         syn("D4:43:8A"),
			rawHost:     "aupu-bhf_light-se2_mibt0001",
			wantDisplay: "AUPU Bath Heater SE2",
			wantModel:   "AUPU Bath Heater SE2",
		},
		{
			name:        "chuangmi mijia smart plug 2",
			mac:         syn("CC:B5:D1"),
			rawHost:     "chuangmi-plug-212a01_mibt0001",
			curModel:    "Smart Plug",
			wantDisplay: "Mijia Smart Plug 2 (212a01)",
			wantModel:   "Mijia Smart Plug 2 (212a01)",
		},
		{
			name:        "orvibo s30c smart plug",
			mac:         syn("CC:50:E3"),
			rawHost:     "ORVIBO-S30C",
			curModel:    "Espressif Inc.",
			wantDisplay: "ORVIBO Smart Plug S30C",
			wantModel:   "ORVIBO Smart Plug S30C",
		},
		{
			name:        "daikin dta117 gateway",
			mac:         syn("60:18:03"),
			rawHost:     "DTA117D611",
			curModel:    "Daikin Air-conditioning (Shanghai) Co., Ltd.",
			wantDisplay: "Daikin AC Gateway (DTA117D611)",
			wantModel:   "Daikin AC Gateway (DTA117D611)",
		},
		{
			name:        "midea ac by vendor name",
			mac:         syn("70:86:CE"),
			rawHost:     "GD Midea Air-Conditioning Equip",
			curModel:    "GD Midea Air-Conditioning Equipment Co.,Ltd.",
			wantDisplay: "Midea Smart AC",
			wantModel:   "Midea Smart AC",
		},
		{
			name:        "xmitech battery camera keeps suffix",
			mac:         syn("FC:CD:2F"),
			rawHost:     "XMitech-BatCam-4C541",
			curModel:    "IP Camera",
			wantDisplay: "Battery Camera (4C541)",
			wantModel:   "XMitech Battery Camera",
		},
		{
			name:        "cvte smart terminal keeps model code",
			mac:         syn("1C:2F:A2"),
			rawHost:     "SC-AI15",
			curModel:    "Guangzhou Shiyuan Electronic Technology Company Limited",
			wantDisplay: "CVTE Smart Terminal SC-AI15",
			wantModel:   "CVTE Smart Terminal SC-AI15",
		},
		{
			name:        "apple oui enriches model while preserving short custom hostname",
			mac:         syn("1C:8E:2A"),
			rawHost:     "alex-phone",
			wantDisplay: "",
			wantModel:   "Apple, Inc.",
		},
		{
			name:           "explicit custom router label is never overwritten",
			mac:            syn("34:29:EF"),
			rawHost:        "Guest-Unit",
			customExplicit: true,
			protoName:      "Friendly Device",
			protoModel:     "Model-X",
			wantDisplay:    "",
			wantModel:      "Model-X",
		},
		{
			name:        "discovered mdns friendly name beats generic iPhone hostname",
			mac:         "02:00:00:00:00:31",
			rawHost:     "iPhone",
			curModel:    "Apple iPhone",
			protoName:   "Demo-iPhone",
			protoModel:  "iPhone16,1",
			wantDisplay: "Demo-iPhone",
			wantModel:   "Apple iPhone",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotD, gotM := FingerprintDevice(tc.mac, tc.rawHost, tc.curModel, tc.vendor, tc.customExplicit, tc.protoName, tc.protoModel)
			if gotD != tc.wantDisplay || gotM != tc.wantModel {
				t.Fatalf("got display=%q model=%q, want display=%q model=%q", gotD, gotM, tc.wantDisplay, tc.wantModel)
			}
		})
	}
}
