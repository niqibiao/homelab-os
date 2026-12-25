package gateway

import (
	"context"
	"net/netip"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ExposureEntry struct {
	Kind         string `json:"kind"`
	Protocol     string `json:"protocol"`
	ExternalPort string `json:"externalPort,omitempty"`
	Target       string `json:"target,omitempty"`
	InternalPort string `json:"internalPort,omitempty"`
	Family       string `json:"family"`
	Name         string `json:"name,omitempty"`
	Source       string `json:"source"`
	Consistency  string `json:"consistency"`
	restricted   bool
}

type ExposureView struct {
	Sources map[string]bool `json:"sources"`
	Entries []ExposureEntry `json:"entries"`
}

// ExposureDeps supplies runtime readers from the host agent for CollectExposure.
type ExposureDeps struct {
	ReadUCI  func(ctx context.Context, pkg string) ([]InventorySection, error)
	ReadUPnP func(ctx context.Context) UPnPStatus
	ReadWAN  func(ctx context.Context) WANStatus
	RunCmd   func(ctx context.Context, name string, args ...string) ([]byte, error)
	Clients  ClientMaps
}

func exposureProto(p string) string {
	switch strings.ToLower(p) {
	case "all", "any", "0":
		return "any"
	case "6":
		return "tcp"
	case "17":
		return "udp"
	case "icmpv6", "58":
		return "ipv6-icmp"
	case "1":
		return "icmp"
	}
	return strings.ToLower(p)
}

func StaticExposure(secs []InventorySection) []ExposureEntry {
	return StaticExposureForZones(secs, false)
}

// StaticExposureForZones extracts configured firewall entries. When includeLANDNAT
// is true (single-arm side-router mode), DNAT redirects with src="lan" are included.
func StaticExposureForZones(secs []InventorySection, includeLANDNAT bool) []ExposureEntry {
	var rows []ExposureEntry
	for _, s := range secs {
		o := s.Options
		if o["enabled"] == "0" {
			continue
		}
		src := o["src"]
		isLANDNAT := includeLANDNAT && s.Kind == "redirect" && (o["target"] == "" || strings.EqualFold(o["target"], "DNAT")) && src == "lan"
		if src != "wan" && src != "*" && !isLANDNAT {
			continue
		}
		r := ExposureEntry{Source: "static", Family: o["family"], Target: o["dest_ip"], InternalPort: o["dest_port"]}
		switch {
		case s.Kind == "redirect" && (o["target"] == "" || strings.EqualFold(o["target"], "DNAT")):
			r.Kind, r.ExternalPort = "dnat", o["src_dport"]
			if r.InternalPort == "" {
				r.InternalPort = r.ExternalPort
			}
		case s.Kind == "rule" && strings.EqualFold(o["target"], "ACCEPT"):
			r.Kind, r.ExternalPort = "input", o["dest_port"]
			if o["dest"] != "" {
				r.Kind = "forward"
			}
		default:
			continue
		}
		if r.Family == "" || r.Family == "any" {
			switch {
			case strings.Contains(r.Target, ":"):
				r.Family = "ipv6"
			case strings.Contains(r.Target, ".") || r.Kind == "dnat":
				r.Family = "ipv4"
			default:
				r.Family = "any"
			}
		}
		// Keep restricted entries visible without claiming that their scope is identical.
		for k := range o {
			switch k {
			case "name", "enabled", "family", "src", "dest", "proto", "target", "dest_ip", "dest_port", "src_dport", "reflection", "reflection_src", "reflection_zone":
			default:
				r.restricted = true
			}
		}
		if r.Kind == "forward" && o["dest"] != "*" {
			r.restricted = true
		}
		proto := strings.Fields(o["proto"])
		if len(proto) == 0 || len(proto) == 1 && proto[0] == "tcpudp" {
			proto = []string{"tcp", "udp"}
		}
		for _, p := range proto {
			r.Protocol = exposureProto(p)
			if r.Protocol == "ipv6-icmp" {
				r.Family = "ipv6"
			}
			if r.Protocol == "icmp" {
				r.Family = "ipv4"
			}
			rows = append(rows, r)
		}
	}
	return rows
}

type nftChain struct {
	family, table, name, hook string
	lines                     []string
}

var (
	nftTableLine  = regexp.MustCompile(`^table (ip|ip6|inet|bridge|netdev|arp) (\S+) \{$`)
	nftChainLine  = regexp.MustCompile(`^chain (\S+) \{$`)
	nftHook       = regexp.MustCompile(`\bhook (prerouting|input|forward)\b`)
	nftIIF        = regexp.MustCompile(`\biifname\s+("[^"]+"|\{[^}]+\})`)
	nftDPort      = regexp.MustCompile(`\b(tcp|udp|sctp|th) dport ([0-9]+(?:-[0-9]+)?|\{[0-9, \-]+\})(?:\s|$)`)
	nftProto      = regexp.MustCompile(`\b(?:meta l4proto|ip protocol|ip6 nexthdr) (\S+)`)
	nftDest       = regexp.MustCompile(`\b(ip6?) daddr ([a-fA-F0-9.:/]+)(?:\s|$)`)
	nftNat        = regexp.MustCompile(`\bdnat(?: (ip6?))? to (\S+)`)
	nftJump       = regexp.MustCompile(`\b(?:jump|goto) ([\w.-]+)`)
	nftCounter    = regexp.MustCompile(`\bcounter(?: packets \d+ bytes \d+)?`)
	nftNFProto    = regexp.MustCompile(`\bmeta nfproto (ipv4|ipv6)\b`)
	nftProtoSet   = regexp.MustCompile(`\b(meta l4proto|ip protocol|ip6 nexthdr) \{ ([a-z0-9, -]+) \}`)
	nftSetLine    = regexp.MustCompile(`^set (\S+) \{$`)
	nftIfElements = regexp.MustCompile(`^elements = \{ ((?:"[^"]+"(?:, )?)+) \}$`)
	nftIIFSet     = regexp.MustCompile(`\biifname @([\w.-]+)`)
	nftIIFNot     = regexp.MustCompile(`\biifname != "([^"]+)"`)
	nftVmap       = regexp.MustCompile(` vmap \{([^}]*)\}`)
)

// ExpandProtoSet splits an fw4 "tcp udp" protocol set rule into per-protocol lines
// so each member can pair with the per-protocol configured rows.
func ExpandProtoSet(line string) []string {
	m := nftProtoSet.FindStringSubmatch(line)
	if m == nil {
		return []string{line}
	}
	var out []string
	for _, p := range strings.Split(m[2], ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, strings.Replace(line, m[0], m[1]+" "+p, 1))
		}
	}
	return out
}

func KernelEntry(line, hook, family string) (r ExposureEntry, ok bool) {
	r = ExposureEntry{Protocol: "any", Family: map[string]string{"ip": "ipv4", "ip6": "ipv6", "inet": "any"}[family], Source: "kernel"}
	rest := line
	if m := nftNFProto.FindStringSubmatch(line); m != nil {
		r.Family = m[1]
		rest = strings.Replace(rest, m[0], "", 1)
	}
	if m := nftDPort.FindStringSubmatch(line); m != nil {
		r.Protocol, r.ExternalPort = m[1], strings.Join(strings.Fields(strings.NewReplacer("{", "", "}", "", ",", " ").Replace(m[2])), " ")
		rest = strings.Replace(rest, m[0], " ", 1)
	} else if strings.Contains(line, " dport ") {
		r.restricted = true
		r.ExternalPort = "unknown"
	}
	if m := nftProto.FindStringSubmatch(line); m != nil {
		r.Protocol = exposureProto(m[1])
		if strings.HasPrefix(m[0], "ip6 nexthdr") {
			r.Family = "ipv6"
		}
		if strings.HasPrefix(m[0], "ip protocol") {
			r.Family = "ipv4"
		}
		if r.Protocol == "ipv6-icmp" {
			r.Family = "ipv6"
		}
		if r.Protocol == "icmp" {
			r.Family = "ipv4"
		}
		rest = strings.Replace(rest, m[0], "", 1)
	}
	if m := nftDest.FindStringSubmatch(line); m != nil {
		r.Target = m[2]
		r.Family = map[string]string{"ip": "ipv4", "ip6": "ipv6"}[m[1]]
		rest = strings.Replace(rest, m[0], " ", 1)
	}
	if m := nftNat.FindStringSubmatch(line); m != nil && hook == "prerouting" {
		r.Kind = "dnat"
		// daddr before dnat constrains the public endpoint, not the translated address.
		if r.Target != "" {
			r.restricted = true
		}
		target := m[2]
		if ap, err := netip.ParseAddrPort(target); err == nil {
			r.Target, r.InternalPort = ap.Addr().String(), strconv.Itoa(int(ap.Port()))
		} else if ip, err := netip.ParseAddr(strings.Trim(target, "[]")); err == nil {
			r.Target, r.InternalPort = ip.String(), r.ExternalPort
		} else {
			r.Target = ""
			r.restricted = true
		}
		if ip, err := netip.ParseAddr(r.Target); err == nil {
			r.Family = "ipv4"
			if ip.Is6() {
				r.Family = "ipv6"
			}
		}
		rest = strings.Replace(rest, m[0], "", 1)
	} else if (hook == "input" || hook == "forward") && strings.HasSuffix(line, " accept") {
		r.Kind, r.InternalPort = hook, r.ExternalPort
		rest = strings.TrimSuffix(rest, "accept")
	} else {
		return r, false
	}
	rest = nftCounter.ReplaceAllString(rest, "")
	rest = nftIIF.ReplaceAllString(rest, "")
	r.restricted = r.restricted || strings.TrimSpace(rest) != ""
	return r, true
}

func parseNftRuleset(data []byte) (map[string]*nftChain, []*nftChain, map[string][]string, bool) {
	chains := map[string]*nftChain{}
	var roots []*nftChain
	var cur *nftChain
	table, family := "", ""
	curSet := ""
	ifSets := map[string][]string{}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if m := nftTableLine.FindStringSubmatch(line); m != nil {
			family, table = m[1], m[2]
			cur = nil
			continue
		}
		if m := nftChainLine.FindStringSubmatch(line); m != nil {
			cur = &nftChain{family: family, table: table, name: m[1]}
			chains[family+"/"+table+"/"+cur.name] = cur
			continue
		}
		if m := nftSetLine.FindStringSubmatch(line); m != nil {
			cur, curSet = nil, family+"/"+table+"/"+m[1]
			continue
		}
		if line == "}" {
			cur, curSet = nil, ""
			continue
		}
		if curSet != "" {
			// Only a one-line interface list is resolved; anything else stays unknown.
			if m := nftIfElements.FindStringSubmatch(line); m != nil {
				ifSets[curSet] = strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == ' ' || r == '"' })
			}
			continue
		}
		if cur == nil || line == "" {
			continue
		}
		if m := nftHook.FindStringSubmatch(line); strings.HasPrefix(line, "type ") && m != nil {
			if family == "inet" || family == "ip" || family == "ip6" {
				cur.hook = m[1]
				roots = append(roots, cur)
			}
			continue
		}
		line, _, _ = strings.Cut(line, " comment \"")
		cur.lines = append(cur.lines, strings.TrimSpace(line))
	}
	known := !(len(strings.TrimSpace(string(data))) > 0 && len(chains) == 0 && table == "")
	return chains, roots, ifSets, known
}

func matchWANInterface(line, wanDevice string, c *nftChain, ifSets map[string][]string) (skip, unknown bool) {
	if m := nftIIF.FindStringSubmatch(line); m != nil {
		for _, pattern := range strings.FieldsFunc(m[1], func(r rune) bool { return r == ',' || r == '{' || r == '}' || r == ' ' || r == '"' }) {
			if ok, _ := path.Match(pattern, wanDevice); ok {
				return false, false
			}
		}
		return true, false
	}
	if m := nftIIFSet.FindStringSubmatch(line); m != nil {
		members, ok := ifSets[c.family+"/"+c.table+"/"+m[1]]
		if !ok {
			return true, true
		}
		for _, pattern := range members {
			if hit, _ := path.Match(pattern, wanDevice); hit {
				return false, false
			}
		}
		return true, false
	}
	if m := nftIIFNot.FindStringSubmatch(line); m != nil {
		// A negated single interface applies to WAN unless it names WAN.
		if hit, _ := path.Match(m[1], wanDevice); hit {
			return true, false
		}
		return false, false
	}
	if strings.Contains(line, "iifname ") {
		// An unresolved interface set/negation cannot establish WAN reachability.
		return true, true
	}
	return false, false
}

// KernelExposure traverses from an actual base hook. LAN reflection, output NAT
// and unreferenced chains do not establish a WAN entry. A qualified jump cannot
// prove an exact match.
func KernelExposure(data []byte, wanDevice string) ([]ExposureEntry, bool) {
	if wanDevice == "" {
		return nil, false
	}
	chains, roots, ifSets, known := parseNftRuleset(data)
	type visit struct {
		c          *nftChain
		hook       string
		restricted bool
	}
	var queue []visit
	for _, c := range roots {
		queue = append(queue, visit{c, c.hook, false})
	}
	seen := map[visit]bool{}
	var rows []ExposureEntry
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		if seen[v] {
			continue
		}
		seen[v] = true
		for _, line := range v.c.lines {
			skip, unk := matchWANInterface(line, wanDevice, v.c, ifSets)
			if unk {
				known = false
			}
			if skip {
				continue
			}
			if m := nftJump.FindStringSubmatch(line); m != nil {
				if next := chains[v.c.family+"/"+v.c.table+"/"+m[1]]; next != nil {
					guard := strings.TrimSpace(nftCounter.ReplaceAllString(nftIIF.ReplaceAllString(line[:strings.Index(line, m[0])], ""), ""))
					queue = append(queue, visit{next, v.hook, v.restricted || guard != ""})
				}
			}
			matched := false
			for _, one := range ExpandProtoSet(line) {
				r, ok := KernelEntry(one, v.hook, v.c.family)
				if !ok {
					continue
				}
				matched = true
				r.restricted = r.restricted || v.restricted
				rows = append(rows, r)
				if r.Kind == "dnat" && (r.Target == "" || r.ExternalPort == "unknown" || strings.ContainsAny(r.Protocol, "{@")) {
					known = false
				}
			}
			if !matched && strings.Contains(line, "dnat") && !nftJump.MatchString(line) && v.hook == "prerouting" {
				known = false
			}
			if m := nftVmap.FindStringSubmatch(line); m != nil {
				// A verdict map that only continues, returns, drops or jumps is followed
				// chain by chain. One that accepts or translates by key is not parsed.
				if strings.Contains(m[1], "accept") && !strings.HasPrefix(line, "ct state vmap") || strings.Contains(m[1], "dnat") {
					known = false
				}
				for _, j := range nftJump.FindAllStringSubmatch(m[1], -1) {
					if next := chains[v.c.family+"/"+v.c.table+"/"+j[1]]; next != nil {
						queue = append(queue, visit{next, v.hook, true})
					}
				}
			} else if strings.Contains(line, " vmap ") {
				known = false
			}
		}
	}
	return rows, known
}

type exposureKey struct{ kind, proto, port, target, internal string }

func (r ExposureEntry) key() exposureKey {
	return exposureKey{r.Kind, r.Protocol, r.ExternalPort, r.Target, r.InternalPort}
}

func MergeExposure(config, kernel []ExposureEntry, sources map[string]bool) ExposureView {
	out := ExposureView{Sources: sources, Entries: []ExposureEntry{}}
	byKey := map[exposureKey][]int{}
	for i, r := range kernel {
		byKey[r.key()] = append(byKey[r.key()], i)
	}
	claimed := map[int]bool{}
	for _, r := range config {
		r.Consistency = "unknown"
		if sources["kernel"] && !r.restricted {
			r.Consistency = "mismatch"
		}
		for _, i := range byKey[r.key()] {
			k := kernel[i]
			if r.Family != k.Family && r.Family != "any" && k.Family != "any" {
				continue
			}
			claimed[i] = true
			if !r.restricted && !k.restricted && (r.Family == k.Family || k.Family == "any") {
				r.Consistency = "match"
				continue
			}
			if r.Consistency != "match" {
				r.Consistency = "unknown"
			}
		}
		out.Entries = append(out.Entries, r)
	}
	for i, r := range kernel {
		// An open port on the gateway itself that no firewall section declares
		// (a VPN daemon adding its own rule) is still an entry from outside.
		openPort := r.Kind == "input" && r.ExternalPort != "" && r.ExternalPort != "unknown" && !r.restricted
		if claimed[i] || r.Kind != "dnat" && !openPort {
			continue
		}
		r.Consistency = "unknown"
		if r.Kind == "dnat" && sources["static"] && sources["upnp"] && !r.restricted {
			r.Consistency = "mismatch"
		}
		out.Entries = append(out.Entries, r)
	}
	sort.SliceStable(out.Entries, func(i, j int) bool { return out.Entries[i].ExternalPort < out.Entries[j].ExternalPort })
	return out
}

func CollectExposure(ctx context.Context, deps ExposureDeps) ExposureView {
	var wan WANStatus
	if deps.ReadWAN != nil {
		wan = deps.ReadWAN(ctx)
	}
	if wan.L3Device == "" {
		if deps.RunCmd != nil {
			wan = readWANStatusWith(ctx, deps.RunCmd)
		} else {
			wan = ReadWANStatus(ctx)
		}
	}
	secs, err := deps.ReadUCI(ctx, "firewall")
	rules := StaticExposureForZones(secs, wan.FallbackLAN)
	leases := deps.ReadUPnP(ctx)
	now := time.Now().Unix()
	for _, l := range leases.Leases {
		if l.Expires > 0 && l.Expires <= now {
			continue
		}
		rules = append(rules, ExposureEntry{Kind: "dnat", Source: "upnp", Family: "ipv4", Protocol: strings.ToLower(l.Proto), ExternalPort: strconv.Itoa(l.ExtPort), Target: l.IntAddr, InternalPort: strconv.Itoa(l.IntPort)})
	}
	data, nerr := deps.RunCmd(ctx, "nft", "-n", "list", "ruleset")
	var kernel []ExposureEntry
	var complete bool
	if nerr == nil && wan.L3Device != "" {
		kernel, complete = KernelExposure(data, wan.L3Device)
	}
	out := MergeExposure(rules, kernel, map[string]bool{"static": err == nil, "upnp": leases.Known, "kernel": complete})
	if deps.Clients.Mu != nil && deps.Clients.IPToName != nil {
		deps.Clients.Mu.Lock()
		for i := range out.Entries {
			out.Entries[i].Name = (*deps.Clients.IPToName)[out.Entries[i].Target]
		}
		deps.Clients.Mu.Unlock()
	}
	return out
}
