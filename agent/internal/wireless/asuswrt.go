// Package wireless parses read-only radio and station telemetry from supported AP firmwares.
package wireless

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"homelab-agent/internal/config"
	"homelab-agent/internal/model"
)

// StationInfo holds live telemetry for one associated wireless station.
type StationInfo struct {
	MAC           string
	IP            string
	Ifname        string
	UplinkNode    string
	Band          string
	SSID          string
	Hostname      string
	Model         string
	FixedIP       bool
	Online        bool
	UptimeSec     int64
	SignalDbm     int
	SNR           int
	LinkSpeedMbps int
	TotalRxGB     float64
	TotalTxGB     float64
}

// RouterClientHint holds identity hints harvested from router DHCP leases, static lists, and client tables.
// It never implies online state for wired clients.
type RouterClientHint struct {
	MAC          string
	IP           string
	Hostname     string
	Model        string
	FixedIP      bool
	DeviceTypeID int
}

// AsuswrtSnapshot bundles parsed wireless stations, router client hints, and radio summaries.
type AsuswrtSnapshot struct {
	Stations map[string]StationInfo
	Hints    map[string]RouterClientHint
	Radios   []model.RadioTelemetry
}

const asuswrtIfMetaSnippet = `echo "===IFMETA==="
echo "WL_IFNAMES=$(nvram get wl_ifnames 2>/dev/null)"
echo "LAN_IFNAMES=$(nvram get lan_ifnames 2>/dev/null)"
for p in wl0 wl1 wl2 wl0.1 wl0.2 wl0.3 wl1.1 wl1.2 wl1.3 wl2.1 wl2.2 wl2.3; do
  ifn=$(nvram get "${p}_ifname" 2>/dev/null)
  bss=$(nvram get "${p}_bss_enabled" 2>/dev/null)
  nb=$(nvram get "${p}_nband" 2>/dev/null)
  ss=$(nvram get "${p}_ssid" 2>/dev/null)
  if [ -n "$ifn" ] || [ "$bss" = "1" ]; then
    printf '%s\t%s\t%s\t%s\t%s\n' "$p" "$ifn" "$bss" "$nb" "$ss"
  fi
done
IFLIST=""
add_if() {
  cand="$1"
  [ -n "$cand" ] || return
  case " $IFLIST " in *" $cand "*) return ;; esac
  case "$cand" in eth*|wl*)
    if wl -i "$cand" status >/dev/null 2>&1; then
      IFLIST="$IFLIST $cand"
    fi
    ;;
  esac
}
for x in $(nvram get wl_ifnames 2>/dev/null) $(nvram get lan_ifnames 2>/dev/null); do add_if "$x"; done
for p in wl0.1 wl0.2 wl0.3 wl1.1 wl1.2 wl1.3 wl2.1 wl2.2 wl2.3; do
  [ "$(nvram get "${p}_bss_enabled" 2>/dev/null)" = "1" ] && add_if "$(nvram get "${p}_ifname" 2>/dev/null)"
done`

// AsuswrtBatchScript collects read-only wireless radio state, associated stations, DHCP leases, and client hints in one SSH call.
const AsuswrtBatchScript = asuswrtIfMetaSnippet + `
for ifn in $IFLIST; do
  echo "===WL_IF:$ifn==="
  wl -i "$ifn" status 2>/dev/null
  echo "===WL_CHANSPEC:$ifn==="
  wl -i "$ifn" chanspec 2>/dev/null
  echo "===WL_TXPWR:$ifn==="
  wl -i "$ifn" txpwr_target_max 2>/dev/null || wl -i "$ifn" txpwr1 2>/dev/null
  echo "===WL_ASSOC:$ifn==="
  for m in $(wl -i "$ifn" assoclist 2>/dev/null | awk '{print $2}'); do
    echo "===STA:$m==="
    echo "RSSI=$(wl -i "$ifn" rssi "$m" 2>/dev/null)"
    wl -i "$ifn" sta_info "$m" 2>/dev/null | grep -E 'in network|idle|rate of last|tx ucast bytes|rx ucast bytes|per antenna|flags '
  done
done
echo "===DNSMASQ_LEASES==="
cat /var/lib/misc/dnsmasq.leases 2>/dev/null || true
echo "===DHCP_STATICLIST==="
nvram get dhcp_staticlist 2>/dev/null || true
echo ""
echo "===CUSTOM_CLIENTLIST==="
nvram get custom_clientlist 2>/dev/null || true
echo ""
echo "===CLIENTLIST_JSON==="
cat /tmp/clientlist.json 2>/dev/null || true
echo ""
echo "===NMP_CL_JSON==="
cat /jffs/nmp_cl_json.js 2>/dev/null || true
echo ""`

// AsuswrtRadiosScript collects read-only radio channel, noise floor, tx power, and client counts.
const AsuswrtRadiosScript = asuswrtIfMetaSnippet + `
for ifn in $IFLIST; do
  echo "===WL_IF:$ifn==="
  wl -i "$ifn" status 2>/dev/null
  echo "===WL_CHANSPEC:$ifn==="
  wl -i "$ifn" chanspec 2>/dev/null
  echo "===WL_TXPWR:$ifn==="
  wl -i "$ifn" txpwr_target_max 2>/dev/null || wl -i "$ifn" txpwr1 2>/dev/null
  echo "===WL_STACOUNT:$ifn==="
  wl -i "$ifn" assoclist 2>/dev/null | grep -c '^assoclist ' || true
done`

var (
	reWlSSID        = regexp.MustCompile(`(?m)^SSID:\s*"([^"]*)"`)
	reWlNoise       = regexp.MustCompile(`noise:\s*(-?\d+)\s*dBm`)
	reWlChannelLine = regexp.MustCompile(`Channel:\s*(\d+)(?:/(\d+))?`)
	reWlChanspec    = regexp.MustCompile(`Chanspec:\s*([0-9.]+GHz)\s+channel\s+(\d+)\s+(\d+)MHz`)
	reWlPrimaryChan = regexp.MustCompile(`Primary channel:\s*(\d+)`)
	reWlSpecWidth   = regexp.MustCompile(`^\s*(\d+)(?:/(\d+))?`)
	reWlTxTarget    = regexp.MustCompile(`:\s+([0-9]+(?:\.[0-9]+)?)`)
	reWlTxPower1    = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)\s*dbm`)
	reWlInNetwork   = regexp.MustCompile(`in network\s+(\d+)\s+seconds`)
	reWlLastTxRate  = regexp.MustCompile(`rate of last tx pkt:\s*(\d+)\s*kbps`)
	reWlLastRxRate  = regexp.MustCompile(`rate of last rx pkt:\s*(\d+)\s*kbps`)
	reWlTxUcast     = regexp.MustCompile(`tx ucast bytes:\s*(\d+)`)
	reWlRxUcast     = regexp.MustCompile(`rx ucast bytes:\s*(\d+)`)
	reWlPerAntAvg   = regexp.MustCompile(`per antenna average rssi of rx data frames:\s*(.+)`)
	reWlPerAntLast  = regexp.MustCompile(`per antenna rssi of last rx data frame:\s*(.+)`)
	reSectionHeader = regexp.MustCompile(`^===([A-Z0-9_]+)(?::([^=]+))?===$`)
)

type ifMeta struct {
	prefix string
	ifname string
	bss    string
	nband  string
	ssid   string
}

type parsedIface struct {
	ifname     string
	statusText string
	chanspec   string
	txpwrText  string
	assocText  string
	staCount   int
	hasCount   bool
	radio      model.RadioTelemetry
	bandKey    string
	noiseDbm   int
}

type nmpEntry struct {
	Name        string `json:"name"`
	Vendor      string `json:"vendor"`
	VendorClass string `json:"vendorclass"`
	Type        int    `json:"type"`
	OSType      int    `json:"os_type"`
}

func normMAC(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(strings.ReplaceAll(raw, "-", ":")))
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) != 6 {
		return ""
	}
	return strings.ToUpper(hw.String())
}

func cleanClientText(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "*" || s == "-" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\u2028' || r == '\u2029' {
			continue
		}
		b.WriteRune(r)
	}
	s = strings.TrimSpace(b.String())
	if s == "" || strings.EqualFold(s, "unknown") {
		return ""
	}
	return s
}

func isGenericVendorPlaceholder(s string) bool {
	low := strings.ToLower(strings.TrimSpace(s))
	return low == "" ||
		low == "ieee registration authority" ||
		low == "unknown" ||
		strings.HasPrefix(low, "unknown ")
}

func parseAsuswrtSections(raw string) (map[string]string, map[string]*parsedIface, []string) {
	sections := make(map[string]string)
	ifaces := make(map[string]*parsedIface)
	var ifOrder []string
	ensureIf := func(ifn string) *parsedIface {
		if p, ok := ifaces[ifn]; ok {
			return p
		}
		p := &parsedIface{ifname: ifn}
		ifaces[ifn] = p
		ifOrder = append(ifOrder, ifn)
		return p
	}

	var curKind, curArg string
	var buf []string
	flush := func() {
		if curKind == "" {
			return
		}
		body := strings.Join(buf, "\n")
		buf = nil
		switch curKind {
		case "WL_IF":
			ensureIf(curArg).statusText = body
		case "WL_CHANSPEC":
			ensureIf(curArg).chanspec = body
		case "WL_TXPWR":
			ensureIf(curArg).txpwrText = body
		case "WL_ASSOC":
			ensureIf(curArg).assocText = body
		case "WL_STACOUNT":
			p := ensureIf(curArg)
			if n, err := strconv.Atoi(strings.TrimSpace(body)); err == nil {
				p.staCount = n
				p.hasCount = true
			}
		default:
			sections[curKind] = body
		}
	}

	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if m := reSectionHeader.FindStringSubmatch(trim); m != nil && m[1] != "STA" {
			flush()
			curKind = m[1]
			curArg = strings.TrimSpace(m[2])
			continue
		}
		if curKind != "" {
			buf = append(buf, line)
		}
	}
	flush()
	return sections, ifaces, ifOrder
}

func parseIfMeta(body string) map[string]ifMeta {
	byIf := make(map[string]ifMeta)
	for _, line := range strings.Split(body, "\n") {
		if line == "" || strings.HasPrefix(line, "WL_IFNAMES=") || strings.HasPrefix(line, "LAN_IFNAMES=") {
			continue
		}
		parts := strings.SplitN(line, "\t", 5)
		if len(parts) < 5 {
			continue
		}
		ifn := strings.TrimSpace(parts[1])
		if ifn == "" {
			continue
		}
		byIf[ifn] = ifMeta{
			prefix: strings.TrimSpace(parts[0]),
			ifname: ifn,
			bss:    strings.TrimSpace(parts[2]),
			nband:  strings.TrimSpace(parts[3]),
			ssid:   strings.TrimSpace(parts[4]),
		}
	}
	return byIf
}

func channelToFreqGHz(ch int) string {
	var mhz int
	switch {
	case ch == 14:
		mhz = 2484
	case ch >= 1 && ch <= 13:
		mhz = 2407 + ch*5
	case ch >= 36:
		mhz = 5000 + ch*5
	}
	if mhz == 0 {
		return ""
	}
	return fmt.Sprintf("%.3f GHz", float64(mhz)/1000.0)
}

func parseTxPowerDbm(raw string) int {
	for _, line := range strings.Split(raw, "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if m := reWlTxTarget.FindStringSubmatch(trim); len(m) == 2 {
			if f, err := strconv.ParseFloat(m[1], 64); err == nil && f > 0 && f < 45 {
				return int(math.Round(f))
			}
		}
		if m := reWlTxPower1.FindStringSubmatch(strings.ToLower(trim)); len(m) == 2 {
			if f, err := strconv.ParseFloat(m[1], 64); err == nil && f > 0 && f < 45 {
				return int(math.Round(f))
			}
		}
	}
	return 0
}

func populateIfaceRadio(site *config.SiteConfig, p *parsedIface, meta ifMeta) (uplink, bandKey, ssid string) {
	primaryID := "ap-main"
	if ap, ok := site.PrimaryAP(); ok && ap.ID != "" {
		primaryID = ap.ID
	}
	r := model.RadioTelemetry{Iface: p.ifname, SSID: meta.ssid}
	if m := reWlSSID.FindStringSubmatch(p.statusText); len(m) == 2 && m[1] != "" {
		r.SSID = m[1]
	}
	if m := reWlNoise.FindStringSubmatch(p.statusText); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n < 0 {
			r.NoiseFloorDbm = n
			p.noiseDbm = n
		}
	}
	is5FromSpec := false
	if m := reWlChanspec.FindStringSubmatch(p.statusText); len(m) == 4 {
		specBand := strings.ToLower(m[1])
		if strings.HasPrefix(specBand, "5") || strings.HasPrefix(specBand, "6") {
			is5FromSpec = true
		}
		if ch, err := strconv.Atoi(m[2]); err == nil {
			r.Channel = ch
		}
		if w, err := strconv.Atoi(m[3]); err == nil {
			r.WidthMHz = w
		}
	}
	if m := reWlPrimaryChan.FindStringSubmatch(p.statusText); len(m) == 2 {
		if ch, err := strconv.Atoi(m[1]); err == nil && ch > 0 {
			r.Channel = ch
		}
	}
	if r.Channel == 0 {
		if m := reWlChannelLine.FindStringSubmatch(p.statusText); len(m) >= 2 {
			r.Channel, _ = strconv.Atoi(m[1])
			if len(m) >= 3 && m[2] != "" {
				r.WidthMHz, _ = strconv.Atoi(m[2])
			}
		} else if m := reWlSpecWidth.FindStringSubmatch(strings.TrimSpace(p.chanspec)); len(m) >= 2 {
			r.Channel, _ = strconv.Atoi(m[1])
			if len(m) >= 3 && m[2] != "" {
				r.WidthMHz, _ = strconv.Atoi(m[2])
			}
		}
	}
	if r.WidthMHz == 0 && r.Channel > 0 {
		if r.Channel > 14 {
			r.WidthMHz = 80
		} else {
			r.WidthMHz = 20
		}
	}
	is5G := is5FromSpec || r.Channel > 14 || (r.Channel == 0 && meta.nband == "1")
	if is5G {
		r.Band = "5 GHz"
	} else if r.Channel > 0 || meta.nband == "2" {
		r.Band = "2.4 GHz"
	}
	r.FreqGHz = channelToFreqGHz(r.Channel)
	r.TxPowerDbm = parseTxPowerDbm(p.txpwrText)
	p.radio = r

	if u, b, s, matched := site.ClassifyRadioIface(p.ifname); matched {
		if u == "" {
			u = primaryID
		}
		if s == "" {
			s = r.SSID
		}
		p.bandKey = b
		return u, b, s
	}
	isGuestOrIoT := strings.Contains(meta.prefix, ".") || strings.Contains(p.ifname, ".") || strings.Contains(strings.ToLower(r.SSID), "iot")
	switch {
	case isGuestOrIoT:
		bandKey = "iot"
	case is5G:
		bandKey = "5g"
	default:
		bandKey = "2.4g"
	}
	p.bandKey = bandKey
	return primaryID, bandKey, r.SSID
}

func strongestAntennaRSSI(line string) int {
	best := 0
	for _, tok := range strings.Fields(line) {
		v, err := strconv.Atoi(tok)
		if err != nil || v >= 0 || v < -110 {
			continue
		}
		if best == 0 || v > best {
			best = v
		}
	}
	return best
}

func parseAssocStations(p *parsedIface, uplink, band, ssid string) []StationInfo {
	var stations []StationInfo
	var cur *StationInfo
	flush := func() {
		if cur == nil || cur.MAC == "" {
			cur = nil
			return
		}
		if cur.SignalDbm < 0 && p.noiseDbm < 0 {
			if snr := cur.SignalDbm - p.noiseDbm; snr > 0 {
				cur.SNR = snr
			}
		}
		stations = append(stations, *cur)
		cur = nil
	}
	for _, line := range strings.Split(p.assocText, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "===STA:") && strings.HasSuffix(trim, "===") {
			flush()
			mac := normMAC(strings.TrimSuffix(strings.TrimPrefix(trim, "===STA:"), "==="))
			if mac != "" {
				cur = &StationInfo{
					MAC:        mac,
					Ifname:     p.ifname,
					UplinkNode: uplink,
					Band:       band,
					SSID:       ssid,
					Online:     true,
				}
			}
			continue
		}
		if cur == nil {
			continue
		}
		if strings.HasPrefix(trim, "RSSI=") {
			if v, err := strconv.Atoi(strings.TrimSpace(strings.TrimPrefix(trim, "RSSI="))); err == nil && v < 0 && v >= -110 {
				cur.SignalDbm = v
			}
			continue
		}
		if m := reWlInNetwork.FindStringSubmatch(trim); len(m) == 2 {
			cur.UptimeSec, _ = strconv.ParseInt(m[1], 10, 64)
		} else if m := reWlLastTxRate.FindStringSubmatch(trim); len(m) == 2 {
			kbps, _ := strconv.Atoi(m[1])
			if mbps := (kbps + 500) / 1000; mbps > cur.LinkSpeedMbps {
				cur.LinkSpeedMbps = mbps
			}
		} else if m := reWlLastRxRate.FindStringSubmatch(trim); len(m) == 2 {
			kbps, _ := strconv.Atoi(m[1])
			if mbps := (kbps + 500) / 1000; mbps > cur.LinkSpeedMbps {
				cur.LinkSpeedMbps = mbps
			}
		} else if m := reWlTxUcast.FindStringSubmatch(trim); len(m) == 2 {
			b, _ := strconv.ParseFloat(m[1], 64)
			cur.TotalRxGB = math.Round(b/(1024*1024*1024)*100) / 100
		} else if m := reWlRxUcast.FindStringSubmatch(trim); len(m) == 2 {
			b, _ := strconv.ParseFloat(m[1], 64)
			cur.TotalTxGB = math.Round(b/(1024*1024*1024)*100) / 100
		} else if cur.SignalDbm == 0 {
			if m := reWlPerAntAvg.FindStringSubmatch(trim); len(m) == 2 {
				cur.SignalDbm = strongestAntennaRSSI(m[1])
			} else if m := reWlPerAntLast.FindStringSubmatch(trim); len(m) == 2 {
				cur.SignalDbm = strongestAntennaRSSI(m[1])
			}
		}
	}
	flush()
	return stations
}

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

func parseRouterHints(sections map[string]string) (map[string]RouterClientHint, map[string]int) {
	dhcpNames := make(map[string]string)
	dhcpIPs := make(map[string]string)
	staticNames := make(map[string]string)
	staticIPs := make(map[string]string)
	fixedMACs := make(map[string]bool)
	customNames := make(map[string]string)
	typeIDs := make(map[string]int)
	clIPs := make(map[string]string)
	clRSSIs := make(map[string]int)
	nmpByMAC := make(map[string]nmpEntry)
	macSet := make(map[string]bool)

	for _, line := range strings.Split(sections["DNSMASQ_LEASES"], "\n") {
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
			dhcpIPs[mac] = ip.To4().String()
		}
		if host := cleanClientText(f[3]); host != "" {
			dhcpNames[mac] = host
		}
	}

	for _, entry := range strings.Split(sections["DHCP_STATICLIST"], "<") {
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
			staticIPs[mac] = ip.To4().String()
		}
		if len(fields) >= 4 {
			if host := cleanClientText(fields[3]); host != "" {
				staticNames[mac] = host
			}
		}
	}

	for _, entry := range strings.Split(sections["CUSTOM_CLIENTLIST"], "<") {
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
			customNames[mac] = name
		}
		if len(fields) >= 4 {
			if tid, err := strconv.Atoi(strings.TrimSpace(fields[3])); err == nil && tid > 0 {
				typeIDs[mac] = tid
			}
		}
	}

	if raw := strings.TrimSpace(sections["CLIENTLIST_JSON"]); raw != "" {
		var tree map[string]map[string]map[string]struct {
			IP   string `json:"ip"`
			RSSI string `json:"rssi"`
		}
		if json.Unmarshal([]byte(raw), &tree) == nil {
			for _, groups := range tree {
				for _, devs := range groups {
					for rawMAC, d := range devs {
						mac := normMAC(rawMAC)
						if mac == "" {
							continue
						}
						macSet[mac] = true
						if ip := net.ParseIP(strings.TrimSpace(d.IP)); ip != nil && ip.To4() != nil {
							clIPs[mac] = ip.To4().String()
						}
						if r, err := strconv.Atoi(strings.TrimSpace(d.RSSI)); err == nil && r < 0 && r >= -110 {
							clRSSIs[mac] = r
						}
					}
				}
			}
		}
	}

	if raw := strings.TrimSpace(sections["NMP_CL_JSON"]); raw != "" {
		var entries map[string]nmpEntry
		if json.Unmarshal([]byte(raw), &entries) == nil {
			for rawMAC, e := range entries {
				mac := normMAC(rawMAC)
				if mac == "" {
					continue
				}
				macSet[mac] = true
				nmpByMAC[mac] = e
				if e.Type > 0 && typeIDs[mac] == 0 {
					typeIDs[mac] = e.Type
				}
			}
		}
	}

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

// ParseAsuswrtBatch parses the combined output of AsuswrtBatchScript into stations, client hints, and radios.
func ParseAsuswrtBatch(site *config.SiteConfig, raw string) (AsuswrtSnapshot, bool) {
	sections, ifaces, ifOrder := parseAsuswrtSections(raw)
	if len(ifaces) == 0 && sections["DNSMASQ_LEASES"] == "" && sections["CUSTOM_CLIENTLIST"] == "" {
		return AsuswrtSnapshot{}, false
	}
	ifMetaMap := parseIfMeta(sections["IFMETA"])
	hints, fallbackRSSIs := parseRouterHints(sections)
	stations := make(map[string]StationInfo)
	var radios []model.RadioTelemetry

	for _, ifn := range ifOrder {
		p := ifaces[ifn]
		if p.statusText == "" {
			continue
		}
		uplink, band, ssid := populateIfaceRadio(site, p, ifMetaMap[ifn])
		stList := parseAssocStations(p, uplink, band, ssid)
		for _, st := range stList {
			if st.SignalDbm == 0 {
				if r := fallbackRSSIs[st.MAC]; r < 0 {
					st.SignalDbm = r
					if p.noiseDbm < 0 && st.SignalDbm-p.noiseDbm > 0 {
						st.SNR = st.SignalDbm - p.noiseDbm
					}
				}
			}
			if h, ok := hints[st.MAC]; ok {
				st.IP = h.IP
				st.Hostname = h.Hostname
				st.Model = h.Model
				st.FixedIP = h.FixedIP
			}
			stations[st.MAC] = st
		}
		p.radio.ClientsCount = len(stList)
		if p.radio.Channel > 0 || p.radio.SSID != "" {
			radios = append(radios, p.radio)
		}
	}
	if len(radios) == 0 && len(stations) == 0 && len(hints) == 0 {
		return AsuswrtSnapshot{}, false
	}
	return AsuswrtSnapshot{Stations: stations, Hints: hints, Radios: radios}, true
}

// ParseAsuswrtRadios parses the output of AsuswrtRadiosScript into RadioTelemetry entries.
func ParseAsuswrtRadios(site *config.SiteConfig, raw string) ([]model.RadioTelemetry, bool) {
	sections, ifaces, ifOrder := parseAsuswrtSections(raw)
	if len(ifaces) == 0 {
		return nil, false
	}
	ifMetaMap := parseIfMeta(sections["IFMETA"])
	var radios []model.RadioTelemetry
	for _, ifn := range ifOrder {
		p := ifaces[ifn]
		if p.statusText == "" {
			continue
		}
		populateIfaceRadio(site, p, ifMetaMap[ifn])
		if p.hasCount {
			p.radio.ClientsCount = p.staCount
		}
		if p.radio.Channel > 0 || p.radio.SSID != "" {
			radios = append(radios, p.radio)
		}
	}
	if len(radios) == 0 {
		return nil, false
	}
	return radios, true
}
