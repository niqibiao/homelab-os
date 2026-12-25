package gateway

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/model"
	"homelab-agent/internal/sysx"
)

// TailscaleProbeFunc checks reachability of an external subnet router and returns (online, latencyMs).
type TailscaleProbeFunc func(ctx context.Context, router config.TailscaleRouter) (bool, *float64)

func defaultProbeTailscaleRouter(ctx context.Context, r config.TailscaleRouter) (bool, *float64) {
	if r.ProbePort > 0 {
		addr := net.JoinHostPort(r.IP, strconv.Itoa(r.ProbePort))
		start := time.Now()
		d := net.Dialer{Timeout: 1500 * time.Millisecond}
		conn, err := d.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false, nil
		}
		ms := sysx.Round1(float64(time.Since(start).Microseconds()) / 1000.0)
		_ = conn.Close()
		return true, &ms
	}
	ms, state := ICMPPing(ctx, r.IP)
	if state == PingOK {
		v := ms
		return true, &v
	}
	return false, nil
}

// ReadTailscaleExternal probes configured external LAN Tailscale subnet routers and aggregates real availability.
func ReadTailscaleExternal(parent context.Context, routers []config.TailscaleRouter, lanSubnet string, probeFn TailscaleProbeFunc) model.TailscaleTelemetry {
	out := model.TailscaleTelemetry{
		Mode:    "external",
		Routers: make([]model.TailscaleRouterStatus, len(routers)),
	}
	if len(routers) == 0 {
		return out
	}
	if probeFn == nil {
		probeFn = defaultProbeTailscaleRouter
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	for i, r := range routers {
		out.Routers[i] = model.TailscaleRouterStatus{
			Name:        r.Name,
			IP:          r.IP,
			TailscaleIP: r.TailscaleIP,
			Role:        r.Role,
		}
		wg.Add(1)
		go func(idx int, target config.TailscaleRouter) {
			defer sysx.RecoverTask("tailscale-external-probe")
			defer wg.Done()
			online, lat := probeFn(ctx, target)
			out.Routers[idx].Online = online
			out.Routers[idx].LatencyMs = lat
		}(i, r)
	}
	wg.Wait()

	onlineCount := 0
	var primaryIP, fallbackIP string
	for _, st := range out.Routers {
		if !st.Online {
			continue
		}
		onlineCount++
		if st.TailscaleIP != "" {
			if fallbackIP == "" {
				fallbackIP = st.TailscaleIP
			}
			if st.Role == "primary" && primaryIP == "" {
				primaryIP = st.TailscaleIP
			}
		}
	}
	out.Online = onlineCount > 0
	out.DirectPeers = onlineCount
	out.RelayPeers = 0
	if out.Online {
		out.Subnet = lanSubnet
		if primaryIP != "" {
			out.IP = primaryIP
		} else {
			out.IP = fallbackIP
		}
	}
	return out
}
