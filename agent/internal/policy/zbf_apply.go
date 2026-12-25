package policy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const (
	ZBFTableName   = "homelab_zbf"
	ZBFBridgeTable = "homelab_zbf_l2"
)

// ZoneFirewallRule describes one Zone-Based Firewall policy entry.
type ZoneFirewallRule struct {
	ID             string `json:"id"`
	SrcZone        string `json:"srcZone"`
	DstZone        string `json:"dstZone"`
	Name           string `json:"name"`
	Action         string `json:"action"` // "allow" | "limit" | "block"
	ProtoPort      string `json:"protoPort"`
	Enabled        bool   `json:"enabled"`
	Builtin        bool   `json:"builtin,omitempty"`
	KernelEnforced bool   `json:"kernelEnforced"`
	Hits           int64  `json:"hits,omitempty"`
}

// ZoneFirewallStore persists zone firewall rules.
type ZoneFirewallStore struct {
	Rules []ZoneFirewallRule `json:"rules"`
}

// CollectIoTMACsFrom extracts IoT MACs directly from ctl if present.
func CollectIoTMACsFrom(ctl *ControlPlane) []string {
	if ctl == nil || ctl.Devices == nil {
		return nil
	}
	return CollectIoTMACs(ctl.Devices.RoleMap(), ctl.Topology())
}

// CollectIoTMACs returns sorted normalized non-immune MACs labeled with role "iot".
func CollectIoTMACs(roles map[string]string, topo Topology) []string {
	var out []string
	for mac, role := range roles {
		if role == "iot" && !topo.IsImmune(mac) {
			if norm := NormalizeMAC(mac); norm != "" {
				out = append(out, norm)
			}
		}
	}
	sort.Strings(out)
	return out
}

// ReconcileZBF serializes a ZBF apply under applyMu, updates each rule's
// KernelEnforced flag and lastKey under mu, and returns the updated rules.
func ReconcileZBF[R any](
	ctx context.Context,
	applyMu, mu *sync.Mutex,
	rules *[]R,
	lastKey *string,
	collectIoT func() []string,
	applyFn func(context.Context, []R, []string) (bool, string, map[string]bool),
	setEnforced func(*R, map[string]bool),
) (bool, string, []R) {
	applyMu.Lock()
	defer applyMu.Unlock()
	mu.Lock()
	rulesCopy := append([]R{}, (*rules)...)
	mu.Unlock()
	iotMACs := collectIoT()
	applied, msg, enforcedMap := applyFn(ctx, rulesCopy, iotMACs)
	mu.Lock()
	for i := range *rules {
		setEnforced(&(*rules)[i], enforcedMap)
	}
	out := append([]R{}, (*rules)...)
	*lastKey = strings.Join(iotMACs, ",")
	mu.Unlock()
	return applied, msg, out
}

// ConvertMap converts a map's values using conv.
func ConvertMap[K comparable, A, B any](m map[K]A, conv func(A) B) map[K]B {
	out := make(map[K]B, len(m))
	for k, v := range m {
		out[k] = conv(v)
	}
	return out
}

// ConvertSlice converts a slice's elements using conv.
func ConvertSlice[A, B any](s []A, conv func(A) B) []B {
	out := make([]B, len(s))
	for i, v := range s {
		out[i] = conv(v)
	}
	return out
}

// RunReconciler periodically refreshes device policies and reconciles ZBF tables
// whenever the IoT MAC membership changes.
func RunReconciler(
	ctx context.Context,
	mu *sync.Mutex,
	lastKey *string,
	refreshDevices func(context.Context),
	collectIoTMACs func() []string,
	reconcileZBF func(context.Context),
) {
	defer sysx.RecoverTask("policy6-reconciler")
	refreshDevices(ctx)
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	reconcileZBF(initCtx)
	cancel()
	for {
		// Wake on a wall-clock boundary even when the service started mid-minute.
		timer := time.NewTimer(time.Until(time.Now().Truncate(30 * time.Second).Add(30 * time.Second)))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			refreshDevices(ctx)
			mu.Lock()
			lk := *lastKey
			mu.Unlock()
			if strings.Join(collectIoTMACs(), ",") != lk {
				c, cancel := context.WithTimeout(ctx, 8*time.Second)
				reconcileZBF(c)
				cancel()
			}
		}
	}
}

// BuildMagicPacket builds the standard 102-byte Wake-on-LAN magic packet.
func BuildMagicPacket(mac net.HardwareAddr) []byte {
	pkt := make([]byte, 102)
	for i := 0; i < 6; i++ {
		pkt[i] = 0xff
	}
	for i := 0; i < 16; i++ {
		copy(pkt[6+i*6:], mac)
	}
	return pkt
}

// LANBroadcastAddrs derives subnet directed broadcast addresses from br-lan (or
// configured site LAN subnet) so WOL packets stay on the local LAN instead of
// leaking onto WAN/TUN via 255.255.255.255.
func LANBroadcastAddrs(site *config.SiteConfig) []string {
	var addrs []string
	seen := map[string]bool{}
	add := func(ip net.IP) {
		s := ip.String() + ":9"
		if !seen[s] {
			seen[s] = true
			addrs = append(addrs, s)
		}
	}
	if iface, err := net.InterfaceByName("br-lan"); err == nil {
		if ifAddrs, err := iface.Addrs(); err == nil {
			for _, a := range ifAddrs {
				if ipNet, ok := a.(*net.IPNet); ok {
					if v4 := ipNet.IP.To4(); v4 != nil && len(ipNet.Mask) == 4 {
						bcast := make(net.IP, 4)
						for i := 0; i < 4; i++ {
							bcast[i] = v4[i] | ^ipNet.Mask[i]
						}
						add(bcast)
					}
				}
			}
		}
	}
	if len(addrs) == 0 && site != nil {
		if bcast := site.LANBroadcastIPv4(); bcast != "" {
			addrs = append(addrs, bcast+":9")
		}
	}
	return addrs
}

// SendWOL transmits a Wake-on-LAN magic packet using siteFn.
func SendWOL(siteFn func() *config.SiteConfig, mac net.HardwareAddr) error {
	var site *config.SiteConfig
	if siteFn != nil {
		site = siteFn()
	}
	return SendMagicPacketUDP(site, mac)
}

// SendMagicPacketUDP transmits a Wake-on-LAN magic packet to br-lan directed broadcast.
func SendMagicPacketUDP(site *config.SiteConfig, mac net.HardwareAddr) error {
	pkt := BuildMagicPacket(mac)
	targets := LANBroadcastAddrs(site)
	var lastErr error
	sent := 0
	for _, addr := range targets {
		c, err := net.DialTimeout("udp4", addr, 1500*time.Millisecond)
		if err != nil {
			lastErr = err
			continue
		}
		_ = c.SetWriteDeadline(time.Now().Add(1500 * time.Millisecond))
		_, werr := c.Write(pkt)
		_ = c.Close()
		if werr != nil {
			lastErr = werr
			continue
		}
		sent++
	}
	if sent == 0 {
		if lastErr != nil {
			return lastErr
		}
		return errors.New("无法发送广播魔术包")
	}
	return nil
}

// ZBFRuleFlags summarizes which kernel rules must be compiled for IoT zones.
type ZBFRuleFlags struct {
	BlockIoTInternal bool
	AllowIoTHA       bool
	BlockIoTVPN      bool
	BlockIoTExternal bool
	LimitIoTExternal bool
	LimitIoTGateway  bool
}

// SummarizeZoneFlags extracts active IoT zone flags from rules.
func SummarizeZoneFlags(rules []ZoneFirewallRule) ZBFRuleFlags {
	var f ZBFRuleFlags
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.SrcZone == "iot" && r.DstZone == "internal" && r.Action == "allow" && strings.Contains(r.ProtoPort, "8123") {
			f.AllowIoTHA = true
		}
		if r.SrcZone == "iot" && r.DstZone == "internal" && r.Action == "block" {
			f.BlockIoTInternal = true
		}
		if r.SrcZone == "iot" && r.DstZone == "vpn" && r.Action == "block" {
			f.BlockIoTVPN = true
		}
		if r.SrcZone == "iot" && r.DstZone == "external" && r.Action == "block" {
			f.BlockIoTExternal = true
		}
		if r.SrcZone == "iot" && r.DstZone == "external" && r.Action == "limit" {
			f.LimitIoTExternal = true
		}
		if r.SrcZone == "iot" && r.DstZone == "gateway" && r.Action == "limit" {
			f.LimitIoTGateway = true
		}
	}
	return f
}

// BuildZBFInetNFT renders the L3 inet nftables table for IoT zone enforcement.
func BuildZBFInetNFT(site *config.SiteConfig, f ZBFRuleFlags, iotMACs []string) string {
	var b strings.Builder
	b.WriteString("table inet " + ZBFTableName + "\n")
	b.WriteString("delete table inet " + ZBFTableName + "\n")
	b.WriteString("table inet " + ZBFTableName + " {\n")
	b.WriteString("\tset iot_macs {\n\t\ttype ether_addr\n\t\telements = { " + strings.Join(iotMACs, ", ") + " }\n\t}\n")
	if f.BlockIoTVPN || f.BlockIoTExternal || f.LimitIoTExternal {
		b.WriteString("\tchain forward {\n")
		b.WriteString("\t\ttype filter hook forward priority -5; policy accept;\n")
		b.WriteString("\t\tct state established,related accept\n")
		if f.BlockIoTVPN {
			b.WriteString("\t\tether saddr @iot_macs ip daddr 100.64.0.0/10 counter drop\n")
		}
		if f.BlockIoTExternal {
			b.WriteString("\t\tether saddr @iot_macs oifname != \"br-lan\" ip daddr != 100.64.0.0/10 counter drop\n")
		} else if f.LimitIoTExternal {
			b.WriteString("\t\tether saddr @iot_macs oifname != \"br-lan\" ip daddr != 100.64.0.0/10 tcp dport { 443, 8883 } accept\n")
			b.WriteString("\t\tether saddr @iot_macs oifname != \"br-lan\" ip daddr != 100.64.0.0/10 udp dport { 53, 123, 443 } accept\n")
			b.WriteString("\t\tether saddr @iot_macs oifname != \"br-lan\" ip daddr != 100.64.0.0/10 counter drop\n")
		}
		b.WriteString("\t}\n")
	}
	if f.LimitIoTGateway {
		// Protect ONLY router management ports; always exempt established, ICMPv6,
		// and Nikki/Mihomo Redirect/TProxy traffic (ct status dnat / meta mark != 0).
		b.WriteString("\tchain input {\n")
		b.WriteString("\t\ttype filter hook input priority -5; policy accept;\n")
		b.WriteString("\t\tct state established,related accept\n")
		b.WriteString("\t\tct status dnat accept\n")
		b.WriteString("\t\tmeta mark != 0 accept\n")
		b.WriteString("\t\tmeta l4proto icmpv6 accept\n")
		b.WriteString("\t\tether saddr @iot_macs fib daddr type local meta l4proto { tcp, udp } th dport { " + formatIntList(defaultMgmtPorts(site)) + " } counter drop\n")
		b.WriteString("\t}\n")
	}
	b.WriteString("}\n")
	return b.String()
}

// BuildZBFBridgeNFT renders the L2 bridge nftables table for br-lan IoT isolation.
func BuildZBFBridgeNFT(site *config.SiteConfig, allowIoTHA bool, iotMACs []string) string {
	var b strings.Builder
	b.WriteString("table bridge " + ZBFBridgeTable + "\n")
	b.WriteString("delete table bridge " + ZBFBridgeTable + "\n")
	b.WriteString("table bridge " + ZBFBridgeTable + " {\n")
	b.WriteString("\tset iot_macs {\n\t\ttype ether_addr\n\t\telements = { " + strings.Join(iotMACs, ", ") + " }\n\t}\n")
	b.WriteString("\tchain forward {\n")
	b.WriteString("\t\ttype filter hook forward priority -5; policy accept;\n")
	b.WriteString("\t\tether type arp accept\n")
	if allowIoTHA {
		b.WriteString("\t\tether saddr @iot_macs tcp dport 8123 accept\n")
		b.WriteString("\t\tether saddr @iot_macs udp dport 5353 accept\n")
	}
	// Allow established replies back from IoT devices (non-SYN TCP) while blocking unsolicited IoT->LAN scans.
	lanDst := "{ " + rfc1918CIDRs + " }"
	if site != nil && site.LANSubnet != "" {
		lanDst = site.LANSubnet
	}
	b.WriteString("\t\tether saddr @iot_macs tcp flags & (syn|ack) == syn ip daddr " + lanDst + " counter drop\n")
	b.WriteString("\t}\n}\n")
	return b.String()
}

// MarkEnforcedZoneRules populates enforced[rule.ID] for each enabled rule whose table succeeded.
func MarkEnforcedZoneRules(rules []ZoneFirewallRule, inetOK, bridgeOK bool, enforced map[string]bool) {
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		if r.SrcZone == "iot" && r.DstZone == "internal" && (r.Action == "block" || (r.Action == "allow" && strings.Contains(r.ProtoPort, "8123"))) && bridgeOK {
			enforced[r.ID] = true
		}
		if r.SrcZone == "iot" && r.DstZone == "vpn" && r.Action == "block" && inetOK {
			enforced[r.ID] = true
		}
		if r.SrcZone == "iot" && r.DstZone == "external" && (r.Action == "block" || r.Action == "limit") && inetOK {
			enforced[r.ID] = true
		}
		if r.SrcZone == "iot" && r.DstZone == "gateway" && r.Action == "limit" && inetOK {
			enforced[r.ID] = true
		}
	}
}

// ApplyZoneFirewallNFT compiles enabled Zone-Based Firewall rules into isolated
// nftables tables (`inet homelab_zbf` for L3 forwarding + `bridge homelab_zbf_l2`
// for flat br-lan L2 IoT->Internal isolation) without touching fw4 or homelab_ctl.
// Returns honest per-rule enforcement status so the UI never over-claims.
func ApplyZoneFirewallNFT(ctx context.Context, site *config.SiteConfig, installedRouter bool, rules []ZoneFirewallRule, iotMACs []string) (bool, string, map[string]bool) {
	enforced := make(map[string]bool, len(rules))
	if !installedRouter {
		return false, "非实机网关环境，安全域配置已保存（未下发内核）", enforced
	}
	flags := SummarizeZoneFlags(rules)
	c, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	// Built-in baseline fw4 rules (WAN inbound drop, Tailscale subnet forward) are always handled by fw4.
	for _, r := range rules {
		if r.Enabled && (r.ID == "zbf-ext-gw-drop" || r.ID == "zbf-vpn-int-ok" || r.ID == "zbf-iot-int-est") {
			enforced[r.ID] = true
		}
	}

	needInet := len(iotMACs) > 0 && (flags.BlockIoTVPN || flags.BlockIoTExternal || flags.LimitIoTExternal || flags.LimitIoTGateway)
	needBridge := len(iotMACs) > 0 && flags.BlockIoTInternal
	if !needInet {
		_ = sysx.Command(c, "nft", "delete", "table", "inet", ZBFTableName).Run()
	}
	if !needBridge {
		_ = sysx.Command(c, "nft", "delete", "table", "bridge", ZBFBridgeTable).Run()
	}
	if len(iotMACs) == 0 {
		return false, "规则已保存（当前尚未标记 IoT 角色设备，IoT 隔离规则暂未下发内核）", enforced
	}
	if !needInet && !needBridge {
		return true, "已清空自定义安全域拦截规则", enforced
	}

	var inetOK, bridgeOK bool
	var errs []string
	if needInet {
		cmd := sysx.Command(c, "nft", "-f", "-")
		cmd.Stdin = strings.NewReader(BuildZBFInetNFT(site, flags, iotMACs))
		if out, err := cmd.CombinedOutput(); err != nil {
			errs = append(errs, "inet: "+strings.TrimSpace(string(out)))
		} else {
			inetOK = true
		}
	}
	if needBridge {
		cmd := sysx.Command(c, "nft", "-f", "-")
		cmd.Stdin = strings.NewReader(BuildZBFBridgeNFT(site, flags.AllowIoTHA, iotMACs))
		if out, err := cmd.CombinedOutput(); err != nil {
			errs = append(errs, "bridge: "+strings.TrimSpace(string(out)))
		} else {
			bridgeOK = true
		}
	}
	MarkEnforcedZoneRules(rules, inetOK, bridgeOK, enforced)
	if len(errs) > 0 {
		return false, "nftables 部分下发失败: " + strings.Join(errs, "; "), enforced
	}
	return true, fmt.Sprintf("已对 %d 台 IoT 设备生效 L2/L3 安全域 nftables 隔离", len(iotMACs)), enforced
}
