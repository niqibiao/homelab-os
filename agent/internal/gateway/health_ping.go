package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

// Latency targets (optional site-configured primary probe target, plus Apple and
// Cloudflare via direct WAN ICMP; Google and GitHub through the site's proxy
// groups, because that is the path their users really take). Probed in parallel
// only while someone is looking at the overview.
const (
	HealthPingInterval   = 30 * time.Second
	HealthPingFresh      = 90 * time.Second
	GoogleProbeTargetURL = "https://www.gstatic.com/generate_204"
	GitHubProbeTargetURL = "https://github.com/robots.txt"
)

// Ping outcomes. Only PingTimeout means the target did not answer; the other
// two failures say nothing about the line.
const (
	PingOK          = "ok"
	PingTimeout     = "timeout"     // sent, no reply in time
	PingUnavailable = "unavailable" // the probe could not run or could not send
	PingUnparsed    = "unparsed"    // a reply came back in a form this does not read
)

type PingTarget struct {
	ID        string   `json:"id"`
	Label     string   `json:"label"`
	Host      string   `json:"host"`
	LatencyMs *float64 `json:"latencyMs,omitempty"` // absent: not measured yet
	Lost      bool     `json:"lost,omitempty"`      // measured, no reply
	State     string   `json:"state,omitempty"`     // absent: not measured yet
	At        int64    `json:"at,omitempty"`
}

type PingFunc func(ctx context.Context, host string) (ms float64, state string)

type HealthPinger struct {
	Mu      sync.Mutex
	Targets []PingTarget
	Started time.Time
	Running bool
	Observe func(string, time.Time, float64, string)
	ping    PingFunc
	onPush  func()
	onPull  func()
}

func NewHealthPinger(site *config.SiteConfig, ping PingFunc) *HealthPinger {
	targets := make([]PingTarget, 0, 5)
	if site != nil {
		if primary := site.PrimaryProbeTarget(); primary != "" {
			targets = append(targets, PingTarget{ID: "cn", Label: "主测速节点", Host: primary})
		}
	}
	targets = append(targets,
		PingTarget{ID: "apple", Label: "Apple", Host: "17.253.144.10"},
		PingTarget{ID: "cloudflare", Label: "Cloudflare", Host: "1.1.1.1"},
		PingTarget{ID: "google", Label: "Google", Host: "google.com"},
		PingTarget{ID: "github", Label: "GitHub", Host: "github.com"},
	)
	return &HealthPinger{ping: ping, Targets: targets}
}

// Attach connects optional root bridge state synchronization callbacks invoked under p.Mu.
func (p *HealthPinger) Attach(onPush, onPull func()) {
	p.Mu.Lock()
	p.onPush = onPush
	p.onPull = onPull
	p.Mu.Unlock()
}

// ProbeHealthTarget probes google.com and github.com via Mihomo delay check
// and other targets via direct ICMP with a single immediate retry on timeout.
func ProbeHealthTarget(ctx context.Context, host string, proxyGroups []string, mihomoReady bool, mihomoReqCtx func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error)) (float64, string) {
	switch host {
	case "github.com":
		return MihomoDelayProbe(ctx, GitHubProbeTargetURL, proxyGroups, mihomoReady, mihomoReqCtx)
	case "google.com":
		return MihomoDelayProbe(ctx, GoogleProbeTargetURL, proxyGroups, mihomoReady, mihomoReqCtx)
	default:
		return ICMPPingWithRetry(ctx, host, ICMPPing)
	}
}

// ICMPPingWithRetry runs pingFn once and retries immediately at most once when
// the first packet reports PingTimeout, avoiding false red alerts on transient
// single-packet WAN ICMP drops without using non-portable sub-second -i flags.
func ICMPPingWithRetry(ctx context.Context, host string, pingFn PingFunc) (float64, string) {
	if pingFn == nil {
		return 0, PingUnavailable
	}
	totalCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ms, state := pingFn(totalCtx, host)
	if state == PingTimeout && totalCtx.Err() == nil {
		return pingFn(totalCtx, host)
	}
	return ms, state
}

func MihomoDelayProbe(ctx context.Context, targetURL string, groups []string, mihomoReady bool, mihomoReqCtx func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error)) (float64, string) {
	if !mihomoReady || mihomoReqCtx == nil {
		return 0, PingUnavailable
	}
	escapedTarget := url.QueryEscape(targetURL)
	for _, group := range groups {
		if ctx.Err() != nil {
			return 0, PingUnavailable
		}
		reqCtx, cancel := context.WithTimeout(ctx, 2400*time.Millisecond)
		path := "/proxies/" + url.PathEscape(group) + "/delay?timeout=2000&url=" + escapedTarget
		resp, err := mihomoReqCtx(reqCtx, http.MethodGet, path, nil)
		if err != nil {
			cancel()
			// Local Mihomo controller unreachable or stalled is not evidence of
			// remote packet loss; only Mihomo's own 503/504/408 response proves
			// the probe ran and timed out.
			return 0, PingUnavailable
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		cancel()
		if resp.StatusCode == http.StatusNotFound {
			continue
		}
		if readErr != nil {
			if ctx.Err() != nil {
				return 0, PingUnavailable
			}
			return 0, PingUnparsed
		}
		if resp.StatusCode == http.StatusOK {
			var res struct {
				Delay float64 `json:"delay"`
			}
			if err := json.Unmarshal(body, &res); err == nil && res.Delay > 0 {
				return sysx.Round1(res.Delay), PingOK
			}
			return 0, PingUnparsed
		}
		if resp.StatusCode == http.StatusGatewayTimeout ||
			resp.StatusCode == http.StatusRequestTimeout ||
			resp.StatusCode == http.StatusServiceUnavailable ||
			strings.Contains(strings.ToLower(string(body)), "timeout") {
			return 0, PingTimeout
		}
		return 0, PingUnavailable
	}
	return 0, PingUnavailable
}

func ICMPPing(ctx context.Context, host string) (float64, string) {
	host = strings.TrimSpace(host)
	if host == "" {
		return 0, PingUnavailable
	}
	c, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	cmd := sysx.Command(c, "ping", "-c", "1", "-W", "2", host)
	out := &cappedBuffer{max: 8192, stop: cancel}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	if out.overflow {
		return 0, PingUnparsed
	}
	return ClassifyPing(out.buf.String(), err, c.Err() != nil)
}

// ClassifyPing reads one `ping -c 1` run. Loss is reported only when ping
// itself says the packet went out and nothing came back.
func ClassifyPing(out string, runErr error, timedOut bool) (float64, string) {
	if _, rest, found := strings.Cut(out, "time="); found {
		if f := strings.Fields(rest); len(f) > 0 {
			if v, err := strconv.ParseFloat(strings.TrimSuffix(f[0], "ms"), 64); err == nil && v >= 0 {
				return sysx.Round1(v), PingOK
			}
		}
		return 0, PingUnparsed
	}
	sent := strings.Contains(out, "packets transmitted")
	switch {
	case sent && strings.Contains(out, "100% packet loss"):
		return 0, PingTimeout
	case timedOut:
		// A killed process without a loss report is not evidence of packet loss.
		return 0, PingUnavailable
	case runErr != nil && !sent:
		// Not installed, not permitted, no route, bad address: nothing was measured.
		return 0, PingUnavailable
	}
	return 0, PingUnparsed
}

// View returns the last results and, when they are due, starts one round in
// the background. Stale results are dropped instead of being shown as current.
func (p *HealthPinger) View(ctx context.Context, now time.Time) []PingTarget {
	p.Mu.Lock()
	defer p.Mu.Unlock()
	if p.onPull != nil {
		p.onPull()
	}
	if !p.Running && now.Sub(p.Started) >= HealthPingInterval && ctx != nil && ctx.Err() == nil {
		p.Running, p.Started = true, now
		if p.onPush != nil {
			p.onPush()
		}
		hosts := make([]string, len(p.Targets))
		for i, t := range p.Targets {
			hosts[i] = t.Host
		}
		go func() {
			defer sysx.RecoverTask("health-ping")
			defer func() {
				p.Mu.Lock()
				p.Running = false
				if p.onPush != nil {
					p.onPush()
				}
				p.Mu.Unlock()
			}()
			var wg sync.WaitGroup
			for i, host := range hosts {
				if ctx.Err() != nil {
					break
				}
				wg.Add(1)
				go func(idx int, h string) {
					defer sysx.RecoverTask("health-ping-host")
					defer wg.Done()
					ms, state := p.ping(ctx, h)
					if ctx.Err() != nil {
						return // shutting down: the killed probe measured nothing
					}
					p.Mu.Lock()
					t := &p.Targets[idx]
					at := time.Now()
					t.At, t.State, t.Lost, t.LatencyMs = at.UnixMilli(), state, state == PingTimeout, nil
					if state == PingOK {
						t.LatencyMs = &ms
					}
					id := t.ID
					obs := p.Observe
					p.Mu.Unlock()
					if obs != nil {
						obs(id, at, ms, state)
					}
				}(i, host)
			}
			wg.Wait()
		}()
	}
	out := make([]PingTarget, len(p.Targets))
	for i, t := range p.Targets {
		if t.At == 0 || now.Sub(time.UnixMilli(t.At)) > HealthPingFresh {
			t = PingTarget{ID: t.ID, Label: t.Label, Host: t.Host}
		}
		out[i] = t
	}
	return out
}
