package gateway

import (
	"regexp"
	"strings"
)

type ouiEntry struct {
	vendorID string
	vendor   string
}

// Public IEEE globally-assigned 3-byte OUI prefixes only (no full device MACs).
var knownOUIPrefixes = map[string]ouiEntry{
	"1C:8E:2A": {"apple", "Apple, Inc."},
	"F0:18:98": {"apple", "Apple, Inc."},
	"A4:83:E7": {"apple", "Apple, Inc."},
	"3C:22:FB": {"apple", "Apple, Inc."},
	"70:56:81": {"apple", "Apple, Inc."},
	"88:66:5A": {"apple", "Apple, Inc."},
	"8C:26:AA": {"apple", "Apple, Inc."},
	"D0:A6:37": {"apple", "Apple, Inc."},
	"C8:69:CD": {"apple", "Apple, Inc."},
	"34:29:EF": {"haier", "Qingdao Haier Technology Co., Ltd."},
	"60:18:03": {"daikin", "Daikin Air-conditioning (Shanghai) Co., Ltd."},
	"70:86:CE": {"midea", "GD Midea Air-Conditioning Equipment Co., Ltd."},
	"AC:72:DD": {"midea", "Midea Group Smart Home"},
	"CC:50:E3": {"espressif", "Espressif Inc."},
	"CC:B5:D1": {"xiaomi", "Beijing Xiaomi Mobile Software Co., Ltd."},
	"D4:43:8A": {"xiaomi", "Xiaomi / MiBT IoT"},
	"50:4F:3B": {"xiaomi", "Xiaomi Communications"},
	"28:6C:07": {"xiaomi", "Xiaomi Communications"},
	"64:90:C1": {"xiaomi", "Xiaomi IoT"},
	"CC:D8:43": {"xiaomi", "Xiaomi Smart Camera"},
	"1C:2F:A2": {"cvte", "Guangzhou Shiyuan Electronic Technology"},
	"FC:CD:2F": {"xmitech", "XMitech"},
}

var (
	reHaierUPlus   = regexp.MustCompile(`(?i)\buplus-haier-([a-z0-9]{2,8})(?:-[a-z0-9]+)*`)
	reAupuBath     = regexp.MustCompile(`(?i)\baupu-bhf_light(?:-([a-z0-9]+))?`)
	reChuangmiPlug = regexp.MustCompile(`(?i)\bchuangmi-plug(?:-([a-z0-9]+))?`)
	reOrviboPlug   = regexp.MustCompile(`(?i)\borvibo[-_]?(s30[a-z0-9]*)`)
	reDaikinGW     = regexp.MustCompile(`(?i)\b(dta117[a-z0-9]*)`)
	reXMitechCam   = regexp.MustCompile(`(?i)\bxmitech[-_]?batcam(?:[-_]?([a-z0-9]+))?`)
	reCVTESmart    = regexp.MustCompile(`(?i)\b(sc-ai[0-9]+[a-z0-9]*)`)
	reMideaAC      = regexp.MustCompile(`(?i)(?:\bmidea[._-]ac\b|gd midea air-conditioning)`)
)

// LookupOUI returns the known vendor metadata for a 6-byte MAC's 3-byte OUI prefix.
func LookupOUI(mac string) (vendorID, vendorName string, ok bool) {
	s := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(mac), "-", ":"))
	if len(s) < 8 {
		return "", "", false
	}
	ent, found := knownOUIPrefixes[s[:8]]
	return ent.vendorID, ent.vendor, found
}

// IsRawOrGenericClientName reports whether name is empty, an IP address, a generic
// OS/vendor placeholder, or a raw IoT protocol hostname that benefits from friendly formatting.
func IsRawOrGenericClientName(name string) bool {
	s := strings.TrimSpace(name)
	if s == "" || s == "*" || s == "-" {
		return true
	}
	if CleanHostname(s) == "" {
		return true
	}
	low := strings.ToLower(s)
	switch low {
	case "iphone", "ipad", "watch", "mac", "apple", "android", "pc", "unknown", "wps access point":
		return true
	}
	for _, prefix := range []string{
		"uplus-haier-",
		"aupu-bhf_light",
		"chuangmi-plug",
		"orvibo-",
		"dta117",
		"xmitech-batcam",
		"sc-ai",
		"midea_",
		"android-dhcp-",
		"guangzhou shiyuan electronic",
		"gd midea air-conditioning",
		"qingdao haier technology",
		"daikin air-conditioning",
		"beijing xiaomi mobile",
		"espressif",
		"ieee registration authority",
		"nintendo co",
		"telrad",
		"msft ",
	} {
		if strings.HasPrefix(low, prefix) {
			return true
		}
	}
	return false
}

func isGenericModelLabel(model string) bool {
	low := strings.ToLower(strings.TrimSpace(model))
	if low == "" {
		return true
	}
	for _, p := range []string{
		"ieee registration authority",
		"espressif",
		"qingdao haier",
		"daikin air-conditioning",
		"gd midea air-conditioning",
		"guangzhou shiyuan electronic",
		"beijing xiaomi mobile",
		"ip camera",
		"smart plug",
	} {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func matchPublicFingerprint(combined, vendorID string) (fpName, fpModel string) {
	if m := reHaierUPlus.FindStringSubmatch(combined); len(m) >= 2 {
		code := strings.ToUpper(m[1])
		if code == "AC" {
			return "Haier Smart AC", "Haier Smart AC"
		}
		label := "Haier Smart Appliance (" + code + ")"
		return label, label
	}
	if m := reAupuBath.FindStringSubmatch(combined); len(m) >= 1 {
		if len(m) >= 2 && m[1] != "" {
			label := "AUPU Bath Heater " + strings.ToUpper(m[1])
			return label, label
		}
		return "AUPU Bath Heater", "AUPU Bath Heater"
	}
	if m := reChuangmiPlug.FindStringSubmatch(combined); len(m) >= 1 {
		ver := ""
		if len(m) >= 2 {
			ver = strings.ToLower(m[1])
		}
		if ver == "212a01" {
			return "Mijia Smart Plug 2 (212a01)", "Mijia Smart Plug 2 (212a01)"
		}
		if ver != "" {
			label := "Chuangmi Smart Plug (" + ver + ")"
			return label, label
		}
		return "Chuangmi Smart Plug", "Chuangmi Smart Plug"
	}
	if m := reOrviboPlug.FindStringSubmatch(combined); len(m) >= 2 {
		label := "ORVIBO Smart Plug " + strings.ToUpper(m[1])
		return label, label
	}
	if m := reDaikinGW.FindStringSubmatch(combined); len(m) >= 2 {
		label := "Daikin AC Gateway (" + strings.ToUpper(m[1]) + ")"
		return label, label
	}
	if reMideaAC.MatchString(combined) {
		return "Midea Smart AC", "Midea Smart AC"
	}
	if m := reXMitechCam.FindStringSubmatch(combined); len(m) >= 1 {
		if len(m) >= 2 && m[1] != "" {
			return "Battery Camera (" + strings.ToUpper(m[1]) + ")", "XMitech Battery Camera"
		}
		return "Battery Camera", "XMitech Battery Camera"
	}
	if m := reCVTESmart.FindStringSubmatch(combined); len(m) >= 2 {
		label := "CVTE Smart Terminal " + strings.ToUpper(m[1])
		return label, label
	}
	if vendorID == "apple" {
		return "", "Apple, Inc."
	}
	return "", ""
}

// FingerprintDevice computes an optional friendly display name and enriched model string
// from public protocol patterns, OUI prefixes, and discovered Bonjour/SSDP/NetBIOS hints.
// Explicit user hostnames and custom router labels are never overwritten by displayName.
func FingerprintDevice(mac, rawHostname, curModel, vendor string, customExplicit bool, protoName, protoModel string) (displayName, model string) {
	vendorID, ouiVendor, hasOUI := LookupOUI(mac)
	combined := strings.TrimSpace(strings.Join([]string{rawHostname, curModel, vendor, protoModel}, " "))
	fpName, fpModel := matchPublicFingerprint(combined, vendorID)

	model = strings.TrimSpace(curModel)
	cleanProtoModel := cleanProtoText(protoModel)
	switch {
	case cleanProtoModel != "" && isGenericModelLabel(model):
		model = cleanProtoModel
	case fpModel != "" && isGenericModelLabel(model):
		model = fpModel
	case model == "" && hasOUI:
		model = ouiVendor
	}

	if customExplicit {
		return "", model
	}
	cleanProtoName := cleanProtoText(protoName)
	rawIsGeneric := IsRawOrGenericClientName(rawHostname)
	switch {
	case cleanProtoName != "" && !IsRawOrGenericClientName(cleanProtoName) && rawIsGeneric:
		displayName = cleanProtoName
	case fpName != "" && rawIsGeneric:
		displayName = fpName
	}
	return displayName, model
}
