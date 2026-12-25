package wireless

import (
	"encoding/json"
	"net"
	"sort"
	"strconv"
	"strings"
)

func asusDeviceTypeModel(typeID int) string {
	switch typeID {
	case 4:
		return "NAS"
	case 5:
		return "IP Camera"
	case 9:
		return "Android Device"
	case 10:
		return "Apple iPhone"
	case 11, 14:
		return "Apple iPad"
	case 15, 21:
		return "Smart TV"
	case 30:
		return "Windows PC"
	case 70:
		return "Smart Plug"
	default:
		return ""
	}
}

func parseDnsmasqLeases(raw string, macSet map[string]bool) (names, ips map[string]string) {
	names = make(map[string]string)
	ips = make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 {
			continue
		}
		mac := normMAC(f[1])
		if mac == "" {
			continue
		}
		macSet[mac] = true
		if ip := net.ParseIP(strings.TrimSpace(f[2])); ip != nil && ip.To4() != nil {
			ips[mac] = ip.To4().String()
		}
		if host := cleanClientText(f[3]); host != "" {
			names[mac] = host
		}
	}
	return names, ips
}

func parseDhcpStaticList(raw string, macSet, fixedMACs map[string]bool) (names, ips map[string]string) {
	names = make(map[string]string)
	ips = make(map[string]string)
	for _, entry := range strings.Split(raw, "<") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		fields := strings.Split(entry, ">")
		if len(fields) < 2 {
			continue
		}
		mac := normMAC(fields[0])
		if mac == "" {
			continue
		}
		macSet[mac] = true
		fixedMACs[mac] = true
		if ip := net.ParseIP(strings.TrimSpace(fields[1])); ip != nil && ip.To4() != nil {
			ips[mac] = ip.To4().String()
		}
		if len(fields) >= 4 {
			if host := cleanClientText(fields[3]); host != "" {
				names[mac] = host
			}
		}
	}
	return names, ips
}

func parseCustomClientList(raw string, macSet map[string]bool, typeIDs map[string]int) map[string]string {
	names := make(map[string]string)
	for _, entry := range strings.Split(raw, "<") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		fields := strings.Split(entry, ">")
		if len(fields) < 2 {
			continue
		}
		mac := normMAC(fields[1])
		if mac == "" {
			continue
		}
		macSet[mac] = true
		if name := cleanClientText(fields[0]); name != "" {
			names[mac] = name
		}
		if len(fields) >= 4 {
			if tid, err := strconv.Atoi(strings.TrimSpace(fields[3])); err == nil && tid > 0 {
				typeIDs[mac] = tid
			}
		}
	}
	return names
}

func parseClientListJSON(raw string, macSet map[string]bool) (ips map[string]string, rssis map[string]int) {
	ips = make(map[string]string)
	rssis = make(map[string]int)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ips, rssis
	}
	var tree map[string]map[string]map[string]struct {
		IP   string `json:"ip"`
		RSSI string `json:"rssi"`
	}
	if json.Unmarshal([]byte(trimmed), &tree) != nil {
		return ips, rssis
	}
	for _, groups := range tree {
		for _, devs := range groups {
			for rawMAC, d := range devs {
				mac := normMAC(rawMAC)
				if mac == "" {
					continue
				}
				macSet[mac] = true
				if ip := net.ParseIP(strings.TrimSpace(d.IP)); ip != nil && ip.To4() != nil {
					ips[mac] = ip.To4().String()
				}
				if r, err := strconv.Atoi(strings.TrimSpace(d.RSSI)); err == nil && r < 0 && r >= -110 {
					rssis[mac] = r
				}
			}
		}
	}
	return ips, rssis
}

func parseNmpClientJSON(raw string, macSet map[string]bool, typeIDs map[string]int) map[string]nmpEntry {
	out := make(map[string]nmpEntry)
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return out
	}
	var entries map[string]nmpEntry
	if json.Unmarshal([]byte(trimmed), &entries) != nil {
		return out
	}
	for rawMAC, e := range entries {
		mac := normMAC(rawMAC)
		if mac == "" {
			continue
		}
		macSet[mac] = true
		out[mac] = e
		if e.Type > 0 && typeIDs[mac] == 0 {
			typeIDs[mac] = e.Type
		}
	}
	return out
}

func parseRouterHints(sections map[string]string) (map[string]RouterClientHint, map[string]int) {
	macSet := make(map[string]bool)
	fixedMACs := make(map[string]bool)
	typeIDs := make(map[string]int)

	dhcpNames, dhcpIPs := parseDnsmasqLeases(sections["DNSMASQ_LEASES"], macSet)
	staticNames, staticIPs := parseDhcpStaticList(sections["DHCP_STATICLIST"], macSet, fixedMACs)
	customNames := parseCustomClientList(sections["CUSTOM_CLIENTLIST"], macSet, typeIDs)
	clIPs, clRSSIs := parseClientListJSON(sections["CLIENTLIST_JSON"], macSet)
	nmpByMAC := parseNmpClientJSON(sections["NMP_CL_JSON"], macSet, typeIDs)

	macs := make([]string, 0, len(macSet))
	for m := range macSet {
		macs = append(macs, m)
	}
	sort.Strings(macs)

	hints := make(map[string]RouterClientHint, len(macs))
	for _, mac := range macs {
		nmp := nmpByMAC[mac]
		dhcpName := dhcpNames[mac]
		custom := customNames[mac]
		vc := cleanClientText(nmp.VendorClass)
		nmpVendor := cleanClientText(nmp.Vendor)
		nmpName := cleanClientText(nmp.Name)

		customLooksVendor := custom != "" &&
			((vc != "" && strings.EqualFold(custom, vc)) || (nmpVendor != "" && strings.HasPrefix(strings.ToLower(nmpVendor), strings.ToLower(custom))))

		var bestName string
		switch {
		case custom != "" && !(customLooksVendor && dhcpName != ""):
			bestName = custom
		case staticNames[mac] != "":
			bestName = staticNames[mac]
		case dhcpName != "":
			bestName = dhcpName
		case nmpName != "" && !isGenericVendorPlaceholder(nmpName):
			bestName = nmpName
		case nmpVendor != "" && !isGenericVendorPlaceholder(nmpVendor):
			bestName = nmpVendor
		}

		ip := dhcpIPs[mac]
		if ip == "" {
			ip = staticIPs[mac]
		}
		if ip == "" {
			ip = clIPs[mac]
		}
		modelHint := asusDeviceTypeModel(typeIDs[mac])
		if modelHint == "" && nmpVendor != "" && !isGenericVendorPlaceholder(nmpVendor) {
			modelHint = nmpVendor
		}
		hints[mac] = RouterClientHint{
			MAC:          mac,
			IP:           ip,
			Hostname:     bestName,
			Model:        modelHint,
			FixedIP:      fixedMACs[mac],
			DeviceTypeID: typeIDs[mac],
		}
	}
	return hints, clRSSIs
}
