package gateway

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/config"
)

func TestProbeOpticalModemWithFuncs(t *testing.T) {
	empty := ProbeOpticalModemWithFuncs(context.Background(), "", 80, nil, nil)
	if empty.Online || empty.ProbeStatus != "unconfigured" {
		t.Fatalf("expected unconfigured, got %+v", empty)
	}

	// TCP succeeds: must not invoke ICMP fallback.
	var icmpCalled atomic.Bool
	tcpOK := ProbeOpticalModemWithFuncs(
		context.Background(),
		"198.51.100.1",
		0,
		func(_ context.Context, addr string) (bool, *float64) {
			if addr != "198.51.100.1:80" {
				t.Fatalf("expected default port 80, got %s", addr)
			}
			ms := 1.4
			return true, &ms
		},
		func(context.Context, string) (float64, string) {
			icmpCalled.Store(true)
			return 0, PingTimeout
		},
	)
	if !tcpOK.Online || tcpOK.ProbeStatus != "tcp_ok" || tcpOK.LatencyMs == nil || *tcpOK.LatencyMs != 1.4 || icmpCalled.Load() {
		t.Fatalf("unexpected tcpOK result: %+v icmpCalled=%v", tcpOK, icmpCalled.Load())
	}

	// TCP fails, ICMP succeeds.
	icmpOK := ProbeOpticalModemWithFuncs(
		context.Background(),
		"198.51.100.1",
		8080,
		func(_ context.Context, addr string) (bool, *float64) {
			if addr != "198.51.100.1:8080" {
				t.Fatalf("expected explicit port 8080, got %s", addr)
			}
			return false, nil
		},
		func(_ context.Context, ip string) (float64, string) {
			if ip != "198.51.100.1" {
				t.Fatalf("unexpected ICMP host: %s", ip)
			}
			return 2.1, PingOK
		},
	)
	if !icmpOK.Online || icmpOK.ProbeStatus != "icmp_ok" || icmpOK.LatencyMs == nil || *icmpOK.LatencyMs != 2.1 {
		t.Fatalf("unexpected icmpOK result: %+v", icmpOK)
	}

	// Both TCP and ICMP fail.
	down := ProbeOpticalModemWithFuncs(
		context.Background(),
		"198.51.100.1",
		80,
		func(context.Context, string) (bool, *float64) { return false, nil },
		func(context.Context, string) (float64, string) { return 0, PingTimeout },
	)
	if down.Online || down.ProbeStatus != "unreachable" || down.LatencyMs != nil {
		t.Fatalf("unexpected down result: %+v", down)
	}
}

func TestOpticalModemProberCacheAndNonBlockingSnapshot(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	var calls atomic.Int32
	done := make(chan struct{}, 2)

	prober := &OpticalModemProber{
		ttl:   15 * time.Second,
		nowFn: func() time.Time { return now },
		probeFn: func(_ context.Context, ip string, port int) OpticalModemProbeResult {
			calls.Add(1)
			ms := 1.8
			select {
			case done <- struct{}{}:
			default:
			}
			return OpticalModemProbeResult{
				Online:      true,
				ProbeStatus: "tcp_ok",
				LatencyMs:   &ms,
				CheckedAt:   now,
			}
		},
	}
	cfg := &config.TopologyOpticalModem{ID: "optical-modem", IP: "198.51.100.1", ProbePort: 80}

	// Cold snapshot returns pending without blocking and triggers async probe.
	first := prober.Snapshot(context.Background(), cfg)
	if first.Online || first.ProbeStatus != "pending" {
		t.Fatalf("expected cold pending snapshot, got %+v", first)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async optical modem probe")
	}

	// Give the goroutine a moment to store the result.
	deadline := time.Now().Add(2 * time.Second)
	var second OpticalModemProbeResult
	for time.Now().Before(deadline) {
		second = prober.Snapshot(context.Background(), cfg)
		if second.Online {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !second.Online || second.ProbeStatus != "tcp_ok" || calls.Load() != 1 {
		t.Fatalf("expected cached online result with 1 call, got %+v calls=%d", second, calls.Load())
	}

	// Synchronous Refresh updates cache explicitly.
	refreshed := prober.Refresh(context.Background(), cfg)
	if !refreshed.Online || calls.Load() != 2 {
		t.Fatalf("expected Refresh to run second probe, got %+v calls=%d", refreshed, calls.Load())
	}
}
