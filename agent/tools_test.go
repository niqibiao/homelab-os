package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/drive"
)

type fakeExec struct {
	mu    sync.Mutex
	calls []toolCmd
	reply func(ctx context.Context, c toolCmd) ([]byte, error)
}

func (f *fakeExec) run(ctx context.Context, c toolCmd) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.reply == nil {
		return nil, nil
	}
	return f.reply(ctx, c)
}
func (f *fakeExec) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func toolAgent(t *testing.T) (*Agent, *fakeExec, *http.ServeMux) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{life: agentLifecycle{cfg: Config{DataDir: t.TempDir()}, ctx: ctx}, clients: agentClientIdentity{ipToMac: map[string]string{}, ipToName: map[string]string{}}}
	// The audit writer reads the drive roots: let it finish before they are restored.
	t.Cleanup(func() {
		cancel()
		l := a.toolbox().audit
		l.started.Do(func() { close(l.stopped) })
		<-l.stopped
	})
	fx := &fakeExec{}
	a.toolbox().run = fx.run
	mux := http.NewServeMux()
	(toolsRoutes{a}).register(mux)
	return a, fx, mux
}

// The address httptest gives every request.
const testClient = "192.0.2.1"

// A token that is already old enough to spend.
func agedToken(a *Agent, op, target string) string {
	tok, _ := a.toolbox().confirm.issue(op, target, testClient, time.Now().Add(-time.Second))
	return tok
}

func call(mux http.Handler, method, url, body, token string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("X-HL-Confirm", token)
	}
	mux.ServeHTTP(rr, req)
	return rr
}

func drainAudit(a *Agent) []AuditEvent {
	l := a.toolbox().audit
	deadline := time.Now().Add(2 * time.Second)
	for len(l.queue) > 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	time.Sleep(5 * time.Millisecond)
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]AuditEvent(nil), l.ring...)
}

func TestToolRoutesRegisterOnBareAgent(t *testing.T) {
	m := http.NewServeMux()
	(&Agent{}).registerRoutes(m)
	for _, path := range []string{
		"/api/v1/audit", "/api/v1/timeline", "/api/v1/tools/confirm", "/api/v1/tools/docker/logs/stream", "/api/v1/tools/docker/history",
		"/api/v1/tools/docker/inspect", "/api/v1/tools/caddy/routes", "/api/v1/tools/storage/usage", "/api/v1/tools/storage/wake",
		"/api/v1/tools/storage/smart", "/api/v1/tools/storage/samba", "/api/v1/tools/snapshots", "/api/v1/system/config-restore",
		"/api/v1/tools/conntrack", "/api/v1/tools/capture", "/api/v1/tools/traceroute/stream", "/api/v1/tools/mdns",
	} {
		if _, pattern := m.Handler(httptest.NewRequest("GET", path, nil)); pattern != path {
			t.Errorf("%s routed to %q", path, pattern)
		}
	}
}

// ---- audit ----

func TestRecordAuditNeverBlocksAndCountsDrops(t *testing.T) {
	a := &Agent{}
	l := a.toolbox().audit
	l.started.Do(func() {}) // no writer: the queue fills
	done := make(chan struct{})
	go func() {
		for i := 0; i < auditQueueSize+40; i++ {
			a.recordAudit("operation", "info", "事件", nil)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("recordAudit blocked on a full queue")
	}
	if got := l.dropped.Load(); got != 40 {
		t.Fatalf("dropped=%d", got)
	}
}

func TestAuditPersistsRotatesAndFilters(t *testing.T) {
	a, _, mux := toolAgent(t)
	l := a.toolbox().audit
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, cstZone)
	clock := now.Add(-100 * 24 * time.Hour)
	l.now = func() time.Time { return clock }
	a.recordAudit("disk", "notice", "很久以前", nil)
	drainAudit(a)
	for i := 0; i < 5; i++ {
		clock = now.Add(time.Duration(i-5) * time.Hour)
		a.recordAudit("container", []string{"info", "notice", "warn", "critical", "bogus"}[i], fmt.Sprintf("事件 %d", i),
			map[string]string{"k": strings.Repeat("v", 500), "": "x"})
		drainAudit(a)
	}
	files, _ := filepath.Glob(filepath.Join(l.dir, "audit-*.jsonl"))
	if len(files) != 1 && len(files) != 2 {
		t.Fatalf("expected the 100 day old file to be pruned, have %v", files)
	}
	for _, f := range files {
		if strings.Contains(f, "2026-09") {
			t.Fatalf("stale file kept: %s", f)
		}
		if st, _ := os.Stat(f); st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", st.Mode())
		}
	}
	// A fresh process sees history from disk only.
	l.mu.Lock()
	l.ring = nil
	l.mu.Unlock()
	page := l.query(auditQuery{Since: now.Add(-24 * time.Hour).UnixMilli(), Until: now.UnixMilli(), Limit: 2})
	if len(page.Events) != 2 || page.Next == "" || !page.Complete || page.Events[0].Summary != "事件 4" || page.Events[0].Level != "info" {
		t.Fatalf("%+v", page)
	}
	if page.Counts["info"] != 2 || page.Counts["warn"] != 1 || page.Counts["critical"] != 1 || page.Counts["notice"] != 1 {
		t.Fatalf("counts %v", page.Counts)
	}
	if v := page.Events[0].Fields["k"]; len(v) != 200 || len(page.Events[0].Fields) != 1 {
		t.Fatalf("fields not bounded: %d", len(v))
	}
	rest := l.query(auditQuery{Since: now.Add(-24 * time.Hour).UnixMilli(), Until: now.UnixMilli(), Limit: 2, Before: page.Next})
	if len(rest.Events) != 2 || rest.Events[0].Summary != "事件 2" {
		t.Fatalf("second page %+v", rest.Events)
	}
	only := l.query(auditQuery{Since: 0, Until: now.UnixMilli(), Levels: map[string]bool{"critical": true}, Category: "container"})
	if len(only.Events) != 1 || only.Events[0].Summary != "事件 3" {
		t.Fatalf("filter %+v", only.Events)
	}
	if rr := call(mux, "GET", "/api/v1/audit?level=loud", "", ""); rr.Code != 400 {
		t.Fatal(rr.Code)
	}
	if rr := call(mux, "GET", "/api/v1/audit?category=../x", "", ""); rr.Code != 400 {
		t.Fatal(rr.Code)
	}
	if rr := call(mux, "GET", "/api/v1/audit", "", ""); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"events"`) {
		t.Fatal(rr.Code, rr.Body.String())
	}
}

func TestAuditSurvivesWriteFailureAndAvoidsDataDisk(t *testing.T) {
	sata, _ := testDrives(t)
	if dataFile(filepath.Join(sata, "hl"), "audit") != "" || newAuditLog(sata).dir != "" {
		t.Fatal("audit must never target the spinning disk")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "audit"), []byte("not a directory"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Agent{life: agentLifecycle{cfg: Config{DataDir: dir}}}
	a.recordAudit("safeops", "warn", "写盘失败也要留在内存", nil)
	events := drainAudit(a)
	if len(events) != 1 || a.toolbox().audit.failed.Load() == 0 {
		t.Fatalf("events=%d failed=%d", len(events), a.toolbox().audit.failed.Load())
	}
	big := &Agent{}
	for i := 0; i < auditRingSize+25; i++ {
		big.recordAudit("operation", "info", fmt.Sprint("n", i), nil)
		if i%100 == 0 {
			drainAudit(big)
		}
	}
	if got := drainAudit(big); len(got) != auditRingSize || got[len(got)-1].Summary != fmt.Sprint("n", auditRingSize+24) {
		t.Fatalf("ring holds %d", len(got))
	}
}

func TestAuditWrapperAndAutopilotSource(t *testing.T) {
	a := &Agent{}
	h := (auditRoutes{a}).auditWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/system/reboot" {
			http.Error(w, "no", http.StatusServiceUnavailable)
		}
	}))
	for _, p := range []string{"/api/v1/system/reboot", "/api/v1/system/sqm", "/api/v1/telemetry"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", p, strings.NewReader(`{"secret":"x"}`)))
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/api/v1/system/sqm", nil))
	(auditRoutes{a}).auditAutopilot(AutopilotDecisionEvent{Kind: "switch", Target: "Proxy", From: "A", To: "B", Applied: true})
	(auditRoutes{a}).auditAutopilot(AutopilotDecisionEvent{Kind: "switch", Target: "Proxy", Applied: false})
	(auditRoutes{a}).auditAutopilot(AutopilotDecisionEvent{Kind: "probe"})
	ev := drainAudit(a)
	if len(ev) != 3 || ev[0].Summary != "主路由重启未执行" || ev[0].Level != "warn" || ev[1].Summary != "SQM 队列变更" || ev[2].Category != "autopilot" || ev[2].Fields["to"] != "B" {
		t.Fatalf("%+v", ev)
	}
	for _, e := range ev {
		if strings.Contains(fmt.Sprint(e), "secret") {
			t.Fatal("request body leaked into the audit trail")
		}
	}
	ap := &ProxyAutopilot{}
	var got []string
	ap.onEvent = func(e AutopilotDecisionEvent) { got = append(got, e.Kind) }
	ap.appendEventLocked(AutopilotDecisionEvent{Kind: "freeze"})
	if len(got) != 1 {
		t.Fatal("autopilot hook not called")
	}
}

func TestConfirmTokens(t *testing.T) {
	var c confirmStore
	now := time.Now()
	if _, ok := c.issue("rm.everything", "x", testClient, now); ok {
		t.Fatal("unknown operation accepted")
	}
	tok, _ := c.issue("capture.start", "wan", testClient, now)
	if c.consume(tok, "capture.start", "wan", testClient, now.Add(100*time.Millisecond)) {
		t.Fatal("spent before the minimum age")
	}
	if c.consume(tok, "capture.start", "wan", testClient, now.Add(time.Second)) {
		t.Fatal("a rejected token must not be reusable")
	}
	tok, _ = c.issue("capture.start", "wan", testClient, now)
	if c.consume(tok, "capture.start", "lan-dns", testClient, now.Add(time.Second)) || c.consume(tok, "capture.start", "wan", testClient, now.Add(time.Second)) {
		t.Fatal("token must be bound to its target and burn on mismatch")
	}
	tok, _ = c.issue("docker.stop", "go2rtc", testClient, now)
	if c.consume(tok, "docker.stop", "go2rtc", testClient, now.Add(2*confirmTTL)) {
		t.Fatal("expired token accepted")
	}
	tok, _ = c.issue("docker.stop", "go2rtc", testClient, now)
	if !c.consume(tok, "docker.stop", "go2rtc", testClient, now.Add(time.Second)) || c.consume(tok, "docker.stop", "go2rtc", testClient, now.Add(time.Second)) {
		t.Fatal("token must work exactly once")
	}
	// Asked for from one address, spent from another: refused, and burnt.
	tok, _ = c.issue("docker.stop", "go2rtc", testClient, now)
	if c.consume(tok, "docker.stop", "go2rtc", "192.0.2.99", now.Add(time.Second)) || c.consume(tok, "docker.stop", "go2rtc", testClient, now.Add(time.Second)) {
		t.Fatal("token spent from another address")
	}
	if _, ok := c.issue("docker.stop", "go2rtc", "", now); ok {
		t.Fatal("token issued without a client address")
	}
	for i := 0; i < 100; i++ {
		c.issue("docker.stop", fmt.Sprint(i), testClient, now)
	}
	if len(c.items) > confirmCapacity {
		t.Fatalf("store grew to %d", len(c.items))
	}
}

// ---- docker ----

type fakeDocker struct {
	t       *testing.T
	name    string
	env     []string
	logs    func(w io.Writer, ctx context.Context)
	actions atomic.Int32
	closed  atomic.Int32
}

type notifyBody struct {
	io.Reader
	closed func()
	once   sync.Once
}

func (b *notifyBody) Close() error { b.once.Do(b.closed); return nil }

func (d *fakeDocker) RoundTrip(r *http.Request) (*http.Response, error) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/json"):
		rr := httptest.NewRecorder()
		_ = json.NewEncoder(rr).Encode(map[string]any{"Name": "/" + d.name, "Id": strings.Repeat("a", 64), "Config": map[string]any{"Env": d.env}})
		return rr.Result(), nil
	case strings.HasSuffix(r.URL.Path, "/logs"):
		if r.URL.Query().Get("follow") != "1" {
			d.t.Error("live logs must follow")
		}
		pr, pw := io.Pipe()
		go func() { d.logs(pw, r.Context()); pw.Close() }()
		go func() { <-r.Context().Done(); pw.CloseWithError(r.Context().Err()) }()
		return &http.Response{StatusCode: 200, Body: &notifyBody{Reader: pr, closed: func() { d.closed.Add(1) }}, Header: http.Header{}}, nil
	case r.Method == "POST":
		d.actions.Add(1)
		return httptest.NewRecorder().Result(), nil
	}
	return nil, fmt.Errorf("unexpected %s", r.URL)
}

func frame(s string) []byte {
	b := make([]byte, 8, 8+len(s))
	b[0] = 1
	binary.BigEndian.PutUint32(b[4:], uint32(len(s)))
	return append(b, s...)
}

func dockerAgent(t *testing.T, d *fakeDocker) (*Agent, *http.ServeMux) {
	a, _, mux := toolAgent(t)
	a.life.site = &config.SiteConfig{EnableContainers: true}
	// A successful action publishes telemetry. Keep the fake Docker service
	// independent of the host's network devices, including on Linux.
	a.cache.cachedPorts = []PortTelemetry{{}}
	d.t = t
	client := &http.Client{Transport: d}
	a.life.dockerClient, a.life.dockerActionClient = client, client
	(dockerRoutes{a}).register(mux)
	return a, mux
}

func TestDockerLogStreamLimits(t *testing.T) {
	d := &fakeDocker{name: "openlist", logs: func(w io.Writer, _ context.Context) {
		w.Write(frame("first\n" + strings.Repeat("x", 3*dockerLogMaxLineLen) + "\n"))
		for i := 0; i < dockerLogMaxLines+50; i++ {
			if _, err := w.Write(frame("line\n")); err != nil {
				return
			}
		}
	}}
	_, mux := dockerAgent(t, d)
	rr := call(mux, "GET", "/api/v1/tools/docker/logs/stream?id=aaaaaaaaaaaa&tail=10", "", "")
	body := rr.Body.String()
	if rr.Code != 200 || rr.Header().Get("Content-Type") != "text/event-stream" {
		t.Fatal(rr.Code, body[:min(200, len(body))])
	}
	if n := strings.Count(body, `data: {"line"`); n != dockerLogMaxLines {
		t.Fatalf("sent %d lines", n)
	}
	if !strings.Contains(body, `"truncated":true`) || !strings.Contains(body, `"end":"limit"`) || strings.Contains(body, strings.Repeat("x", dockerLogMaxLineLen+1)) {
		t.Fatal("line length or line count cap not applied")
	}
	if d.closed.Load() != 1 {
		t.Fatal("docker stream left open at the limit")
	}
	for _, bad := range []string{"id=aaaaaaaaaaaa&tail=9999", "id=../../etc", "id=aaaaaaaaaaaa&tail=-1"} {
		if rr := call(mux, "GET", "/api/v1/tools/docker/logs/stream?"+bad, "", ""); rr.Code != 400 && rr.Code != 502 {
			t.Fatalf("%s -> %d", bad, rr.Code)
		}
	}
}

func TestDockerLogStreamConcurrencyAndDisconnect(t *testing.T) {
	d := &fakeDocker{name: "openlist", logs: func(w io.Writer, ctx context.Context) {
		w.Write(frame("hello\n"))
		<-ctx.Done()
	}}
	_, mux := dockerAgent(t, d)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	open := func() (*http.Response, context.CancelFunc) {
		ctx, cancel := context.WithCancel(context.Background())
		req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/v1/tools/docker/logs/stream?id=aaaaaaaaaaaa", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp, cancel
	}
	r1, c1 := open()
	r2, c2 := open()
	defer c2()
	if r1.StatusCode != 200 || r2.StatusCode != 200 {
		t.Fatal(r1.StatusCode, r2.StatusCode)
	}
	r3, c3 := open()
	if r3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third viewer got %d", r3.StatusCode)
	}
	c3()
	c1() // the viewer leaves
	deadline := time.Now().Add(3 * time.Second)
	for d.closed.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if d.closed.Load() < 1 {
		t.Fatal("docker stream kept open after the viewer left")
	}
	for time.Now().Before(deadline) {
		r4, c4 := open()
		code := r4.StatusCode
		c4()
		if code == 200 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("slot not released after disconnect")
}

func TestDockerInspectShowsEnvNamesOnly(t *testing.T) {
	d := &fakeDocker{name: "home-assistant", env: []string{"CLOUDFLARE_API_TOKEN=cf-secret-value", "TZ=Asia/Shanghai", "EMPTY"}}
	_, mux := dockerAgent(t, d)
	rr := call(mux, "GET", "/api/v1/tools/docker/inspect?id=aaaaaaaaaaaa", "", "")
	body := rr.Body.String()
	if rr.Code != 200 || !strings.Contains(body, "CLOUDFLARE_API_TOKEN") || !strings.Contains(body, `"protection":"guarded"`) {
		t.Fatal(rr.Code, body)
	}
	if strings.Contains(body, "cf-secret-value") || strings.Contains(body, "Asia/Shanghai") {
		t.Fatal("environment value exposed: " + body)
	}
}

func TestDockerProtectionGuards(t *testing.T) {
	d := &fakeDocker{name: "home-assistant"}
	a, mux := dockerAgent(t, d)
	for _, op := range []string{"stop", "restart"} {
		if rr := call(mux, "POST", "/api/v1/docker/aaaaaaaaaaaa/"+op, "", ""); rr.Code != http.StatusPreconditionRequired {
			t.Fatalf("%s without confirmation: %d", op, rr.Code)
		}
		if rr := call(mux, "POST", "/api/v1/docker/aaaaaaaaaaaa/"+op, "", agedToken(a, "docker."+op, "go2rtc")); rr.Code != http.StatusPreconditionRequired {
			t.Fatalf("%s with another container's token: %d", op, rr.Code)
		}
	}
	if d.actions.Load() != 0 {
		t.Fatal("guarded container was acted on")
	}
	if rr := call(mux, "POST", "/api/v1/docker/aaaaaaaaaaaa/restart", "", agedToken(a, "docker.restart", "home-assistant")); rr.Code != 200 || d.actions.Load() != 1 {
		t.Fatal(rr.Code, d.actions.Load())
	}
	if rr := call(mux, "POST", "/api/v1/docker/aaaaaaaaaaaa/start", "", ""); rr.Code != 200 {
		t.Fatal("start needs no confirmation", rr.Code)
	}
	d.name = "caddy-tls"
	if rr := call(mux, "POST", "/api/v1/docker/aaaaaaaaaaaa/stop", "", agedToken(a, "docker.stop", "caddy-tls")); rr.Code != 403 {
		t.Fatal("the console entry point stays locked", rr.Code)
	}
	ev := drainAudit(a)
	if len(ev) != 2 || ev[0].Level != "warn" || ev[0].Fields["container"] != "home-assistant" {
		t.Fatalf("%+v", ev)
	}
}

func TestDockerHistoryFoldsExistingSamples(t *testing.T) {
	h := &dockerHistory{path: filepath.Join(t.TempDir(), "h.json")}
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, cstZone)
	s := func(cpu float64, rx uint64) map[string]dockerStatSample {
		return map[string]dockerStatSample{
			"a": {Name: "openlist", Sampled: true, CPUPct: cpu, MemMB: 100, HasNet: true, NetRx: rx, NetTx: rx / 2},
			"b": {Name: "go2rtc", Sampled: true, CPUPct: 1, MemMB: 50},
			"c": {Name: "broken"},
		}
	}
	if h.observe(t0, s(10, 1000)) != nil || h.observe(t0.Add(time.Minute), s(30, 5000)) != nil {
		t.Fatal("nothing to persist inside a bucket")
	}
	save := h.observe(t0.Add(dockerHistBucket), s(0, 100)) // counter reset: container restarted
	if save == nil {
		t.Fatal("closed bucket not persisted")
	}
	pts := h.points("openlist")
	if len(pts) != 2 || pts[0].CPU != 20 || *pts[0].Rx != 4000 || *pts[0].Tx != 2000 {
		t.Fatalf("%+v", pts)
	}
	if pts[1].Rx != nil || pts[1].Tx != nil {
		t.Fatal("a counter reset has no difference to report: it must be absent, not zero")
	}
	if host := h.points("go2rtc"); len(host) != 2 || host[0].Rx != nil {
		t.Fatal("host network container must report no traffic, not zero")
	}
	if len(h.points("broken")) != 0 {
		t.Fatal("unsampled container recorded")
	}
	for i := 2; i < dockerHistPoints+20; i++ {
		h.observe(t0.Add(time.Duration(i)*dockerHistBucket), s(1, uint64(i)*1000))
	}
	if n := len(h.points("openlist")); n > dockerHistPoints+1 {
		t.Fatalf("history unbounded: %d", n)
	}
	if err := os.WriteFile(h.path, save, 0600); err != nil {
		t.Fatal(err)
	}
	restored := &dockerHistory{path: h.path}
	restored.mu.Lock()
	restored.loadLocked()
	restored.mu.Unlock() // every stored point is older than 24h relative to the wall clock or kept: both are valid, it must not fail
}

func TestContainerStopIsAudited(t *testing.T) {
	a := &Agent{}
	run := func(names ...string) {
		m := map[string]dockerStatSample{}
		for _, n := range names {
			m[n] = dockerStatSample{Name: n}
		}
		(dockerBridge{a}).auditContainerChanges(time.Now(), m)
	}
	run("openlist", "go2rtc", "caddy-tls")
	(dockerBridge{a}).noteDockerAction("openlist")
	run("caddy-tls")
	run("caddy-tls", "go2rtc")
	(dockerBridge{a}).auditContainerHealth([]DockerTelemetry{{Name: "caddy-tls", Uptime: "Up 2 hours (unhealthy)"}})
	(dockerBridge{a}).auditContainerHealth([]DockerTelemetry{{Name: "caddy-tls", Uptime: "Up 2 hours (unhealthy)"}})
	ev := drainAudit(a)
	if len(ev) != 3 || ev[0].Summary != "容器 go2rtc 已停止运行" || ev[0].Level != "critical" || ev[1].Level != "info" || ev[2].Summary != "容器 caddy-tls 状态异常" {
		t.Fatalf("%+v", ev)
	}
}

func TestCaddyRoutesAndSnippet(t *testing.T) {
	src := "{\n\temail x@example.com\n}\n(cf_tls) {\n\ttls {\n\t\tdns cloudflare {env.CLOUDFLARE_API_TOKEN}\n\t}\n}\nhttp://192.0.2.1 {\n\treverse_proxy 127.0.0.1:4180 {\n\t\tflush_interval -1\n\t}\n}\nhomelab.example, console.example {\n\timport cf_tls\n\treverse_proxy 127.0.0.1:4180\n}\n# ha.example {\n"
	routes, snippets := parseCaddyfile([]byte(src))
	if len(routes) != 2 || !reflect.DeepEqual(routes[1].Hosts, []string{"homelab.example", "console.example"}) || routes[1].Upstreams[0] != "127.0.0.1:4180" ||
		!routes[0].Streaming || routes[1].Imports[0] != "cf_tls" || len(snippets) != 1 {
		t.Fatalf("%+v %v", routes, snippets)
	}
	old := caddyfilePath
	t.Cleanup(func() { caddyfilePath = old })
	caddyfilePath = filepath.Join(t.TempDir(), "Caddyfile")
	os.WriteFile(caddyfilePath, []byte(src), 0600)
	a, _, mux := toolAgent(t)
	a.life.site = &config.SiteConfig{EnableContainers: true}
	rr := call(mux, "GET", "/api/v1/tools/caddy/routes", "", "")
	if rr.Code != 200 || strings.Contains(rr.Body.String(), "CLOUDFLARE") || strings.Contains(rr.Body.String(), "example.com") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	ok := call(mux, "GET", "/api/v1/tools/caddy/routes?host=nas.example&upstream=127.0.0.1:5244", "", "")
	if ok.Code != 200 || !strings.Contains(ok.Body.String(), `nas.example {\n\timport cf_tls\n\treverse_proxy 127.0.0.1:5244\n}`) {
		t.Fatal(ok.Code, ok.Body.String())
	}
	for q, want := range map[string]int{
		"host=console.example&upstream=127.0.0.1:1":       409,
		"host=nas.example&upstream=8.8.8.8:80":            400,
		"host=nas.example&upstream=127.0.0.1:80%0Aimport": 400,
		"host=a%20{&upstream=127.0.0.1:80":                400,
		"host=nas.example&upstream=127.0.0.1:99999":       400,
	} {
		if rr := call(mux, "GET", "/api/v1/tools/caddy/routes?"+q, "", ""); rr.Code != want {
			t.Errorf("%s -> %d", q, rr.Code)
		}
	}
	before, _ := os.ReadFile(caddyfilePath)
	if string(before) != src {
		t.Fatal("the proxy configuration must never be written")
	}
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(caddyfilePath, link)
	if _, err := readFixedFile(link, 1<<20); err == nil {
		t.Fatal("a link must not be followed")
	}
}

// ---- storage ----

func TestWakeTracerUsesKernelCountersOnly(t *testing.T) {
	if st, ok := parseBlockStat(" 1284922     3125  1474145  3743616      562      612     1086    39835        0   128340  3783570        0        0        0        0       88      117\n"); !ok || st.ReadIOs != 1284922 || st.ReadSectors != 1474145 || st.WriteIOs != 562 || st.WriteSectors != 1086 {
		t.Fatalf("%+v", st)
	}
	if _, ok := parseBlockStat("1 2 x"); ok {
		t.Fatal("garbage accepted")
	}
	dir := t.TempDir()
	stat, mount, proc := filepath.Join(dir, "stat"), filepath.Join(dir, "mnt"), filepath.Join(dir, "proc")
	for _, pid := range []string{"101", "202"} {
		os.MkdirAll(filepath.Join(proc, pid, "fd"), 0700)
	}
	os.WriteFile(filepath.Join(proc, "101", "comm"), []byte("smbd\n"), 0600)
	os.WriteFile(filepath.Join(proc, "202", "comm"), []byte("dnsmasq\n"), 0600)
	os.Symlink(filepath.Join(mount, "影音", "a.mkv"), filepath.Join(proc, "101", "fd", "7"))
	os.Symlink("/tmp/log", filepath.Join(proc, "202", "fd", "3"))
	os.Symlink(mount+"-other/x", filepath.Join(proc, "202", "fd", "4"))
	w := &wakeTracer{statPath: stat, procRoot: proc, mount: mount}
	write := func(reads, writes int) {
		os.WriteFile(stat, []byte(fmt.Sprintf("%d 0 %d 0 %d 0 %d 0 0 0 0", reads, reads*8, writes, writes*8)), 0600)
	}
	now := time.Now()
	write(100, 10)
	if w.sample(now, "standby") != nil {
		t.Fatal("first sample is only a baseline")
	}
	if w.sample(now.Add(10*time.Second), "standby") != nil {
		t.Fatal("no I/O, no event")
	}
	write(140, 12)
	ev := w.sample(now.Add(20*time.Second), "standby")
	if ev == nil || ev.Reads != 40 || ev.Writes != 2 || ev.ReadKB != 160 || !reflect.DeepEqual(ev.Holders, []string{"smbd"}) {
		t.Fatalf("%+v", ev)
	}
	write(180, 12)
	if w.sample(now.Add(30*time.Second), "standby") != nil {
		t.Fatal("one spin-up is one event, even while the power state is stale")
	}
	if w.sample(now.Add(10*time.Minute), "standby") != nil {
		t.Fatal("quiet sample")
	}
	w.markOwn("目录空间扫描", time.Hour)
	write(181, 12)
	if ev := w.sample(now.Add(11*time.Minute), "standby"); ev == nil || ev.Internal != "目录空间扫描" {
		t.Fatalf("second wake after sleep: %+v", ev)
	}
	os.Remove(stat)
	if w.sample(now.Add(12*time.Minute), "unknown") != nil || w.havePrev {
		t.Fatal("a missing counter resets the baseline")
	}
	a, _, mux := toolAgent(t)
	a.life.site = &config.SiteConfig{EnableSharedStorage: true}
	a.toolbox().wake = wakeTracer{statPath: stat, procRoot: proc, mount: mount}
	a.cache.sataState = "standby"
	write(1, 1)
	(hwBridge{a}).sampleDiskWake()
	write(9, 1)
	(hwBridge{a}).sampleDiskWake()
	if ev := drainAudit(a); len(ev) != 1 || ev[0].Category != "disk" || ev[0].Fields["holders"] != "smbd" {
		t.Fatalf("%+v", ev)
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/wake", "", ""); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"reads":8`) {
		t.Fatal(rr.Body.String())
	}
}

func TestSmartSkipsSleepingDisk(t *testing.T) {
	installTestSite(t)
	_, fx, mux := toolAgent(t)
	power := " drive state is:  standby\n"
	fx.reply = func(_ context.Context, c toolCmd) ([]byte, error) {
		if c.Name == "hdparm" {
			return []byte("/dev/sda:\n" + power), nil
		}
		if strings.HasSuffix(c.Args[len(c.Args)-1], "nvme0") {
			return []byte("=== START OF SMART DATA SECTION ===\nSMART/Health Information (NVMe Log 0x02, NSID 0xffffffff)\nCritical Warning:                   0x00\nTemperature:                        42 Celsius\nData Units Read:                    7,514,297 [3.84 TB]\n\n"), nil
		}
		return []byte("ID# ATTRIBUTE_NAME          FLAG     VALUE WORST THRESH TYPE      UPDATED  WHEN_FAILED RAW_VALUE\n  5 Reallocated_Sector_Ct   0x0033   100   100   036    Pre-fail  Always       -       0\n194 Temperature_Celsius     0x0022   066   048   000    Old_age   Always       -       34 (0 14 0 0 0)\n\n"), fmt.Errorf("exit status 4")
	}
	rr := call(mux, "GET", "/api/v1/tools/storage/smart?disk=sata", "", "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"state":"standby"`) || fx.count() != 1 {
		t.Fatalf("a sleeping disk must only get the power check: %d calls, %s", fx.count(), rr.Body.String())
	}
	power = " drive state is:  active/idle\n"
	rr = call(mux, "GET", "/api/v1/tools/storage/smart?disk=sata", "", "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"raw":"34 (0 14 0 0 0)"`) || !strings.Contains(rr.Body.String(), `"name":"Reallocated Sector Ct"`) {
		t.Fatal(rr.Body.String())
	}
	last := fx.calls[len(fx.calls)-1]
	if last.Name != "smartctl" || !reflect.DeepEqual(last.Args, []string{"-n", "standby", "-A", "/dev/sda"}) || last.Class != "probe" || last.Timeout > 10*time.Second {
		t.Fatalf("%+v", last)
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/smart?disk=nvme", "", ""); !strings.Contains(rr.Body.String(), `"name":"Temperature","raw":"42 Celsius"`) {
		t.Fatal(rr.Body.String())
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/smart?disk=/dev/sdb", "", ""); rr.Code != 400 {
		t.Fatal(rr.Code)
	}
}

func TestUsageScanGuards(t *testing.T) {
	sata, nvme := testDrives(t)
	a, fx, mux := toolAgent(t)
	os.MkdirAll(filepath.Join(nvme, "media", "films"), 0700)
	os.WriteFile(filepath.Join(nvme, "media", "a.bin"), []byte("x"), 0600)
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(nvme, "escape"))
	real, _ := filepath.EvalSymlinks(nvme)
	fx.reply = func(_ context.Context, c toolCmd) ([]byte, error) {
		target := c.Args[len(c.Args)-1]
		return []byte(fmt.Sprintf("900\t%s/films\n4\t%s/a.bin\n7\t%s/films/deep\n904\t%s\n", target, target, target, target)), nil
	}
	rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"nvme","path":"/media"}`, "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"totalKb":904`) || !strings.Contains(rr.Body.String(), `{"name":"films","kb":900,"dir":true}`) || strings.Contains(rr.Body.String(), "deep") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	c := fx.calls[0]
	if c.Name != "du" || c.Class != "scan" || !reflect.DeepEqual(c.Args, []string{"-x", "-k", "-a", "-d", "1", "--", filepath.Join(real, "media")}) || c.Timeout != 60*time.Second {
		t.Fatalf("%+v", c)
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/usage?root=nvme&path=/media", "", ""); !strings.Contains(rr.Body.String(), `"cached":true`) {
		t.Fatal("result not cached: " + rr.Body.String())
	}
	if _, err := os.Stat(filepath.Join(a.life.cfg.DataDir, "usage-cache.json")); err != nil {
		t.Fatal("cache not kept across restarts")
	}
	for body, want := range map[string]int{
		`{"root":"nvme","path":"/../etc"}`:      400,
		`{"root":"nvme","path":"/escape"}`:      403,
		`{"root":"overlay","path":"/"}`:         400,
		`{"root":"nvme","path":"/missing"}`:     404,
		`{"root":"/etc","path":"/"}`:            400,
		`{"root":"sata","path":"/"}`:            428,
		`{"root":"nvme","path":"/media\u0000"}`: 400,
	} {
		if rr := call(mux, "POST", "/api/v1/tools/storage/usage", body, ""); rr.Code != want {
			t.Errorf("%s -> %d", body, rr.Code)
		}
	}
	if fx.count() != 1 {
		t.Fatalf("rejected requests reached du: %d", fx.count())
	}
	// The data disk: nothing runs and nothing is read without a matching confirmation.
	if rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"sata","path":"/"}`, agedToken(a, "storage.scan", "sata:/photos")); rr.Code != 428 || fx.count() != 1 {
		t.Fatal("token for another path accepted", rr.Code)
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/usage?root=sata&path=/", "", ""); !strings.Contains(rr.Body.String(), `"cached":false`) || fx.count() != 1 {
		t.Fatal(rr.Body.String())
	}
	rr = call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"sata","path":"/"}`, agedToken(a, "storage.scan", "sata:/"))
	realSata, _ := filepath.EvalSymlinks(sata)
	if rr.Code != 200 || fx.count() != 2 || fx.calls[1].Args[6] != realSata || fx.calls[1].Timeout != 180*time.Second {
		t.Fatal(rr.Code, rr.Body.String())
	}
	// One scan at a time, and a viewer who leaves stops it.
	started, release := make(chan struct{}), make(chan struct{})
	fx.reply = func(ctx context.Context, c toolCmd) ([]byte, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return nil, nil
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		req := httptest.NewRequest("POST", "/api/v1/tools/storage/usage", strings.NewReader(`{"root":"nvme","path":"/"}`)).WithContext(ctx)
		mux.ServeHTTP(httptest.NewRecorder(), req)
		close(done)
	}()
	<-started
	if rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"nvme","path":"/media"}`, ""); rr.Code != 429 {
		t.Fatal("second scan allowed", rr.Code)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("scan outlived its request")
	}
}

func TestSnapshotWhitelistAndRestoreRules(t *testing.T) {
	a, _, mux := toolAgent(t)
	cfg := t.TempDir()
	old := snapshotResources
	t.Cleanup(func() { snapshotResources = old })
	snapshotResources = []snapshotResource{
		{ID: "dhcp", Label: "DHCP", Path: filepath.Join(cfg, "dhcp"), Restore: true},
		{ID: "network", Label: "网络", Path: filepath.Join(cfg, "network"), Secret: true},
		{ID: "wireless", Label: "无线", Path: filepath.Join(cfg, "wireless"), Secret: true},
		{ID: "nikki", Label: "Nikki", Path: filepath.Join(cfg, "mixin.yaml"), Restore: true},
		{ID: "linked", Label: "链接", Path: filepath.Join(cfg, "linked")},
	}
	os.WriteFile(filepath.Join(cfg, "dhcp"), []byte("config host\n\toption name 'tv'\n\toption ip '192.0.2.20'\n"), 0600)
	os.WriteFile(filepath.Join(cfg, "network"), []byte("config interface 'wan'\n\toption proto 'pppoe'\n\toption username 'ad12345'\n\toption password 'pppoe-secret'\n"), 0600)
	os.WriteFile(filepath.Join(cfg, "wireless"), []byte("config wifi-iface\n\toption ssid 'home'\n\toption key 'wifi-secret'\n"), 0600)
	os.WriteFile(filepath.Join(cfg, "mixin.yaml"), []byte("secret: api-secret\nmode: rule\nproxies:\n  - {name: a, password: node-secret, port: 1}\n"), 0600)
	os.WriteFile(filepath.Join(cfg, "passwd"), []byte("root:x"), 0600)
	os.Symlink(filepath.Join(cfg, "passwd"), filepath.Join(cfg, "linked"))

	rr := call(mux, "POST", "/api/v1/tools/snapshots", `{"note":"升级前"}`, "")
	var made struct{ Snapshot configSnapshot }
	json.Unmarshal(rr.Body.Bytes(), &made)
	id := made.Snapshot.ID
	if rr.Code != 200 || !snapshotID.MatchString(id) || len(made.Snapshot.Files) != 4 {
		t.Fatal(rr.Code, rr.Body.String())
	}
	dir := (opsBridge{a}).snapshotDir()
	stored, _ := os.ReadFile(filepath.Join(dir, id+".json"))
	var raw configSnapshot
	json.Unmarshal(stored, &raw)
	for _, f := range raw.Files {
		if f.ID == "linked" {
			t.Fatal("a linked configuration file was read")
		}
		if (f.ID == "network" || f.ID == "wireless") && (bytes.Contains(f.Data, []byte("secret")) || bytes.Contains(f.Data, []byte("ad12345"))) {
			t.Fatalf("credentials stored for %s: %s", f.ID, f.Data)
		}
	}
	if st, _ := os.Stat(filepath.Join(dir, id+".json")); st.Mode().Perm() != 0600 {
		t.Fatal(st.Mode())
	}
	list := call(mux, "GET", "/api/v1/tools/snapshots", "", "")
	if strings.Contains(list.Body.String(), `"data"`) || strings.Contains(list.Body.String(), cfg) || !strings.Contains(list.Body.String(), "升级前") {
		t.Fatal("listing exposes content or paths: " + list.Body.String())
	}

	os.WriteFile(filepath.Join(cfg, "dhcp"), []byte("config host\n\toption name 'tv'\n\toption ip '192.0.2.99'\n"), 0600)
	os.WriteFile(filepath.Join(cfg, "mixin.yaml"), []byte("secret: rotated\nmode: global\nproxies:\n  - {name: a, password: other, port: 1}\n"), 0600)
	diff := call(mux, "GET", "/api/v1/tools/snapshots?id="+id+"&resource=dhcp", "", "")
	if !strings.Contains(diff.Body.String(), `{"op":"-","text":"\toption ip '192.0.2.20'"}`) || !strings.Contains(diff.Body.String(), `{"op":"+","text":"\toption ip '192.0.2.99'"}`) {
		t.Fatal(diff.Body.String())
	}
	nikki := call(mux, "GET", "/api/v1/tools/snapshots?id="+id+"&resource=nikki", "", "").Body.String()
	if strings.Contains(nikki, "api-secret") || strings.Contains(nikki, "rotated") || strings.Contains(nikki, "node-secret") || !strings.Contains(nikki, "mode: global") {
		t.Fatal("diff exposes credentials: " + nikki)
	}

	post := func(body, token string) int {
		return call(mux, "POST", "/api/v1/system/config-restore", body, token).Code
	}
	for _, res := range []string{"network", "wireless"} {
		if code := post(fmt.Sprintf(`{"id":"%s","resource":"%s"}`, id, res), agedToken(a, "snapshot.restore", id+":"+res)); code != 403 {
			t.Fatalf("%s restore -> %d", res, code)
		}
	}
	for body, want := range map[string]int{
		fmt.Sprintf(`{"id":"%s","resource":"/etc/passwd"}`, id):      400,
		fmt.Sprintf(`{"id":"%s","resource":"../dhcp"}`, id):          400,
		`{"id":"../../etc/passwd","resource":"dhcp"}`:                400,
		fmt.Sprintf(`{"id":"%s","resource":"dhcp"}`, id):             428,
		`{"id":"20260101-000000-abcdef","resource":"dhcp"}`:          428,
		fmt.Sprintf(`{"id":"%s","resource":"dhcp","path":"/x"}`, id): 400,
	} {
		if code := post(body, ""); code != want {
			t.Errorf("%s -> %d", body, code)
		}
	}
	if code := post(`{"id":"20260101-000000-abcdef","resource":"dhcp"}`, agedToken(a, "snapshot.restore", "20260101-000000-abcdef:dhcp")); code != 404 {
		t.Fatal("missing snapshot", code)
	}
	// Off the router there is no guardian: a confirmed restore must stop at SafeOps, never write directly.
	if code := post(fmt.Sprintf(`{"id":"%s","resource":"dhcp"}`, id), agedToken(a, "snapshot.restore", id+":dhcp")); code != 503 {
		t.Fatal("restore bypassed the SafeOps transaction", code)
	}
	if b, _ := os.ReadFile(filepath.Join(cfg, "dhcp")); !strings.Contains(string(b), "192.0.2.99") {
		t.Fatal("configuration written outside a transaction")
	}

	// A record swapped for a link, or a linked snapshot directory, is refused.
	evil := "20260102-000000-abcdef"
	os.Symlink(filepath.Join(cfg, "passwd"), filepath.Join(dir, evil+".json"))
	if _, err := readSnapshot(dir, evil); err == nil {
		t.Fatal("linked snapshot followed")
	}
	if rr := call(mux, "GET", "/api/v1/tools/snapshots?id="+evil+"&resource=dhcp", "", ""); rr.Code != 404 {
		t.Fatal(rr.Code)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	os.Symlink(dir, alias)
	if _, err := readSnapshot(alias, id); err == nil {
		t.Fatal("linked snapshot directory followed")
	}
	_, nvme := testDrives(t)
	root := driveFileRoot{ID: "nvme"}
	if !drive.PrivateWANHistory(toDriveRoot(root), nvme, filepath.Join(nvme, "apps", "hl-home", snapshotDirName, id+".json")) || !drive.PrivateWANHistory(toDriveRoot(root), nvme, filepath.Join(nvme, "apps", "hl-home", "audit")) {
		t.Fatal("snapshots and the audit trail must stay out of the file browser")
	}
	for i := 0; i < snapshotKeep+3; i++ {
		if _, err := (opsBridge{a}).createSnapshot(""); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(listSnapshots(dir)); n != snapshotKeep {
		t.Fatalf("kept %d snapshots", n)
	}
}

func TestRedactAndDiff(t *testing.T) {
	in := "option ipaddr '192.0.2.1'\n\toption password 'p w'\n\tlist dns_key \"k\"\n\toption mapping 'x'\n\toption ping_host '1.1.1.1'\nsecret: \"s\"\nexternal-controller: 0.0.0.0:9090\n"
	out := string(redactConfig([]byte(in)))
	for _, leak := range []string{"p w", `"k"`, `"s"`} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %s", leak, out)
		}
	}
	for _, keep := range []string{"192.0.2.1", "option mapping 'x'", "option ping_host '1.1.1.1'", "0.0.0.0:9090"} {
		if !strings.Contains(out, keep) {
			t.Fatalf("over-redacted %q in %s", keep, out)
		}
	}
	if d := diffLines([]byte("a\nb\nc\n"), []byte("a\nb\nc\n")); len(d) != 0 {
		t.Fatal(d)
	}
	var big1, big2 strings.Builder
	for i := 0; i < 3000; i++ {
		fmt.Fprintf(&big1, "line %d\n", i)
		fmt.Fprintf(&big2, "row %d\n", i)
	}
	if d := diffLines([]byte(big1.String()), []byte(big2.String())); len(d) > 2002 {
		t.Fatalf("diff unbounded: %d", len(d))
	}
	d := diffLines([]byte("1\n2\n3\n4\n5\n6\n7\n8\n9\n"), []byte("1\n2\n3\n4\nfive\n6\n7\n8\n9\nten\n"))
	var ops string
	for _, l := range d {
		ops += l.Op
	}
	if ops != "@   -+    +" {
		t.Fatalf("%q %+v", ops, d)
	}
}

// ---- troubleshooting ----

const conntrackFixture = `ipv6     10 tcp      6 59 TIME_WAIT src=2001:0db8:0eef:d600:0000:0000:0000:0001 dst=2001:0db8:0002:16c8:0000:0000:0000:0002 sport=53198 dport=443 packets=93 bytes=173257 src=2001:0db8:0002:16c8:0000:0000:0000:0002 dst=2001:0db8:0eef:d600:0000:0000:0000:0001 sport=443 dport=53198 packets=106 bytes=17930 [ASSURED] mark=0 zone=0 use=2
ipv4     2 udp      17 55 src=192.0.2.119 dst=192.0.2.1 sport=60036 dport=5351 packets=2 bytes=82 [UNREPLIED] src=192.0.2.1 dst=192.0.2.119 sport=5351 dport=60036 packets=0 bytes=0 mark=0 zone=0 use=2
ipv4     2 tcp      6 7430 ESTABLISHED src=192.0.2.50 dst=192.0.2.1 sport=51000 dport=445 packets=900 bytes=120000 src=192.0.2.1 dst=192.0.2.50 sport=445 dport=51000 packets=800 bytes=9000000 [ASSURED] mark=0 zone=0 use=2
ipv4     2 tcp      6 7431 ESTABLISHED src=192.0.2.50 dst=192.0.2.1 sport=51001 dport=445 packets=1 bytes=100 src=192.0.2.1 dst=192.0.2.50 sport=445 dport=51001 packets=1 bytes=200 [ASSURED] mark=0 zone=0 use=2
ipv4     2 tcp      6 100 ESTABLISHED src=192.0.2.60 dst=1.2.3.4 sport=40000 dport=443 packets=5 bytes=500 src=1.2.3.4 dst=100.80.1.2 sport=443 dport=40000 packets=4 bytes=400 [ASSURED] mark=129 zone=0 use=2
ipv4     2 tcp      6 100 ESTABLISHED src=192.0.2.61 dst=9.9.9.9 sport=40001 dport=445 packets=5 bytes=500 src=9.9.9.9 dst=100.80.1.2 sport=445 dport=40001 packets=4 bytes=400 [ASSURED] mark=0 zone=0 use=2
garbage line
`

func TestConntrackTableAndSambaSessions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ct")
	os.WriteFile(path, []byte(conntrackFixture), 0600)
	oldPath, oldLocal := conntrackPathForTools, localAddrsForTools
	t.Cleanup(func() { conntrackPathForTools, localAddrsForTools = oldPath, oldLocal })
	conntrackPathForTools = path
	localAddrsForTools = func() map[string]bool { return map[string]bool{"192.0.2.1": true} }
	a, _, mux := toolAgent(t)
	a.life.site = &config.SiteConfig{EnableSharedStorage: true}
	a.clients.ipToName["192.0.2.50"] = "Room-B Host"
	get := func(q string) map[string]any {
		rr := call(mux, "GET", "/api/v1/tools/conntrack?"+q, "", "")
		var out map[string]any
		if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &out) != nil {
			t.Fatal(q, rr.Code, rr.Body.String())
		}
		return out
	}
	all := get("size=2")
	if all["total"].(float64) != 7 || all["matched"].(float64) != 7 || len(all["rows"].([]any)) != 2 {
		t.Fatalf("%v", all)
	}
	first := all["rows"].([]any)[0].(map[string]any)
	if first["src"] != "2001:db8:eef:d600::1" || first["state"] != "TIME_WAIT" || first["dport"].(float64) != 443 || first["inBytes"].(float64) != 17930 {
		t.Fatalf("%v", first)
	}
	if p := get("size=2&page=1&proto=tcp&state=ESTABLISHED"); p["matched"].(float64) != 4 || p["rows"].([]any)[0].(map[string]any)["replyDst"] != "100.80.1.2" {
		t.Fatalf("%v", p)
	}
	if p := get("q=2001:db8"); p["matched"].(float64) != 1 {
		t.Fatalf("short form IPv6 search: %v", p)
	}
	if p := get("q=192.0.2.50"); p["matched"].(float64) != 2 || p["rows"].([]any)[0].(map[string]any)["srcName"] != "Room-B Host" {
		t.Fatalf("%v", p)
	}
	if rr := call(mux, "GET", "/api/v1/tools/conntrack?page=-1", "", ""); rr.Code != 400 {
		t.Fatal(rr.Code)
	}
	rr := call(mux, "GET", "/api/v1/tools/storage/samba", "", "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `{"ip":"192.0.2.50","name":"Room-B Host","conns":2,"inBytes":120100,"outBytes":9000200,"ttl":7431}`) || strings.Contains(rr.Body.String(), "192.0.2.61") {
		t.Fatal(rr.Body.String())
	}
	a.toolbox().conntrackSlot <- struct{}{}
	if rr := call(mux, "GET", "/api/v1/tools/conntrack", "", ""); rr.Code != 429 {
		t.Fatal("concurrent table scan allowed", rr.Code)
	}
}

func TestCaptureIsTemplateOnly(t *testing.T) {
	a, fx, mux := toolAgent(t)
	// handleCapture enforces ip.IsPrivate() (RFC1918); use a synthetic 10.255.0.x address.
	a.clients.ipToMac["10.255.0.50"] = "02:00:00:00:01:FF"
	wanDevice := captureWanDevice
	captureWanDevice = func() string { return "pppoe-wan" }
	t.Cleanup(func() { captureWanDevice = wanDevice })
	pcap := append([]byte{0xd4, 0xc3, 0xb2, 0xa1}, make([]byte, 60)...)
	fx.reply = func(context.Context, toolCmd) ([]byte, error) { return pcap, nil }
	post := func(body, token string) *httptest.ResponseRecorder {
		return call(mux, "POST", "/api/v1/tools/capture", body, token)
	}
	for body, want := range map[string]int{
		`{"template":"any"}`: 400,
		`{"template":"wan","iface":"eth0","filter":"port 22","out":"/x"}`: 400,
		`{"template":"wan","ip":"10.255.0.50"}`:                           400,
		`{"template":"device","ip":"10.255.0.77"}`:                        400,
		`{"template":"device","ip":"8.8.8.8"}`:                            400,
		`{"template":"device","ip":"10.255.0.50; rm -rf /"}`:              400,
		`{"template":"device","ip":"10.255.0.50"}`:                        428,
		`{"template":"-w /etc/passwd"}`:                                   400,
	} {
		if rr := post(body, ""); rr.Code != want {
			t.Errorf("%s -> %d", body, rr.Code)
		}
	}
	if fx.count() != 0 {
		t.Fatal("tcpdump started without a confirmed template")
	}
	if rr := post(`{"template":"device","ip":"10.255.0.50"}`, agedToken(a, "capture.start", "wan")); rr.Code != 428 {
		t.Fatal("token for another template accepted")
	}
	rr := post(`{"template":"device","ip":"10.255.0.50"}`, agedToken(a, "capture.start", "device:10.255.0.50"))
	var res struct {
		ID    string
		Bytes int
	}
	json.Unmarshal(rr.Body.Bytes(), &res)
	if rr.Code != 200 || res.Bytes != len(pcap) {
		t.Fatal(rr.Code, rr.Body.String())
	}
	c := fx.calls[0]
	want := []string{"-i", "br-lan", "-n", "-U", "-c", "5000", "-s", "256", "-Z", "nobody", "-w", "-", "host", "10.255.0.50"}
	if c.Name != "tcpdump" || c.Class != "capture" || !reflect.DeepEqual(c.Args, want) || c.Timeout != 30*time.Second || c.MaxOut != captureMaxBytes {
		t.Fatalf("%+v", c)
	}
	for _, tpl := range captureTemplates {
		args := captureArgs(tpl, netip.MustParseAddr("10.255.0.50"))
		if got := strings.Join(args[:12], " "); got != "-i "+tpl.Iface+" -n -U -c 5000 -s 256 -Z nobody -w -" {
			t.Fatalf("%s: %s", tpl.ID, got)
		}
		for _, arg := range args[12:] {
			if strings.HasPrefix(arg, "-") || strings.ContainsAny(arg, ";|&$`/") {
				t.Fatalf("%s: unsafe filter token %q", tpl.ID, arg)
			}
		}
	}
	dl := call(mux, "GET", "/api/v1/tools/capture?id="+res.ID, "", "")
	if dl.Code != 200 || !bytes.Equal(dl.Body.Bytes(), pcap) || !strings.Contains(dl.Header().Get("Content-Disposition"), ".pcap") {
		t.Fatal(dl.Code)
	}
	if again := call(mux, "GET", "/api/v1/tools/capture?id="+res.ID, "", ""); again.Code != http.StatusGone {
		t.Fatal("capture must be destroyed after one download", again.Code)
	}
	if a.toolbox().capture.data != nil {
		t.Fatal("capture kept in memory after download")
	}
	// A quiet link ends at the time limit with whatever was captured; junk output is not offered.
	fx.reply = func(context.Context, toolCmd) ([]byte, error) { return pcap, errToolTimeout }
	if rr := post(`{"template":"wan"}`, agedToken(a, "capture.start", "wan")); rr.Code != 200 || !strings.Contains(rr.Body.String(), `"timedOut":true`) {
		t.Fatal(rr.Code, rr.Body.String())
	}
	fx.reply = func(context.Context, toolCmd) ([]byte, error) {
		return []byte("tcpdump: permission denied, more text"), nil
	}
	if rr := post(`{"template":"wan"}`, agedToken(a, "capture.start", "wan")); rr.Code != 502 {
		t.Fatal(rr.Code)
	}
	// One capture at a time; an abandoned request keeps nothing.
	a.toolbox().captureSlot <- struct{}{}
	if rr := post(`{"template":"wan"}`, agedToken(a, "capture.start", "wan")); rr.Code != 429 {
		t.Fatal("concurrent capture allowed", rr.Code)
	}
	<-a.toolbox().captureSlot
	old := a.toolbox().capture.id
	ctx, cancel := context.WithCancel(context.Background())
	fx.reply = func(context.Context, toolCmd) ([]byte, error) { cancel(); return pcap, nil }
	req := httptest.NewRequest("POST", "/api/v1/tools/capture", strings.NewReader(`{"template":"wan"}`)).WithContext(ctx)
	req.Header.Set("X-HL-Confirm", agedToken(a, "capture.start", "wan"))
	mux.ServeHTTP(httptest.NewRecorder(), req)
	if a.toolbox().capture.id != old {
		t.Fatal("capture stored for a viewer who left")
	}
	c2 := &captureStore{}
	id := c2.put("x.pcap", pcap)
	c2.timer.Reset(time.Millisecond)
	time.Sleep(30 * time.Millisecond)
	if _, _, ok := c2.take(id); ok {
		t.Fatal("capture not cleaned up after its time limit")
	}
	var audited int
	for _, e := range drainAudit(a) {
		if strings.HasPrefix(e.Summary, "网关抓包") && e.Level == "warn" {
			audited++
		}
	}
	if audited != 4 {
		t.Fatalf("captures audited: %d", audited)
	}
}

func TestTracerouteAndMDNS(t *testing.T) {
	_, fx, mux := toolAgent(t)
	fx.reply = func(_ context.Context, c toolCmd) ([]byte, error) {
		if c.Name == "traceroute" {
			for _, l := range []string{"traceroute to 1.1.1.1 (1.1.1.1), 24 hops max, 46 byte packets", " 1  100.80.0.1  2.105 ms", " 2  *", " 3  1.1.1.1  8.2 ms"} {
				c.OnLine(l)
			}
			return nil, nil
		}
		return []byte("+;br-lan;IPv4;Living\\032Room\\032TV;_airplay._tcp;local\n=;br-lan;IPv4;Living\\032Room\\032TV;_airplay._tcp;local;tv.local;192.0.2.20;7000;\"deviceid=AA:BB\" \"pk=secretkey\"\n=;br-lan;IPv6;Living\\032Room\\032TV;_airplay._tcp;local;tv.local;fe80::1;7000;\"deviceid=AA:BB\"\n"), nil
	}
	rr := call(mux, "GET", "/api/v1/tools/traceroute/stream?target=1.1.1.1", "", "")
	body := rr.Body.String()
	if rr.Code != 200 || strings.Count(body, `"hop"`) != 3 || !strings.Contains(body, `"scope":"cgnat"`) || !strings.Contains(body, `{"ttl":2,"lost":true}`) || !strings.Contains(body, `"end":"done"`) {
		t.Fatal(rr.Code, body)
	}
	c := fx.calls[0]
	if !reflect.DeepEqual(c.Args, []string{"-4", "-n", "-q", "1", "-w", "1", "-m", "24", "1.1.1.1"}) || c.Class != "probe" || c.Timeout > 35*time.Second {
		t.Fatalf("%+v", c)
	}
	for _, bad := range []string{"-i", "a b", "x;reboot", "$(id)", "", strings.Repeat("a", 300), "host/../x"} {
		if rr := call(mux, "GET", "/api/v1/tools/traceroute/stream?target="+strings.ReplaceAll(bad, " ", "%20"), "", ""); rr.Code != 400 {
			t.Errorf("target %q -> %d", bad, rr.Code)
		}
	}
	if fx.count() != 1 {
		t.Fatal("invalid target reached traceroute")
	}
	rr = call(mux, "GET", "/api/v1/tools/mdns", "", "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"name":"Living Room TV"`) || !strings.Contains(rr.Body.String(), `"addrs":["192.0.2.20","fe80::1"]`) ||
		strings.Contains(rr.Body.String(), "secretkey") || strings.Contains(rr.Body.String(), "AA:BB") {
		t.Fatal(rr.Body.String())
	}
	if c := fx.calls[1]; c.Name != "avahi-browse" || !reflect.DeepEqual(c.Args, mdnsArgs) {
		t.Fatalf("%+v", c)
	}
}

func TestToolCommandIsBounded(t *testing.T) {
	if _, err := os.Stat("/bin/sleep"); err != nil {
		t.Skip("no sleep binary")
	}
	start := time.Now()
	_, err := runToolCmd(context.Background(), toolCmd{Class: "probe", Name: "/bin/sleep", Args: []string{"20"}, Timeout: 150 * time.Millisecond, MaxOut: 16})
	if err != errToolTimeout || time.Since(start) > 3*time.Second {
		t.Fatal(err, time.Since(start))
	}
	start = time.Now()
	out, err := runToolCmd(context.Background(), toolCmd{Class: "probe", Name: "/bin/sh", Args: []string{"-c", "while :; do echo aaaaaaaaaaaaaaaa; done"}, Timeout: 10 * time.Second, MaxOut: 4096})
	if err != errToolOverflow || len(out) > 4096 || time.Since(start) > 3*time.Second {
		t.Fatal(err, len(out), time.Since(start))
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(100 * time.Millisecond); cancel() }()
	start = time.Now()
	if _, err := runToolCmd(ctx, toolCmd{Class: "probe", Name: "/bin/sleep", Args: []string{"20"}, Timeout: 10 * time.Second, MaxOut: 16}); err == nil || time.Since(start) > 3*time.Second {
		t.Fatal("cancelled request left its process running", err)
	}
	var lines []string
	if _, err := runToolCmd(context.Background(), toolCmd{Class: "probe", Name: "/bin/sh", Args: []string{"-c", "echo one; echo two"}, Timeout: 5 * time.Second, MaxOut: 64, OnLine: func(s string) { lines = append(lines, s) }}); err != nil || !reflect.DeepEqual(lines, []string{"one", "two"}) {
		t.Fatal(err, lines)
	}
	if _, err := runToolCmd(context.Background(), toolCmd{Name: "/bin/sleep", Timeout: time.Hour, MaxOut: 1}); err == nil {
		t.Fatal("unbounded timeout accepted")
	}
}
