package gateway

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const (
	protoHintTTL       = 10 * time.Minute
	protoHintMax       = 512
	protoTotalTimeout  = 4 * time.Second
	mdnsListenWindow   = 1500 * time.Millisecond
	ssdpListenWindow   = 1500 * time.Millisecond
	ssdpFetchTimeout   = 1 * time.Second
	ssdpMaxXMLBytes    = 64 << 10
	nbstatMaxHosts     = 32
	nbstatWorkers      = 8
	nbstatHostDeadline = 250 * time.Millisecond
	mdnsMulticastAddr  = "224.0.0.251:5353"
	ssdpMulticastAddr  = "239.255.255.250:1900"
)

var mdnsQueryServices = []string{
	"_airplay._tcp.local.",
	"_companion-link._tcp.local.",
	"_hap._tcp.local.",
	"_googlecast._tcp.local.",
	"_http._tcp.local.",
	"_workstation._tcp.local.",
}

// ProtoDiscoveryHint stores sanitized friendly identity hints learned from passive/lightweight LAN protocols.
type ProtoDiscoveryHint struct {
	Name      string
	Model     string
	Vendor    string
	Source    string
	ExpiresAt time.Time
}

// ProtoDiscoveryCache keeps bounded, expiring mDNS, SSDP, and NetBIOS hints per LAN IPv4 address.
type ProtoDiscoveryCache struct {
	mu         sync.Mutex
	byIP       map[string]ProtoDiscoveryHint
	httpClient *http.Client
}

// NewProtoDiscoveryCache constructs a ProtoDiscoveryCache with SSRF-safe HTTP settings for SSDP XML descriptions.
func NewProtoDiscoveryCache() *ProtoDiscoveryCache {
	return &ProtoDiscoveryCache{
		byIP: make(map[string]ProtoDiscoveryHint, 64),
		httpClient: &http.Client{
			Timeout: ssdpFetchTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// Lookup returns a fresh hint for ip when present.
func (c *ProtoDiscoveryCache) Lookup(ip string, now time.Time) (ProtoDiscoveryHint, bool) {
	if c == nil {
		return ProtoDiscoveryHint{}, false
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return ProtoDiscoveryHint{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.byIP[ip]
	if !ok || !now.Before(h.ExpiresAt) {
		return ProtoDiscoveryHint{}, false
	}
	return h, true
}

func (c *ProtoDiscoveryCache) mergeHint(ip string, h ProtoDiscoveryHint, now time.Time) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return
	}
	h.Name = cleanProtoText(h.Name)
	h.Model = cleanProtoText(h.Model)
	h.Vendor = cleanProtoText(h.Vendor)
	if h.Name == "" && h.Model == "" && h.Vendor == "" {
		return
	}
	h.ExpiresAt = now.Add(protoHintTTL)

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.byIP) >= protoHintMax {
		for k, v := range c.byIP {
			if !now.Before(v.ExpiresAt) {
				delete(c.byIP, k)
			}
		}
		if len(c.byIP) >= protoHintMax {
			for k := range c.byIP {
				delete(c.byIP, k)
				if len(c.byIP) < protoHintMax/2 {
					break
				}
			}
		}
	}
	prev, ok := c.byIP[ip]
	if ok && now.Before(prev.ExpiresAt) {
		if h.Name == "" || (prev.Name != "" && !IsRawOrGenericClientName(prev.Name) && IsRawOrGenericClientName(h.Name)) {
			h.Name = prev.Name
		}
		if h.Model == "" {
			h.Model = prev.Model
		}
		if h.Vendor == "" {
			h.Vendor = prev.Vendor
		}
	}
	c.byIP[ip] = h
}

func cleanProtoText(raw string) string {
	s := CleanHostname(raw)
	if s == "" {
		return ""
	}
	// Trim trailing .local suffixes commonly attached to Bonjour names.
	for _, suf := range []string{".local.", ".local"} {
		if strings.HasSuffix(strings.ToLower(s), suf) {
			s = strings.TrimSpace(s[:len(s)-len(suf)])
		}
	}
	return CleanHostname(s)
}

// DiscoverOnce runs bounded mDNS, SSDP, and NetBIOS NBSTAT probes in parallel.
// It must only be called from the background discovery worker, never on HTTP read paths.
func (c *ProtoDiscoveryCache) DiscoverOnce(parent context.Context, site *config.SiteConfig, targetIPs []string) {
	if c == nil || parent == nil || parent.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(parent, protoTotalTimeout)
	defer cancel()
	now := time.Now()
	var lanNet *net.IPNet
	if site != nil {
		lanNet = site.LANNet()
	}

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer sysx.RecoverTask("lan-mdns-discover")
		defer wg.Done()
		c.discoverMDNS(ctx, lanNet, now)
	}()
	go func() {
		defer sysx.RecoverTask("lan-ssdp-discover")
		defer wg.Done()
		c.discoverSSDP(ctx, lanNet, now)
	}()
	go func() {
		defer sysx.RecoverTask("lan-nbstat-discover")
		defer wg.Done()
		c.discoverNBSTAT(ctx, targetIPs, lanNet, now)
	}()
	wg.Wait()
}

func ipAllowedInLAN(ipStr string, lanNet *net.IPNet) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(ipStr))
	if err != nil {
		return false
	}
	addr = addr.Unmap()
	if !addr.Is4() || addr.IsLoopback() || addr.IsMulticast() || addr.IsUnspecified() {
		return false
	}
	if lanNet != nil {
		return lanNet.Contains(net.IP(addr.AsSlice()))
	}
	return addr.IsPrivate()
}

func buildMDNSQueryPacket(service string) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00})
	for _, label := range strings.Split(strings.TrimSuffix(service, "."), ".") {
		if label == "" || len(label) > 63 {
			continue
		}
		buf.WriteByte(byte(len(label)))
		buf.WriteString(label)
	}
	buf.WriteByte(0x00)
	buf.Write([]byte{0x00, 0x0c, 0x00, 0x01}) // QTYPE=PTR, QCLASS=IN
	return buf.Bytes()
}

func (c *ProtoDiscoveryCache) discoverMDNS(ctx context.Context, lanNet *net.IPNet, now time.Time) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()
	mcastAddr, err := net.ResolveUDPAddr("udp4", mdnsMulticastAddr)
	if err != nil {
		return
	}
	for _, svc := range mdnsQueryServices {
		_, _ = conn.WriteToUDP(buildMDNSQueryPacket(svc), mcastAddr)
	}
	deadline := time.Now().Add(mdnsListenWindow)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		if src == nil || !ipAllowedInLAN(src.IP.String(), lanNet) {
			continue
		}
		hint := parseMDNSResponse(buf[:n], src.IP.String())
		if hint.Name != "" || hint.Model != "" {
			hint.Source = "mdns"
			c.mergeHint(src.IP.String(), hint, now)
		}
	}
}

func readDNSName(msg []byte, offset int) (string, int, bool) {
	var parts []string
	cur := offset
	next := -1
	for jumps := 0; jumps < 16; jumps++ {
		if cur >= len(msg) {
			return "", 0, false
		}
		l := int(msg[cur])
		if l == 0 {
			if next == -1 {
				next = cur + 1
			}
			return strings.Join(parts, "."), next, true
		}
		if l&0xc0 == 0xc0 {
			if cur+1 >= len(msg) {
				return "", 0, false
			}
			ptr := ((l & 0x3f) << 8) | int(msg[cur+1])
			if ptr >= cur && next == -1 {
				return "", 0, false
			}
			if next == -1 {
				next = cur + 2
			}
			cur = ptr
			continue
		}
		if l&0xc0 != 0 || cur+1+l > len(msg) {
			return "", 0, false
		}
		parts = append(parts, string(msg[cur+1:cur+1+l]))
		cur += 1 + l
	}
	return "", 0, false
}

func extractMDNSInstanceName(full string) string {
	for _, svc := range mdnsQueryServices {
		suf := "." + strings.TrimSuffix(svc, ".")
		if idx := strings.Index(strings.ToLower(full), strings.ToLower(suf)); idx > 0 {
			return cleanProtoText(full[:idx])
		}
	}
	if idx := strings.Index(full, "._"); idx > 0 {
		return cleanProtoText(full[:idx])
	}
	return ""
}

func parseMDNSResponse(msg []byte, srcIP string) ProtoDiscoveryHint {
	if len(msg) < 12 {
		return ProtoDiscoveryHint{}
	}
	qdCount := int(binary.BigEndian.Uint16(msg[4:6]))
	anCount := int(binary.BigEndian.Uint16(msg[6:8]))
	nsCount := int(binary.BigEndian.Uint16(msg[8:10]))
	arCount := int(binary.BigEndian.Uint16(msg[10:12]))
	off := 12
	for i := 0; i < qdCount; i++ {
		_, next, ok := readDNSName(msg, off)
		if !ok || next+4 > len(msg) {
			return ProtoDiscoveryHint{}
		}
		off = next + 4
	}
	var out ProtoDiscoveryHint
	totalRR := anCount + nsCount + arCount
	for i := 0; i < totalRR && i < 64; i++ {
		rrName, next, ok := readDNSName(msg, off)
		if !ok || next+10 > len(msg) {
			break
		}
		rrType := binary.BigEndian.Uint16(msg[next : next+2])
		rdLen := int(binary.BigEndian.Uint16(msg[next+8 : next+10]))
		rdStart := next + 10
		if rdStart+rdLen > len(msg) {
			break
		}
		switch rrType {
		case 12: // PTR
			if target, _, ok := readDNSName(msg, rdStart); ok {
				if inst := extractMDNSInstanceName(target); inst != "" && out.Name == "" {
					out.Name = inst
				}
			}
		case 33: // SRV
			if rdLen > 6 {
				if target, _, ok := readDNSName(msg, rdStart+6); ok {
					if clean := cleanProtoText(target); clean != "" && out.Name == "" {
						out.Name = clean
					}
				}
			}
			if out.Name == "" {
				out.Name = extractMDNSInstanceName(rrName)
			}
		case 16: // TXT
			for p := rdStart; p < rdStart+rdLen; {
				tl := int(msg[p])
				p++
				if tl == 0 || p+tl > rdStart+rdLen {
					break
				}
				kv := string(msg[p : p+tl])
				p += tl
				k, v, found := strings.Cut(kv, "=")
				if !found {
					continue
				}
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "fn":
					if clean := cleanProtoText(v); clean != "" {
						out.Name = clean
					}
				case "model", "am", "md":
					if clean := cleanProtoText(v); clean != "" && out.Model == "" {
						out.Model = clean
					}
				}
			}
		case 1: // A (keep only matching sender when possible)
			if rdLen == 4 && net.IP(msg[rdStart:rdStart+4]).String() == srcIP && out.Name == "" {
				if clean := cleanProtoText(rrName); clean != "" {
					out.Name = clean
				}
			}
		}
		off = rdStart + rdLen
	}
	return out
}

func (c *ProtoDiscoveryCache) discoverSSDP(ctx context.Context, lanNet *net.IPNet, now time.Time) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()
	mcastAddr, err := net.ResolveUDPAddr("udp4", ssdpMulticastAddr)
	if err != nil {
		return
	}
	req := "M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nMAN: \"ssdp:discover\"\r\nMX: 1\r\nST: ssdp:all\r\n\r\n"
	_, _ = conn.WriteToUDP([]byte(req), mcastAddr)

	deadline := time.Now().Add(ssdpListenWindow)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetReadDeadline(deadline)
	seen := make(map[string]bool)
	buf := make([]byte, 2048)
	for ctx.Err() == nil && len(seen) < 24 {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		if src == nil || !ipAllowedInLAN(src.IP.String(), lanNet) {
			continue
		}
		loc := extractSSDPLocation(string(buf[:n]))
		if loc == "" || seen[loc] {
			continue
		}
		if !isSafeSSDPLocation(loc, src.IP.String(), lanNet) {
			continue
		}
		seen[loc] = true
		if h, ok := c.fetchSSDPDescription(ctx, loc); ok {
			h.Source = "ssdp"
			c.mergeHint(src.IP.String(), h, now)
		}
	}
}

func extractSSDPLocation(raw string) string {
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "location") {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isSafeSSDPLocation(rawURL, srcIP string, lanNet *net.IPNet) bool {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return false
	}
	host := u.Hostname()
	if host == "" || host != srcIP {
		return false
	}
	return ipAllowedInLAN(host, lanNet)
}

func (c *ProtoDiscoveryCache) fetchSSDPDescription(parent context.Context, rawURL string) (ProtoDiscoveryHint, bool) {
	ctx, cancel := context.WithTimeout(parent, ssdpFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return ProtoDiscoveryHint{}, false
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return ProtoDiscoveryHint{}, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ProtoDiscoveryHint{}, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ssdpMaxXMLBytes))
	if err != nil || len(body) == 0 {
		return ProtoDiscoveryHint{}, false
	}
	return parseSSDPXML(body)
}

func parseSSDPXML(body []byte) (ProtoDiscoveryHint, bool) {
	var doc struct {
		Device struct {
			FriendlyName string `xml:"friendlyName"`
			Manufacturer string `xml:"manufacturer"`
			ModelName    string `xml:"modelName"`
		} `xml:"device"`
	}
	if err := xml.Unmarshal(body, &doc); err != nil {
		return ProtoDiscoveryHint{}, false
	}
	h := ProtoDiscoveryHint{
		Name:   cleanProtoText(doc.Device.FriendlyName),
		Model:  cleanProtoText(doc.Device.ModelName),
		Vendor: cleanProtoText(doc.Device.Manufacturer),
	}
	return h, h.Name != "" || h.Model != "" || h.Vendor != ""
}

func (c *ProtoDiscoveryCache) discoverNBSTAT(ctx context.Context, targetIPs []string, lanNet *net.IPNet, now time.Time) {
	var targets []string
	for _, ip := range targetIPs {
		if len(targets) >= nbstatMaxHosts {
			break
		}
		if ipAllowedInLAN(ip, lanNet) {
			if existing, ok := c.Lookup(ip, now); ok && existing.Name != "" && !IsRawOrGenericClientName(existing.Name) {
				continue
			}
			targets = append(targets, ip)
		}
	}
	if len(targets) == 0 {
		return
	}
	jobs := make(chan string, len(targets))
	for _, ip := range targets {
		jobs <- ip
	}
	close(jobs)
	var wg sync.WaitGroup
	workers := min(nbstatWorkers, len(targets))
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer sysx.RecoverTask("lan-nbstat-worker")
			defer wg.Done()
			for ip := range jobs {
				if ctx.Err() != nil {
					return
				}
				if name := queryNBSTATName(ctx, ip); name != "" {
					c.mergeHint(ip, ProtoDiscoveryHint{Name: name, Source: "netbios"}, now)
				}
			}
		}()
	}
	wg.Wait()
}

var nbstatQueryPacket = []byte{
	0x80, 0x94, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00,
	0x20, 0x43, 0x4b, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41,
	0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41,
	0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x41, 0x00, 0x00, 0x21,
	0x00, 0x01,
}

func queryNBSTATName(ctx context.Context, ip string) string {
	d := net.Dialer{Timeout: nbstatHostDeadline}
	conn, err := d.DialContext(ctx, "udp4", net.JoinHostPort(ip, "137"))
	if err != nil {
		return ""
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(nbstatHostDeadline))
	if _, err := conn.Write(nbstatQueryPacket); err != nil {
		return ""
	}
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil || n < 57 {
		return ""
	}
	return parseNBSTATResponse(buf[:n])
}

func parseNBSTATResponse(resp []byte) string {
	if len(resp) < 57 {
		return ""
	}
	// Skip 12-byte header, encoded query name (ends with 0x00), 10-byte type/class/ttl/rdlen.
	off := 12
	for off < len(resp) && resp[off] != 0 {
		l := int(resp[off])
		if l&0xc0 == 0xc0 {
			off += 2
			break
		}
		off += 1 + l
	}
	if off < len(resp) && resp[off] == 0 {
		off++
	}
	off += 10
	if off >= len(resp) {
		return ""
	}
	numNames := int(resp[off])
	off++
	for i := 0; i < numNames && off+18 <= len(resp); i++ {
		rawName := strings.TrimSpace(string(resp[off : off+15]))
		suffix := resp[off+15]
		flags := binary.BigEndian.Uint16(resp[off+16 : off+18])
		off += 18
		// Unique workstation service (<00>, group bit 0x8000 clear).
		if suffix == 0x00 && (flags&0x8000) == 0 {
			if clean := cleanProtoText(rawName); clean != "" {
				return clean
			}
		}
	}
	return ""
}
