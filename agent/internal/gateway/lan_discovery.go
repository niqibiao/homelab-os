package gateway

import (
	"context"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const (
	ptrHitTTL      = 10 * time.Minute
	ptrMissTTL     = 5 * time.Minute
	ptrMaxEntries  = 512
	ptrTimeout     = 300 * time.Millisecond
	ptrWorkers     = 4
	sweepTimeout   = 15 * time.Second
	sweepWorkers   = 16
	sweepSettle    = 5500 * time.Millisecond
	maxSubnetHosts = 254
)

// HostnameInput collects multi-source hostname hints in priority order.
// Device alias from the panel database (ClientTelemetry.Alias) always outranks Hostname.
type HostnameInput struct {
	IP               string
	KnownHostName    string
	RouterClientName string
	EthersName       string
	HostsName        string
	DHCPName         string
	ReverseDNSName   string
}

// CleanHostname strips control runes and rejects empty, wildcard, localhost, and bare-IP strings.
func CleanHostname(raw string) string {
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if s == "" || s == "*" || s == "-" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.TrimSpace(b.String())
	if clean == "" || strings.EqualFold(clean, "localhost") {
		return ""
	}
	if _, err := netip.ParseAddr(clean); err == nil {
		return ""
	}
	runes := []rune(clean)
	if len(runes) > 63 {
		return string(runes[:63])
	}
	return clean
}

// ResolveHostname selects the highest-priority valid hostname or falls back to the IP.
// Order: knownHosts > router client table > /etc/ethers > /etc/hosts > dhcp.leases/static/AP > reverse DNS > IP.
func ResolveHostname(in HostnameInput) string {
	for _, cand := range []string{in.KnownHostName, in.RouterClientName, in.EthersName, in.HostsName, in.DHCPName, in.ReverseDNSName} {
		if clean := CleanHostname(cand); clean != "" {
			return clean
		}
	}
	return strings.TrimSpace(in.IP)
}

// ReadHostsFile parses /etc/hosts into IP -> first non-loopback hostname.
func ReadHostsFile(path string) map[string]string {
	out := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if addr.IsLoopback() || addr.IsMulticast() || addr.IsUnspecified() {
			continue
		}
		ipStr := addr.String()
		if _, exists := out[ipStr]; exists {
			continue
		}
		for _, host := range fields[1:] {
			if clean := CleanHostname(host); clean != "" {
				out[ipStr] = clean
				break
			}
		}
	}
	return out
}

// ReadEthersFile parses /etc/ethers into uppercase MAC -> hostname (ignoring IP targets).
func ReadEthersFile(path string) map[string]string {
	out := make(map[string]string)
	data, err := os.ReadFile(path)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(data), "\n") {
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hw, err := net.ParseMAC(strings.ReplaceAll(fields[0], "-", ":"))
		if err != nil || len(hw) != 6 {
			continue
		}
		clean := CleanHostname(fields[1])
		if clean == "" {
			continue
		}
		mac := strings.ToUpper(hw.String())
		if _, exists := out[mac]; !exists {
			out[mac] = clean
		}
	}
	return out
}

// IsUsableClientMAC reports whether raw is a valid 6-byte non-zero, non-broadcast MAC.
func IsUsableClientMAC(raw string) bool {
	s := strings.ToUpper(strings.TrimSpace(strings.ReplaceAll(raw, "-", ":")))
	hw, err := net.ParseMAC(s)
	if err != nil || len(hw) != 6 {
		return false
	}
	allZero := true
	allFF := true
	for _, b := range hw {
		if b != 0x00 {
			allZero = false
		}
		if b != 0xff {
			allFF = false
		}
	}
	return !allZero && !allFF && (hw[0]&0x01) == 0
}

// EnumerateSubnetHosts returns usable IPv4 host addresses in subnet (capped at 254), excluding skipIPs.
func EnumerateSubnetHosts(subnet *net.IPNet, skipIPs map[string]bool) []string {
	if subnet == nil {
		return nil
	}
	netIP := subnet.IP.To4()
	if netIP == nil || len(subnet.Mask) != 4 {
		return nil
	}
	ones, bits := subnet.Mask.Size()
	if bits != 32 || ones < 24 || ones >= 31 {
		// Keep sweep strictly bounded to /24 or smaller LAN segments.
		return nil
	}
	var netVal uint32
	var maskVal uint32
	for i := 0; i < 4; i++ {
		netVal = (netVal << 8) | uint32(netIP[i])
		maskVal = (maskVal << 8) | uint32(subnet.Mask[i])
	}
	start := netVal & maskVal
	bcast := start | (^maskVal)
	hosts := make([]string, 0, min(int(bcast-start-1), maxSubnetHosts))
	for cur := start + 1; cur < bcast && len(hosts) < maxSubnetHosts; cur++ {
		ip := net.IPv4(byte(cur>>24), byte(cur>>16), byte(cur>>8), byte(cur)).String()
		if skipIPs[ip] {
			continue
		}
		hosts = append(hosts, ip)
	}
	return hosts
}

type ptrEntry struct {
	name      string
	expiresAt time.Time
}

// ReverseDNSCache caches async short-timeout PTR lookups without blocking client reads.
type ReverseDNSCache struct {
	mu      sync.Mutex
	entries map[string]ptrEntry
	pending map[string]bool
	queue   chan string
	lookup  func(ctx context.Context, ip string) ([]string, error)
	once    sync.Once
}

// NewReverseDNSCache constructs a non-blocking reverse DNS cache.
func NewReverseDNSCache(lookup func(ctx context.Context, ip string) ([]string, error)) *ReverseDNSCache {
	if lookup == nil {
		resolver := &net.Resolver{}
		lookup = resolver.LookupAddr
	}
	return &ReverseDNSCache{
		entries: make(map[string]ptrEntry, 64),
		pending: make(map[string]bool, 32),
		queue:   make(chan string, 128),
		lookup:  lookup,
	}
}

func (c *ReverseDNSCache) startWorkers(ctx context.Context) {
	if c == nil {
		return
	}
	c.once.Do(func() {
		for i := 0; i < ptrWorkers; i++ {
			go func() {
				defer sysx.RecoverTask("lan-ptr-worker")
				for {
					select {
					case <-ctx.Done():
						return
					case ip := <-c.queue:
						c.resolveOne(ctx, ip)
					}
				}
			}()
		}
	})
}

func (c *ReverseDNSCache) resolveOne(parent context.Context, ip string) {
	ctx, cancel := context.WithTimeout(parent, ptrTimeout)
	names, err := c.lookup(ctx, ip)
	cancel()
	var resolved string
	if err == nil {
		for _, n := range names {
			if clean := CleanHostname(n); clean != "" {
				resolved = clean
				break
			}
		}
	}
	ttl := ptrMissTTL
	if resolved != "" {
		ttl = ptrHitTTL
	}
	now := time.Now()
	c.mu.Lock()
	delete(c.pending, ip)
	if len(c.entries) >= ptrMaxEntries {
		for k, e := range c.entries {
			if now.After(e.expiresAt) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= ptrMaxEntries {
			for k := range c.entries {
				delete(c.entries, k)
				if len(c.entries) < ptrMaxEntries/2 {
					break
				}
			}
		}
	}
	c.entries[ip] = ptrEntry{name: resolved, expiresAt: now.Add(ttl)}
	c.mu.Unlock()
}

// LookupCached returns a cached PTR hostname immediately or enqueues a background lookup.
func (c *ReverseDNSCache) LookupCached(ctx context.Context, ip string) string {
	if c == nil {
		return ""
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	c.startWorkers(ctx)
	now := time.Now()
	c.mu.Lock()
	if ent, ok := c.entries[ip]; ok && now.Before(ent.expiresAt) {
		c.mu.Unlock()
		return ent.name
	}
	if c.pending[ip] {
		c.mu.Unlock()
		return ""
	}
	c.pending[ip] = true
	c.mu.Unlock()

	select {
	case c.queue <- ip:
	default:
		c.mu.Lock()
		delete(c.pending, ip)
		c.mu.Unlock()
	}
	return ""
}

// LANDiscoverer warms the Linux neighbor table on non-DHCP single-arm side-routers
// and records only hosts verified alive with a real non-zero MAC in the kernel table.
type LANDiscoverer struct {
	mu            sync.Mutex
	verifiedAlive map[string]time.Time
	ptr           *ReverseDNSCache
	proto         *ProtoDiscoveryCache
	probeFunc     func(ctx context.Context, ip string) bool
	readNeighFunc func(ctx context.Context) (string, error)
	settleDelay   time.Duration
}

// NewLANDiscoverer constructs a LANDiscoverer with default kernel neighbor probing.
func NewLANDiscoverer() *LANDiscoverer {
	return &LANDiscoverer{
		verifiedAlive: make(map[string]time.Time, 64),
		ptr:           NewReverseDNSCache(nil),
		proto:         NewProtoDiscoveryCache(),
		probeFunc:     defaultProbeLANHost,
		readNeighFunc: defaultReadBrLANNeigh,
		settleDelay:   sweepSettle,
	}
}

func defaultProbeLANHost(ctx context.Context, ip string) bool {
	// A zero-cost UDP send to discard port triggers ARP resolution without opening a connection.
	d := net.Dialer{Timeout: 120 * time.Millisecond}
	if conn, err := d.DialContext(ctx, "udp4", net.JoinHostPort(ip, "9")); err == nil {
		_ = conn.SetWriteDeadline(time.Now().Add(80 * time.Millisecond))
		_, _ = conn.Write([]byte{0})
		_ = conn.Close()
	}
	_, state := ICMPPing(ctx, ip)
	return state == PingOK
}

func defaultReadBrLANNeigh(ctx context.Context) (string, error) {
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := sysx.Command(c, "ip", "-4", "neigh", "show", "dev", "br-lan").Output()
	return string(out), err
}

// LookupPTRCached returns a non-blocking cached reverse DNS hostname for ip.
func (d *LANDiscoverer) LookupPTRCached(ctx context.Context, ip string) string {
	if d == nil {
		return ""
	}
	return d.ptr.LookupCached(ctx, ip)
}

// LookupProtoHint returns a fresh cached mDNS/SSDP/NetBIOS discovery hint for ip without blocking.
func (d *LANDiscoverer) LookupProtoHint(ip string, now time.Time) (ProtoDiscoveryHint, bool) {
	if d == nil || d.proto == nil {
		return ProtoDiscoveryHint{}, false
	}
	return d.proto.Lookup(ip, now)
}

// IsRecentlyVerified reports whether ip was verified alive within the last sweep window.
func (d *LANDiscoverer) IsRecentlyVerified(ip string, now time.Time) bool {
	if d == nil {
		return false
	}
	d.mu.Lock()
	exp, ok := d.verifiedAlive[strings.TrimSpace(ip)]
	d.mu.Unlock()
	return ok && now.Before(exp)
}

// SweepOnce probes subnet hosts with bounded concurrency and records only kernel-verified live entries.
func (d *LANDiscoverer) SweepOnce(parent context.Context, site *config.SiteConfig) {
	if d == nil || site == nil || !site.LANDiscovery.Enabled {
		return
	}
	skip := map[string]bool{}
	if gw := strings.TrimSpace(site.GatewayIP); gw != "" {
		skip[gw] = true
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP != nil {
				if v4 := ipnet.IP.To4(); v4 != nil {
					skip[v4.String()] = true
				}
			}
		}
	}
	hosts := EnumerateSubnetHosts(site.LANNet(), skip)
	if len(hosts) == 0 {
		return
	}
	ctx, cancel := context.WithTimeout(parent, sweepTimeout)
	defer cancel()

	jobs := make(chan string, len(hosts))
	for _, h := range hosts {
		jobs <- h
	}
	close(jobs)

	responded := make(map[string]bool, 32)
	var respMu sync.Mutex
	var wg sync.WaitGroup
	workers := min(sweepWorkers, len(hosts))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer sysx.RecoverTask("lan-discovery-probe")
			defer wg.Done()
			for ip := range jobs {
				if ctx.Err() != nil {
					return
				}
				if d.probeFunc(ctx, ip) {
					respMu.Lock()
					responded[ip] = true
					respMu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if parent.Err() != nil {
		return
	}
	if d.settleDelay > 0 {
		timer := time.NewTimer(d.settleDelay)
		select {
		case <-parent.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
	neighOut, err := d.readNeighFunc(parent)
	if err != nil {
		return
	}
	now := time.Now()
	expires := now.Add(site.LANDiscoveryInterval() + 45*time.Second)
	d.applyNeighSweepResult(neighOut, responded, now, expires)
	if d.proto != nil && parent.Err() == nil {
		d.mu.Lock()
		aliveIPs := make([]string, 0, len(d.verifiedAlive))
		for ip, exp := range d.verifiedAlive {
			if now.Before(exp) {
				aliveIPs = append(aliveIPs, ip)
			}
		}
		d.mu.Unlock()
		d.proto.DiscoverOnce(parent, site, aliveIPs)
	}
}

func (d *LANDiscoverer) applyNeighSweepResult(neighOut string, responded map[string]bool, now, expires time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for ip, exp := range d.verifiedAlive {
		if !now.Before(exp) {
			delete(d.verifiedAlive, ip)
		}
	}
	for _, line := range strings.Split(neighOut, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		ip := f[0]
		state := f[len(f)-1]
		if state == "FAILED" || state == "INCOMPLETE" {
			delete(d.verifiedAlive, ip)
			continue
		}
		var mac string
		for i := 1; i+1 < len(f); i++ {
			if f[i] == "lladdr" {
				mac = f[i+1]
				break
			}
		}
		if !IsUsableClientMAC(mac) {
			delete(d.verifiedAlive, ip)
			continue
		}
		active := state == "REACHABLE" || state == "DELAY" || state == "PROBE"
		if active || responded[ip] {
			d.verifiedAlive[ip] = expires
		}
	}
}

// Run performs an initial sweep shortly after startup and repeats at the configured interval.
func (d *LANDiscoverer) Run(ctx context.Context, siteFn func() *config.SiteConfig, onSweep func()) {
	if d == nil || siteFn == nil {
		return
	}
	site := siteFn()
	if site == nil || !site.LANDiscovery.Enabled {
		return
	}
	delay := time.NewTimer(2 * time.Second)
	select {
	case <-ctx.Done():
		delay.Stop()
		return
	case <-delay.C:
	}
	d.SweepOnce(ctx, site)
	if onSweep != nil && ctx.Err() == nil {
		onSweep()
	}
	ticker := time.NewTicker(site.LANDiscoveryInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cur := siteFn()
			if cur == nil || !cur.LANDiscovery.Enabled {
				continue
			}
			d.SweepOnce(ctx, cur)
			if onSweep != nil && ctx.Err() == nil {
				onSweep()
			}
		}
	}
}
