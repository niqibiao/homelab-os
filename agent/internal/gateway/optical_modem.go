package gateway

import (
	"context"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const (
	opticalModemTCPTimeout  = 1500 * time.Millisecond
	opticalModemICMPTimeout = 1500 * time.Millisecond
	opticalModemCacheTTL    = 15 * time.Second
)

// OpticalModemProbeResult represents a real reachability observation for an upstream bridge modem.
type OpticalModemProbeResult struct {
	Online      bool
	ProbeStatus string
	LatencyMs   *float64
	CheckedAt   time.Time
}

// OpticalModemTCPProbeFunc dials a host:port and reports reachability and latency in milliseconds.
type OpticalModemTCPProbeFunc func(ctx context.Context, addr string) (bool, *float64)

// OpticalModemICMPProbeFunc sends a single ICMP probe and returns (latencyMs, PingState).
type OpticalModemICMPProbeFunc func(ctx context.Context, ip string) (float64, string)

func defaultOpticalModemTCPProbe(ctx context.Context, addr string) (bool, *float64) {
	start := time.Now()
	d := net.Dialer{Timeout: opticalModemTCPTimeout}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return false, nil
	}
	ms := sysx.Round1(float64(time.Since(start).Microseconds()) / 1000.0)
	_ = conn.Close()
	return true, &ms
}

// ProbeOpticalModemWithFuncs probes ip:probePort via TCP first and falls back to ICMP on failure.
func ProbeOpticalModemWithFuncs(
	ctx context.Context,
	ip string,
	probePort int,
	tcpFn OpticalModemTCPProbeFunc,
	icmpFn OpticalModemICMPProbeFunc,
) OpticalModemProbeResult {
	targetIP := strings.TrimSpace(ip)
	if targetIP == "" {
		return OpticalModemProbeResult{Online: false, ProbeStatus: "unconfigured"}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	port := 80
	if probePort >= 1 && probePort <= 65535 {
		port = probePort
	}
	if tcpFn == nil {
		tcpFn = defaultOpticalModemTCPProbe
	}
	if icmpFn == nil {
		icmpFn = ICMPPing
	}

	addr := net.JoinHostPort(targetIP, strconv.Itoa(port))
	tcpCtx, tcpCancel := context.WithTimeout(ctx, opticalModemTCPTimeout)
	ok, ms := tcpFn(tcpCtx, addr)
	tcpCancel()
	if ok {
		return OpticalModemProbeResult{
			Online:      true,
			ProbeStatus: "tcp_ok",
			LatencyMs:   ms,
			CheckedAt:   time.Now(),
		}
	}

	if ctx.Err() == nil {
		icmpCtx, icmpCancel := context.WithTimeout(ctx, opticalModemICMPTimeout)
		icmpMs, state := icmpFn(icmpCtx, targetIP)
		icmpCancel()
		if state == PingOK {
			lat := icmpMs
			return OpticalModemProbeResult{
				Online:      true,
				ProbeStatus: "icmp_ok",
				LatencyMs:   &lat,
				CheckedAt:   time.Now(),
			}
		}
	}

	return OpticalModemProbeResult{
		Online:      false,
		ProbeStatus: "unreachable",
		CheckedAt:   time.Now(),
	}
}

// OpticalModemProber caches real reachability probes for topologyLayout.opticalModem
// so telemetry publication never blocks on network I/O.
type OpticalModemProber struct {
	mu        sync.Mutex
	key       string
	result    OpticalModemProbeResult
	hasResult bool
	probing   bool
	ttl       time.Duration
	nowFn     func() time.Time
	probeFn   func(ctx context.Context, ip string, port int) OpticalModemProbeResult
}

// NewOpticalModemProber constructs a cached optical modem prober with default TCP->ICMP probing.
func NewOpticalModemProber() *OpticalModemProber {
	return &OpticalModemProber{
		ttl:   opticalModemCacheTTL,
		nowFn: time.Now,
		probeFn: func(ctx context.Context, ip string, port int) OpticalModemProbeResult {
			return ProbeOpticalModemWithFuncs(ctx, ip, port, nil, nil)
		},
	}
}

func opticalModemTargetKey(ip string, port int) string {
	return strings.TrimSpace(ip) + ":" + strconv.Itoa(port)
}

func (p *OpticalModemProber) now() time.Time {
	if p != nil && p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

// Refresh synchronously probes the modem (intended for background async workers) and updates cache.
func (p *OpticalModemProber) Refresh(ctx context.Context, cfg *config.TopologyOpticalModem) OpticalModemProbeResult {
	if p == nil || cfg == nil || strings.TrimSpace(cfg.IP) == "" {
		return OpticalModemProbeResult{Online: false, ProbeStatus: "unconfigured"}
	}
	ip := strings.TrimSpace(cfg.IP)
	port := cfg.EffectiveProbePort()
	key := opticalModemTargetKey(ip, port)

	p.mu.Lock()
	if p.probing && p.key == key {
		cached := p.result
		has := p.hasResult
		p.mu.Unlock()
		if has {
			return cached
		}
		return OpticalModemProbeResult{Online: false, ProbeStatus: "pending"}
	}
	p.probing = true
	p.key = key
	probeFn := p.probeFn
	p.mu.Unlock()

	res := probeFn(ctx, ip, port)
	if res.CheckedAt.IsZero() {
		res.CheckedAt = p.now()
	}

	p.mu.Lock()
	if p.key == key {
		p.result = res
		p.hasResult = true
	}
	p.probing = false
	p.mu.Unlock()
	return res
}

// Snapshot returns the cached probe result without blocking and triggers an async refresh when stale.
func (p *OpticalModemProber) Snapshot(ctx context.Context, cfg *config.TopologyOpticalModem) OpticalModemProbeResult {
	if p == nil || cfg == nil || strings.TrimSpace(cfg.IP) == "" {
		return OpticalModemProbeResult{Online: false, ProbeStatus: "unconfigured"}
	}
	ip := strings.TrimSpace(cfg.IP)
	port := cfg.EffectiveProbePort()
	key := opticalModemTargetKey(ip, port)
	now := p.now()

	p.mu.Lock()
	sameKey := p.key == key
	if !sameKey {
		p.key = key
		p.result = OpticalModemProbeResult{}
		p.hasResult = false
	}
	hasResult := p.hasResult
	cached := p.result
	fresh := hasResult && !cached.CheckedAt.IsZero() && now.Sub(cached.CheckedAt) < p.ttl
	shouldSpawn := !fresh && !p.probing && ctx != nil && ctx.Err() == nil
	if shouldSpawn {
		p.probing = true
	}
	probeFn := p.probeFn
	p.mu.Unlock()

	if shouldSpawn {
		go func() {
			defer sysx.RecoverTask("optical-modem-probe")
			res := probeFn(ctx, ip, port)
			if res.CheckedAt.IsZero() {
				res.CheckedAt = p.now()
			}
			p.mu.Lock()
			if p.key == key {
				p.result = res
				p.hasResult = true
			}
			p.probing = false
			p.mu.Unlock()
		}()
	}

	if hasResult {
		return cached
	}
	return OpticalModemProbeResult{Online: false, ProbeStatus: "pending"}
}
