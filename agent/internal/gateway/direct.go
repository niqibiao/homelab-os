package gateway

import (
	"bufio"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	DefaultNikkiConfigPath = "/etc/config/nikki"
	DefaultDnsmasqLogPath  = "/tmp/dnsmasq-queries.log"
	DefaultConntrackPath   = "/proc/net/nf_conntrack"
	// The agent is the only process allowed to empty the query log. Anything
	// else that shortens or replaces it is recorded as a gap.
	DefaultMaxDNSLogBytes = 2 * 1024 * 1024 // 2 MiB in-place truncate threshold (tmpfs-safe)
	dnsAnchorBytes        = 64
	maxRecentDNSQueries   = 2048
	maxPerMACDNSEntries   = 8192
	dnsQueryMatchWindow   = 30 * time.Second
	dnsCacheTTL           = 2 * time.Hour
	dnsStartupMaxAge      = 30 * time.Minute
	flowGraceTTL          = 20 * time.Second
	udpActiveWindow       = 30 * time.Second
	maxDNSLine            = 8192
)

type dnsQueryRef struct {
	domain string
	mac    string
	ts     time.Time
}

type macDNSKey struct {
	mac string
	ip  netip.Addr
}

type dnsCacheEntry struct {
	domain    string
	updatedAt time.Time
	expiresAt time.Time
	ambiguous bool
	seq       uint64
}

type DirectFlowKey struct {
	Proto uint8 // 6=tcp, 17=udp
	Zone  uint16
	Src   netip.Addr
	Sport uint16
	Dst   netip.Addr
	Dport uint16
}

type directFlowState struct {
	down           uint64
	up             uint64
	firstSeen      time.Time
	lastSeen       time.Time
	lastActive     time.Time
	mac            string
	host           string
	owned          bool
	keyStr, dstStr string
}

type DirectFlowEntry struct {
	Key             string
	ClientMAC       string
	SourceIP        string
	DestinationIP   string
	DestinationPort int
	Host            string
	Network         string // "TCP" or "UDP"
	FirstSeen       time.Time
	TotalDown       uint64
	TotalUp         uint64
	DeltaDown       uint64
	DeltaUp         uint64
	IsNew           bool
	IsActive        bool // true only for active TCP states or recently active UDP
}

type ConntrackSnapshot struct {
	SampledAt time.Time // zero until the first complete scan
	Total     int
	PerIP     map[string]int
}

type DirectGatewayHealth struct {
	BypassedMACCount int    `json:"bypassedMacCount"`
	DNSLogBytes      int64  `json:"dnsLogBytes"`
	TruncateCount    uint64 `json:"truncateCount"`
	DNSLogCapBytes   int64  `json:"dnsLogCapBytes"`
	ForeignTruncates uint64 `json:"foreignTruncates"`
	LastForeignAt    int64  `json:"lastForeignAt,omitempty"`
	DNSLogMissing    bool   `json:"dnsLogMissing,omitempty"`
	LastDNSErr       string `json:"lastDnsErr,omitempty"`
	LastConntrackErr string `json:"lastConntrackErr,omitempty"`
	ActiveFlows      int    `json:"activeFlows"`
}

type DirectGatewayTracker struct {
	mu              sync.Mutex
	NikkiConfigPath string
	DNSLogPath      string
	ConntrackPath   string
	MaxDNSLogBytes  int64

	BypassedMACs       map[string]struct{}
	nikkiConfigMissing bool
	nikkiMtime         time.Time
	LastNikkiCheck     time.Time
	mapped             map[netip.Addr]string
	candidates         []candidateFlow
	dnsReader          *bufio.Reader
	dnsDiscard         bool

	// ujail-safe DNS log tail state
	dnsOffset     int64
	dnsDev        uint64
	DNSIno        uint64
	dnsPartial    []byte
	dnsBootDone   bool
	TruncateCount uint64
	lastDNSErr    string
	dnsAnchor     []byte // tail of the bytes already consumed, to detect a rewritten file
	dnsLastRead   time.Time
	DNSMissing    bool
	foreignCount  uint64
	foreignAt     time.Time
	DNSObs        *DNSObserver

	// Hard-bounded DNS correlation caches (per-MAC only, zero cross-device contamination!)
	recentQueries    map[string]dnsQueryRef
	recentQueryOrder []string
	perMACDNS        map[macDNSKey]dnsCacheEntry
	perMACOrder      []macDNSKey
	dnsSeq           uint64

	// Conntrack state (reusable buffer + grace-period seen table)
	scanBuf          []byte
	seen             map[DirectFlowKey]*directFlowState
	initialized      bool
	lastConntrackErr string
	lastActiveCount  int

	// Cached router own addresses & LAN prefixes (refreshed every 30s)
	LastNetRefresh time.Time
	routerLANAddrs map[netip.Addr]struct{}
	selfAddrs      map[netip.Addr]struct{}
	lanPrefixes    []netip.Prefix

	// Lock-free published conntrack summary (eliminates duplicate readConntrackStats scan!)
	ConntrackSnap atomic.Pointer[ConntrackSnapshot]

	onPush func()
	onPull func()
}

func NewDirectGatewayTracker() *DirectGatewayTracker {
	t := &DirectGatewayTracker{
		NikkiConfigPath:  DefaultNikkiConfigPath,
		DNSLogPath:       DefaultDnsmasqLogPath,
		ConntrackPath:    DefaultConntrackPath,
		MaxDNSLogBytes:   DefaultMaxDNSLogBytes,
		BypassedMACs:     make(map[string]struct{}, 64),
		dnsReader:        bufio.NewReaderSize(nil, maxDNSLine),
		recentQueries:    make(map[string]dnsQueryRef, 256),
		recentQueryOrder: make([]string, 0, 256),
		perMACDNS:        make(map[macDNSKey]dnsCacheEntry, 512),
		perMACOrder:      make([]macDNSKey, 0, 512),
		scanBuf:          make([]byte, 0, 64*1024),
		seen:             make(map[DirectFlowKey]*directFlowState, 256),
		routerLANAddrs:   make(map[netip.Addr]struct{}, 8),
		selfAddrs:        make(map[netip.Addr]struct{}, 16),
		DNSObs:           NewDNSObserver(),
	}
	t.ConntrackSnap.Store(&ConntrackSnapshot{PerIP: map[string]int{}})
	return t
}

// Attach connects optional root bridge state synchronization callbacks invoked under t.mu.
func (t *DirectGatewayTracker) Attach(onPush, onPull func()) {
	t.mu.Lock()
	t.onPush = onPush
	t.onPull = onPull
	t.mu.Unlock()
}

func (t *DirectGatewayTracker) pullLocked() {
	if t.onPull != nil {
		t.onPull()
	}
}

func (t *DirectGatewayTracker) pushLocked() {
	if t.onPush != nil {
		t.onPush()
	}
}

func (t *DirectGatewayTracker) LatestConntrackSnapshot() *ConntrackSnapshot {
	if s := t.ConntrackSnap.Load(); s != nil {
		return s
	}
	return &ConntrackSnapshot{PerIP: map[string]int{}}
}

func (t *DirectGatewayTracker) Health() DirectGatewayHealth {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.pullLocked()
	return DirectGatewayHealth{
		BypassedMACCount: len(t.BypassedMACs),
		DNSLogBytes:      t.dnsOffset,
		TruncateCount:    t.TruncateCount,
		DNSLogCapBytes:   t.MaxDNSLogBytes,
		ForeignTruncates: t.foreignCount,
		LastForeignAt:    t.foreignAt.UnixMilli() * boolInt64(!t.foreignAt.IsZero()),
		DNSLogMissing:    t.DNSMissing,
		LastDNSErr:       t.lastDNSErr,
		LastConntrackErr: t.lastConntrackErr,
		ActiveFlows:      t.lastActiveCount,
	}
}

func (t *DirectGatewayTracker) refreshRouterNetLocked(now time.Time) {
	if !t.LastNetRefresh.IsZero() && now.Sub(t.LastNetRefresh) < 30*time.Second {
		return
	}
	t.LastNetRefresh = now
	ifaces, err := net.Interfaces()
	if err != nil {
		return
	}
	lanAddrs := make(map[netip.Addr]struct{}, 8)
	selfAddrs := make(map[netip.Addr]struct{}, 16)
	var lanPfxs []netip.Prefix

	for _, iface := range ifaces {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		isLAN := iface.Name == "br-lan"
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP == nil {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipnet.IP)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			selfAddrs[addr] = struct{}{}
			if isLAN {
				lanAddrs[addr] = struct{}{}
				ones, _ := ipnet.Mask.Size()
				if ones > 0 {
					pfx := netip.PrefixFrom(addr, ones).Masked()
					lanPfxs = append(lanPfxs, pfx)
				}
			}
		}
	}
	t.routerLANAddrs = lanAddrs
	t.selfAddrs = selfAddrs
	t.lanPrefixes = lanPfxs
}

func (t *DirectGatewayTracker) refreshBypassedMACsLocked(now time.Time) {
	if !t.LastNikkiCheck.IsZero() && now.Sub(t.LastNikkiCheck) < 10*time.Second {
		return
	}
	t.LastNikkiCheck = now
	fi, err := os.Stat(t.NikkiConfigPath)
	t.nikkiConfigMissing = os.IsNotExist(err)
	if t.nikkiConfigMissing {
		clear(t.BypassedMACs)
		t.nikkiMtime = time.Time{}
	}
	if err != nil {
		return
	}
	if !t.nikkiMtime.IsZero() && fi.ModTime().Equal(t.nikkiMtime) {
		return
	}
	raw, err := os.ReadFile(t.NikkiConfigPath)
	if err != nil {
		return
	}
	parsed := ParseNikkiBypassedMACs(string(raw))
	clear(t.BypassedMACs)
	for m := range parsed {
		t.BypassedMACs[m] = struct{}{}
	}
	t.nikkiMtime = fi.ModTime()
}

// ParseNikkiBypassedMACs parses OpenWrt /etc/config/nikki and returns all uppercase MACs
// configured in enabled `lan_access_control` sections with `option proxy '0'`.
func ParseNikkiBypassedMACs(content string) map[string]struct{} {
	out := make(map[string]struct{}, 48)
	var inLanAC bool
	var enabled bool
	var proxyDisabled bool
	var macs []string

	flush := func() {
		if inLanAC && enabled && proxyDisabled && len(macs) > 0 {
			for _, m := range macs {
				out[m] = struct{}{}
			}
		}
		inLanAC = false
		enabled = false
		proxyDisabled = false
		macs = macs[:0]
	}

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		switch fields[0] {
		case "config":
			flush()
			if fields[1] == "lan_access_control" {
				inLanAC = true
			}
		case "option", "list":
			if !inLanAC || len(fields) < 3 {
				continue
			}
			key := fields[1]
			val := trimUCIQuote(fields[2])
			switch key {
			case "enabled":
				enabled = (val == "1" || strings.EqualFold(val, "true"))
			case "proxy":
				proxyDisabled = (val == "0" || strings.EqualFold(val, "false"))
			case "mac":
				m := strings.ToUpper(strings.TrimSpace(val))
				if len(m) == 17 && strings.Count(m, ":") == 5 {
					macs = append(macs, m)
				}
			}
		}
	}
	flush()
	return out
}

func trimUCIQuote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && ((s[0] == '\'' && s[len(s)-1] == '\'') || (s[0] == '"' && s[len(s)-1] == '"')) {
		return s[1 : len(s)-1]
	}
	return s
}

func fileDevIno(fi os.FileInfo) (uint64, uint64, bool) {
	if fi == nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return uint64(st.Dev), uint64(st.Ino), true
}

func boolInt64(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func CanonicalIPString(s string) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return addr.Unmap().String()
}

func NormalizeDNSDomain(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.TrimSuffix(s, ".")
	if s == "" || strings.HasPrefix(s, "<") || strings.ContainsAny(s, " \t/") {
		return ""
	}
	return s
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

var (
	cgnatPrefix  = netip.MustParsePrefix("100.64.0.0/10")
	fakeIPPrefix = netip.MustParsePrefix("198.18.0.0/15")
)

func IsPrivateOrSpecialAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	if addr.Is4() {
		b := addr.As4()
		if b[0] >= 240 || b[0] == 0 {
			return true
		}
		if cgnatPrefix.Contains(addr) || fakeIPPrefix.Contains(addr) {
			return true
		}
	}
	return false
}
