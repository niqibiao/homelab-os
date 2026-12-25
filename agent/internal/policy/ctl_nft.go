// Package policy implements device control plane, nftables/tc policy enforcement,
// rescue listener, Wake-on-LAN, and Zone-Based Firewall compilation.
package policy

import (
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strings"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

// The control table is independent of fw4 and of the proxy tables. It is
// replaced in one nft transaction and removed entirely when nothing is
// restricted, so an idle gateway carries no extra rules in the forward path.
const (
	CtlTable        = "homelab_ctl"
	ModePause       = "pause"
	ModeLAN         = "lan"
	MaxEntries      = 64
	EmergencyTTLSec = 3600
)

var (
	rfc1918CIDRs = strings.Join([]string{
		netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 0, 0, 0}), 8).String(),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{172, 16, 0, 0}), 12).String(),
		netip.PrefixFrom(netip.AddrFrom4([4]byte{192, 168, 0, 0}), 16).String(),
	}, ", ")
	localIPv4CIDRs = rfc1918CIDRs + ", " + netip.PrefixFrom(netip.AddrFrom4([4]byte{169, 254, 0, 0}), 16).String()
)

// Topology describes the LAN bridge, escape interface, management ports, and
// hardware addresses that must never be restricted.
type Topology struct {
	LAN       string
	Escape    string
	MgmtPorts []int
	// Gateway and access point hardware addresses. Never restricted.
	Immune []string
	// mask/value pairs for the access points' derived radio and backhaul addresses.
	ImmuneMasks [][2]string
}

// Elem represents a set member that is permanent, timed, or expired. Permanent
// comes only from a record without a deadline; a timed member whose time is up
// is left out and never rendered without a timeout.
type Elem struct {
	MAC       string
	Timeout   int64 // seconds left, used only when Permanent is false
	Permanent bool
}

// Ruleset holds the resolved nftables set members for one control snapshot.
type Ruleset struct {
	Paused, LANOnly, Emergency, Guard []Elem
	OperatorMAC, OperatorIP           string
}

// Optional package overrides; deployment-specific AP/infrastructure MACs and
// masks are loaded dynamically from SiteConfig (site.json).
var (
	AccessPoints     []string
	AccessPointMasks [][2]string
)

func defaultMgmtPorts(site *config.SiteConfig) []int {
	rescue := config.DefaultRescuePort
	if site != nil {
		rescue = site.RescuePortNumber()
	}
	raw := []int{22, 80, 443, 1080, 4180, rescue, 7890, 7891, 7892, 8080, 8443, 8444, 9090}
	sort.Ints(raw)
	out := raw[:0]
	for _, p := range raw {
		if len(out) == 0 || out[len(out)-1] != p {
			out = append(out, p)
		}
	}
	return out
}

func formatIntList(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprint(n)
	}
	return strings.Join(parts, ", ")
}

// DefaultTopology builds the default LAN topology from siteFn (or config.Default).
func DefaultTopology(siteFn func() *config.SiteConfig) Topology {
	var site *config.SiteConfig
	if siteFn != nil {
		site = siteFn()
	}
	if site == nil {
		site = config.Default()
	}
	immune := append([]string{}, AccessPoints...)
	immune = append(immune, site.AllInfraMACs()...)
	masks := append([][2]string{}, AccessPointMasks...)
	masks = append(masks, site.InfraMACMasks...)
	t := Topology{
		LAN:         "br-lan",
		Escape:      strings.TrimSpace(site.EscapeInterface),
		MgmtPorts:   defaultMgmtPorts(site),
		Immune:      immune,
		ImmuneMasks: masks,
	}
	if ifaces, err := net.Interfaces(); err == nil {
		for _, it := range ifaces {
			if len(it.HardwareAddr) == 6 {
				t.Immune = append(t.Immune, it.HardwareAddr.String())
			}
		}
	}
	return t
}

// NormalizeMAC returns the canonical lowercase MAC address or "".
func NormalizeMAC(s string) string {
	return sysx.NormalizeMAC(s)
}

// UpperMAC returns the canonical uppercase MAC address or "".
func UpperMAC(s string) string {
	return strings.ToUpper(sysx.NormalizeMAC(s))
}

// IsRandomMAC reports whether s is a locally administered unicast MAC address.
func IsRandomMAC(s string) bool {
	mac, err := net.ParseMAC(s)
	return err == nil && len(mac) == 6 && mac[0]&0x02 != 0 && mac[0]&0x01 == 0
}

// IsImmune reports whether mac is a gateway, AP, multicast/zero, or invalid MAC.
func (t Topology) IsImmune(mac string) bool {
	hw, err := net.ParseMAC(mac)
	if err != nil || len(hw) != 6 || hw[0]&0x01 != 0 || hw.String() == "00:00:00:00:00:00" {
		return true // not a restrictable unicast station
	}
	for _, m := range t.Immune {
		if NormalizeMAC(m) == strings.ToLower(hw.String()) {
			return true
		}
	}
	for _, pair := range t.ImmuneMasks {
		mask, _ := net.ParseMAC(pair[0])
		want, _ := net.ParseMAC(pair[1])
		if len(mask) != 6 || len(want) != 6 {
			continue
		}
		match := true
		for i := range hw {
			if hw[i]&mask[i] != want[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func renderSet(name string, timeout bool, elems []string) string {
	var b strings.Builder
	b.WriteString("\tset " + name + " {\n\t\ttype ether_addr\n")
	if timeout {
		b.WriteString("\t\tflags timeout\n")
	}
	if len(elems) > 0 {
		b.WriteString("\t\telements = { " + strings.Join(elems, ", ") + " }\n")
	}
	b.WriteString("\t}\n")
	return b.String()
}

// Elems formats valid, non-immune, non-expired set members for nftables.
func (t Topology) Elems(list []Elem, skip string) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range list {
		mac := NormalizeMAC(e.MAC)
		if mac == "" || seen[mac] || mac == skip || t.IsImmune(mac) || len(out) >= MaxEntries {
			continue
		}
		switch {
		case e.Permanent:
			out = append(out, mac)
		case e.Timeout > 0:
			out = append(out, fmt.Sprintf("%s timeout %ds", mac, e.Timeout))
		default:
			continue // expired
		}
		seen[mac] = true
	}
	sort.Strings(out)
	return out
}

// BuildCtlScript renders the whole table for `nft -f -`. The first two lines
// make the replacement atomic whether or not the table already exists.
func BuildCtlScript(t Topology, r Ruleset) string {
	head := "table inet " + CtlTable + "\ndelete table inet " + CtlTable + "\n"
	op := NormalizeMAC(r.OperatorMAC)
	paused, lan := t.Elems(r.Paused, op), t.Elems(r.LANOnly, op)
	guard := t.Elems(append(append(append([]Elem{}, r.Guard...), r.Paused...), r.LANOnly...), op)
	if len(guard) == 0 {
		return head
	}
	business := len(paused)+len(lan) > 0

	var immune []string
	seen := map[string]bool{}
	for _, m := range append(append([]string{}, t.Immune...), op) {
		if mac := NormalizeMAC(m); mac != "" && !seen[mac] {
			seen[mac] = true
			immune = append(immune, mac)
		}
	}
	sort.Strings(immune)
	exempt := "\t\tether saddr @immune return\n"
	for _, pair := range t.ImmuneMasks {
		exempt += fmt.Sprintf("\t\tether saddr & %s == %s return\n", pair[0], pair[1])
	}
	// Exemptions are by hardware address only. A source IP on the LAN can be
	// taken over by a restricted device; Tailscale never enters through the LAN bridge.
	ports := make([]string, len(t.MgmtPorts))
	for i, p := range t.MgmtPorts {
		ports[i] = fmt.Sprint(p)
	}
	entry := fmt.Sprintf("\t\tiifname != %q return\n", t.LAN)
	if t.Escape != "" {
		entry = fmt.Sprintf("\t\tiifname %q return\n", t.Escape) + entry
	}

	var b strings.Builder
	b.WriteString(head + "table inet " + CtlTable + " {\n")
	b.WriteString(renderSet("immune", false, immune))
	b.WriteString(renderSet("guard", true, guard))
	if business {
		b.WriteString(renderSet("paused", true, paused))
		b.WriteString(renderSet("lanonly", true, lan))
		b.WriteString(renderSet("emergency", true, t.Elems(r.Emergency, op)))
	}
	// Management entry protection. It stays when business limits are cleared.
	b.WriteString("\tchain input {\n\t\ttype filter hook input priority filter - 10; policy accept;\n" + entry)
	b.WriteString("\t\tmeta l4proto { tcp, udp } th dport { " + strings.Join(ports, ", ") + " } jump mgmt\n\t}\n")
	b.WriteString("\tchain mgmt {\n" + exempt + "\t\tether saddr @guard counter reject\n\t}\n")
	if business {
		match := entry + "\t\tether saddr @paused jump restricted\n\t\tether saddr @lanonly jump restricted\n\t}\n"
		// Ahead of the proxy's mangle - 1 and dstnat + 1 hooks, so redirect, tun and direct paths are all covered.
		b.WriteString("\tchain prerouting {\n\t\ttype filter hook prerouting priority mangle - 10; policy accept;\n" + match)
		b.WriteString("\tchain forward {\n\t\ttype filter hook forward priority filter - 10; policy accept;\n" + match)
		b.WriteString("\tchain restricted {\n" + exempt + "\t\tether saddr @emergency return\n" +
			"\t\tmeta l4proto { tcp, udp } th dport 53 return\n" +
			"\t\tudp dport { 67, 68, 546, 547 } return\n" +
			"\t\ticmpv6 type { nd-router-solicit, nd-router-advert, nd-neighbor-solicit, nd-neighbor-advert, nd-redirect } return\n" +
			"\t\tfib daddr type { local, broadcast, anycast, multicast } return\n" +
			"\t\tip daddr { " + localIPv4CIDRs + " } return\n" +
			"\t\tip6 daddr { fc00::/7, fe80::/10 } return\n" +
			"\t\tcounter drop\n\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}
