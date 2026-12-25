package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"homelab-agent/internal/config"
	"homelab-agent/internal/safeops"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Regression tests for the v5 review of the deep tools, SQM and the audit trail.

// ---- 1. docker history ----

func TestDockerHistoryReadIsSafeWhileSampling(t *testing.T) {
	h := &dockerHistory{}
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, cstZone)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := uint64(0); i < 3000; i++ {
			h.observe(t0.Add(time.Duration(i)*time.Millisecond), map[string]dockerStatSample{
				"id1": {Name: "openlist", Sampled: true, CPUPct: 1, MemMB: 10, HasNet: true, NetRx: i * 100, NetTx: i * 50},
			})
		}
	}()
	for r := 0; r < 4; r++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 400; i++ {
				// What the handler does: copy under the lock, encode after it.
				if _, err := json.Marshal(map[string]any{"points": h.points("openlist")}); err != nil {
					t.Error(err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
	// The copies handed out share nothing with the bucket still being filled.
	a, b := h.points("openlist"), h.points("openlist")
	if n := len(a); n == 0 || a[n-1].Rx == nil || a[n-1].Rx == b[n-1].Rx || a[n-1].Tx == b[n-1].Tx {
		t.Fatal("points must be deep copies")
	}
}

func TestDockerHistoryTrafficNeedsAContinuousBaseline(t *testing.T) {
	h := &dockerHistory{}
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, cstZone)
	net := func(id string, rx uint64) map[string]dockerStatSample {
		return map[string]dockerStatSample{id: {Name: "openlist", Sampled: true, HasNet: true, NetRx: rx, NetTx: rx}}
	}
	last := func() dockerHistPoint { p := h.points("openlist"); return p[len(p)-1] }
	h.observe(t0, net("aaa", 1000))
	if p := last(); p.Rx != nil || p.Tx != nil {
		t.Fatalf("a first reading has no difference to show: %+v", p)
	}
	if b, _ := json.Marshal(last()); strings.Contains(string(b), `"rx"`) {
		t.Fatalf("no difference must be absent, not zero: %s", b)
	}
	h.observe(t0.Add(time.Minute), net("aaa", 3000))
	if p := last(); p.Rx == nil || *p.Rx != 2000 {
		t.Fatalf("%+v", p)
	}
	// Recreated under the same name: another container, another baseline,
	// even though its counters happen to be higher.
	h.observe(t0.Add(dockerHistBucket), net("bbb", 9000))
	if p := last(); p.Rx != nil {
		t.Fatalf("a new container ID must rebuild the baseline: %+v", *p.Rx)
	}
	h.observe(t0.Add(dockerHistBucket+time.Minute), net("bbb", 9030))
	if p := last(); p.Rx == nil || *p.Rx != 30 {
		t.Fatalf("%+v", p)
	}
	// Counters started over.
	h.observe(t0.Add(2*dockerHistBucket), net("bbb", 10))
	if p := last(); p.Rx != nil {
		t.Fatal("a counter reset is not zero traffic")
	}
	// Sampling stopped for a while: the difference belongs to no single bucket.
	h.observe(t0.Add(8*dockerHistBucket), net("bbb", 500000))
	if p := last(); p.Rx != nil {
		t.Fatal("a gap in sampling must not be folded into one bucket")
	}
	h.observe(t0.Add(8*dockerHistBucket+time.Minute), net("bbb", 500400))
	if p := last(); p.Rx == nil || *p.Rx != 400 {
		t.Fatalf("%+v", p)
	}
}

// ---- 2. SQM ----

func TestSQMNeverAdoptsAnotherInterfacesQueue(t *testing.T) {
	lan := "sqm.lan=queue\nsqm.lan.enabled='1'\nsqm.lan.interface='br-lan'\nsqm.lan.download='100000'\nsqm.lan.upload='100000'\n"
	st := parseSQMMode(lan, "pppoe-wan")
	if st.Section != "" || st.Mode != sqmOff || st.Conflict != "" || !st.OtherEnabled || st.DownKbps != 0 || st.Iface != "pppoe-wan" {
		t.Fatalf("the first queue was taken for the WAN queue: %+v", st)
	}
	// Turning the WAN queue off must not stop the service the LAN queue needs.
	old, next := sqmServicePlan(st, sqmOff, true)
	if !old.Active || !next.Active || !next.Boot {
		t.Fatalf("other queue would be stopped: %+v %+v", old, next)
	}
	if _, next = sqmServicePlan(st, sqmOff, false); !next.Active || next.Boot {
		t.Fatalf("boot flag of a service HomeLab does not own was changed: %+v", next)
	}
	// With only the WAN queue the old behaviour stays.
	only := parseSQMMode(strings.Replace(sqmShowOff, "enabled='0'", "enabled='1'", 1), "pppoe-wan")
	if only.Section != "eth1" || only.OtherEnabled {
		t.Fatalf("%+v", only)
	}
	if old, next = sqmServicePlan(only, sqmOff, true); !old.Active || next.Active || next.Boot {
		t.Fatalf("%+v %+v", old, next)
	}
	if _, next = sqmServicePlan(parseSQMMode(sqmShowOff, "pppoe-wan"), sqmUpload, false); !next.Active || !next.Boot {
		t.Fatalf("%+v", next)
	}
	// Both queues present: the WAN one is picked by its interface, wherever it sits.
	both := parseSQMMode(lan+sqmShowOff, "pppoe-wan")
	if both.Section != "eth1" || both.Mode != sqmOff || !both.OtherEnabled || both.UpKbps != 45000 {
		t.Fatalf("%+v", both)
	}
	// Two queues on the WAN device: no guess, no write.
	dup := strings.ReplaceAll(sqmShowOff, "sqm.eth1", "sqm.second")
	if st = parseSQMMode(sqmShowOff+dup, "pppoe-wan"); st.Section != "" || st.Conflict == "" {
		t.Fatalf("ambiguous queues accepted: %+v", st)
	}
	// A name alone cannot prove ownership of an old queue.
	own := strings.ReplaceAll(sqmShowOff, "sqm.eth1", "sqm."+sqmManagedSection)
	if st = parseSQMMode(lan+own, "eth9"); st.Conflict == "" || st.Section != "" {
		t.Fatalf("adopted another interface by section name: %+v", st)
	}
	own += "sqm.homelab_wan.homelab_managed='1'\n"
	if st = parseSQMMode(lan+own, "eth9"); st.Section != sqmManagedSection || st.Conflict != "" || st.UpKbps != 45000 {
		t.Fatalf("%+v", st)
	}
	// An undetected WAN device matches nothing, in particular not a queue without an interface.
	if st = parseSQMMode("sqm.x=queue\nsqm.x.enabled='1'\n", ""); st.Section != "" {
		t.Fatalf("%+v", st)
	}
	ops, err := sqmOps(sqmManagedSection, "pppoe-wan", sqmUpload, 0, 45000)
	if err != nil || ops[0][1] != "sqm.homelab_wan=queue" || ops[1][1] != "sqm.homelab_wan.interface=pppoe-wan" {
		t.Fatal(err, ops)
	}
}

// ---- 4. SafeOps recovery ----

func TestSafeopsRecoveryIsReportedAsItWent(t *testing.T) {
	for _, c := range []struct {
		err         error
		state, text string
	}{
		{nil, "restored", "已还原"},
		{safeops.ErrManual, "manual", "需人工检查"},
		{safeops.ErrDrift, "drift", "需人工检查"},
		{safeops.ErrBusy, "retrying", "等待重试"},
		{fmt.Errorf("restore sqm: %w", errors.New("exit status 1")), "failed", "还原失败"},
	} {
		if state, text, _ := safeopsRecovery(c.err); state != c.state || !strings.Contains(text, c.text) {
			t.Errorf("%v -> %s %s", c.err, state, text)
		}
	}
	a, _, _ := toolAgent(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "sqm")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	elapsed := time.Minute
	store := &safeops.Store{Dir: dir, Config: map[string]string{"sqm": path}, Boot: "fixture",
		Elapsed: func() time.Duration { return elapsed },
		Restore: func(safeops.Service) error { return errors.New("reload failed") },
	}
	id, err := store.Apply(safeops.Service{Name: "sqm"}, []byte("old"), []byte("new"))
	if err != nil {
		t.Fatal(err)
	}
	text, level, restored := (auditRoutes{a}).recoverConfig(store, id, "sqm", "变更未通过校验")
	ev := drainAudit(a)
	if restored || level != "critical" || len(ev) != 1 || ev[0].Fields["state"] != "retrying" || strings.Contains(ev[0].Summary, "已还原") || !strings.Contains(text, "等待重试") {
		t.Fatalf("%s %+v", text, ev)
	}
	if a.toolbox().safeops.settled == id || !store.HasPending() {
		t.Fatal("a failed recovery was marked settled")
	}
	if _, _, ok := (auditRoutes{a}).recoverConfig(store, id, "sqm", "再次还原"); ok {
		t.Fatal("reported success during retry delay")
	}
	elapsed += time.Minute
	store.Restore = func(safeops.Service) error { return nil }
	if _, _, ok := (auditRoutes{a}).recoverConfig(store, id, "sqm", "重试"); !ok || a.toolbox().safeops.settled != id || store.HasPending() {
		t.Fatal("a successful recovery must settle")
	}
}

func TestAuditWrapperTakesTheHandlersOwnOutcome(t *testing.T) {
	a := &Agent{}
	h := (auditRoutes{a}).auditWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("case") {
		case "rolledback":
			// Detached contexts keep the note, as the real handlers use them.
			setAuditOutcome(context.WithoutCancel(r.Context()), "未通过校验，已还原", "")
			http.Error(w, "服务校验失败，已还原", http.StatusServiceUnavailable)
		case "stuck":
			setAuditOutcome(r.Context(), "未通过校验，还原失败，待重试或人工检查", "critical")
			http.Error(w, "x", http.StatusServiceUnavailable)
		default:
			http.Error(w, "refused", http.StatusConflict)
		}
	}))
	for _, c := range []string{"rolledback", "stuck", "refused"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/v1/system/config-restore?case="+c, nil))
	}
	setAuditOutcome(context.Background(), "无处可记", "warn") // outside an audited request: a no-op
	ev := drainAudit(a)
	if len(ev) != 3 || ev[0].Summary != "配置还原点还原未通过校验，已还原" || ev[0].Level != "warn" ||
		ev[1].Summary != "配置还原点还原未通过校验，还原失败，待重试或人工检查" || ev[1].Level != "critical" ||
		ev[2].Summary != "配置还原点还原未执行" {
		t.Fatalf("%+v", ev)
	}
}

// ---- 5. UPnP ----

func TestUPnPRevokeLeavesNoHalfState(t *testing.T) {
	const path = "/var/run/miniupnpd.leases"
	const leases = "TCP:51413:192.0.2.40:51413:0:Transmission\nUDP:51413:192.0.2.40:51413:0:Transmission\n"
	files := map[string]string{path: leases}
	version, restartErr, writeErr := 1, error(nil), error(nil)
	writes := 0
	var afterRestart func()
	d := upnpDeps{
		uci:  func(string) string { return "" },
		read: func(p string) ([]byte, error) { return []byte(files[p]), nil },
		write: func(p string, b []byte) error {
			if writeErr != nil && writes > 0 {
				return writeErr
			}
			writes++
			files[p] = string(b)
			return nil
		},
		restart: func(context.Context) error {
			if afterRestart != nil {
				afterRestart()
			}
			return restartErr
		},
		version: func(string) (string, error) { return fmt.Sprint(version), nil },
	}
	a := &Agent{}
	revoke := func() (int, string) {
		h := (auditRoutes{a}).auditWrites(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// The route detaches the context the same way.
			if err := d.revoke(context.WithoutCancel(r.Context()), "TCP", 51413); err != nil {
				http.Error(w, err.Error(), http.StatusConflict)
			}
		}))
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("POST", "/api/v1/control/upnp/revoke", nil))
		ev := drainAudit(a)
		return rr.Code, ev[len(ev)-1].Summary
	}
	// The service did not restart: the file is put back and the trail does not say "not carried out".
	restartErr = errors.New("exit status 1")
	code, summary := revoke()
	if code != 409 || files[path] != leases || summary != "撤销 UPnP 映射失败，租约文件已还原，服务状态待核对" {
		t.Fatalf("%d %q\n%s", code, summary, files[path])
	}
	// A failed restart can still publish a new lease. Don't clobber it.
	const newer = "UDP:9999:192.0.2.20:9999:0:new\n"
	afterRestart = func() { files[path] += newer }
	if code, summary = revoke(); code != 409 || !strings.HasSuffix(files[path], newer) || !strings.Contains(summary, "未覆盖") {
		t.Fatalf("%d %q %q", code, summary, files[path])
	}
	files[path], afterRestart = leases, nil
	// Neither the restart nor putting the file back worked.
	writes, writeErr = 0, errors.New("read-only")
	if code, summary = revoke(); code != 409 || !strings.HasPrefix(summary, "撤销 UPnP 映射部分失败") {
		t.Fatalf("%d %q", code, summary)
	}
	files[path], writeErr, restartErr = leases, nil, nil
	// miniupnpd wrote a lease between the read and the write: nothing is overwritten.
	d.read = func(p string) ([]byte, error) { version++; return []byte(files[p]), nil }
	writes = 0
	if code, summary = revoke(); code != 409 || writes != 0 || files[path] != leases || summary != "撤销 UPnP 映射未执行" {
		t.Fatalf("a newer lease file was overwritten: %d %q writes=%d", code, summary, writes)
	}
	d.read = func(p string) ([]byte, error) { return []byte(files[p]), nil }
	// The service came back and the device re-registered the port: not a success.
	afterRestart = func() { files[path] = leases }
	if code, summary = revoke(); code != 409 || summary != "撤销 UPnP 映射部分失败：服务已重启，映射仍然存在" {
		t.Fatalf("%d %q", code, summary)
	}
	// The plain case, verified by reading the file again.
	afterRestart = nil
	if code, summary = revoke(); code != 200 || strings.Contains(files[path], "TCP:51413") || !strings.Contains(files[path], "UDP:51413") || summary != "撤销 UPnP 映射" {
		t.Fatalf("%d %q\n%s", code, summary, files[path])
	}
}

// ---- 6. connection table ----

func TestConntrackPagesShareOneBoundedRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ct")
	os.WriteFile(path, []byte(conntrackFixture), 0600)
	oldPath, oldLocal := conntrackPathForTools, localAddrsForTools
	t.Cleanup(func() { conntrackPathForTools, localAddrsForTools = oldPath, oldLocal })
	conntrackPathForTools = path
	localAddrsForTools = func() map[string]bool { return map[string]bool{"192.0.2.1": true} }
	a, _, mux := toolAgent(t)
	a.life.site = &config.SiteConfig{EnableSharedStorage: true}
	tools := a.toolbox()
	total := func(url string) float64 {
		rr := call(mux, "GET", url, "", "")
		var out map[string]any
		if rr.Code != 200 || json.Unmarshal(rr.Body.Bytes(), &out) != nil {
			t.Fatal(url, rr.Code, rr.Body.String())
		}
		if out["partial"] != nil {
			t.Fatal("a whole table reported as partial")
		}
		return out["total"].(float64)
	}
	if total("/api/v1/tools/conntrack?size=2") != 7 {
		t.Fatal("first read")
	}
	// The table changes on disk. Paging and the Samba count keep using the read
	// that was just made instead of scanning the kernel table again.
	os.WriteFile(path, []byte(strings.SplitAfterN(conntrackFixture, "\n", 2)[0]), 0600)
	if total("/api/v1/tools/conntrack?size=2&page=1") != 7 || total("/api/v1/tools/conntrack?size=2&page=2&proto=tcp") != 7 {
		t.Fatal("turning a page read the table again")
	}
	if rr := call(mux, "GET", "/api/v1/tools/storage/samba", "", ""); !strings.Contains(rr.Body.String(), `"ip":"192.0.2.50"`) {
		t.Fatal("the Samba count did not share the read: " + rr.Body.String())
	}
	// Asking again explicitly reads again.
	if total("/api/v1/tools/conntrack?size=2&fresh=1") != 1 {
		t.Fatal("an explicit refresh was served from the old read")
	}
	// A viewer who left stops the pass, cached or not.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, fresh := range []bool{true, false} {
		if _, err := tools.scanConntrack(ctx, path, fresh); !errors.Is(err, context.Canceled) {
			t.Fatal("cancelled read kept going", err)
		}
	}
	// Both budgets are enforced. A partial read retains that flag on reuse.
	for _, tc := range []struct {
		name, line string
		count      int
	}{
		{"lines", "x\n", conntrackMaxLines},
		{"bytes", strings.Repeat("y", 4095) + "\n", conntrackKeepBytes / 4096},
	} {
		path := filepath.Join(t.TempDir(), tc.name)
		if err := os.WriteFile(path, []byte(strings.Repeat(tc.line, tc.count+1)), 0600); err != nil {
			t.Fatal(err)
		}
		table, err := tools.scanConntrack(context.Background(), path, false)
		if err != nil || !table.partial || len(table.offsets) != tc.count || len(table.data) > conntrackKeepBytes {
			t.Fatal(tc.name, err)
		}
		conntrackPathForTools = path
		for _, url := range []string{"/api/v1/tools/conntrack", "/api/v1/tools/storage/samba"} {
			if rr := call(mux, "GET", url, "", ""); rr.Code != 200 || !strings.Contains(rr.Body.String(), "\"partial\":true") {
				t.Fatalf("%s hides that the table was cut off: %.120s", url, rr.Body.String())
			}
		}
		if tools.conntrack.Load() != table {
			t.Fatal("partial snapshot was rescanned")
		}
	}
}

// ---- 8. docker log stream ----

// A viewer whose socket is full: every write waits for its deadline and fails.
type stalledWriter struct {
	mu       sync.Mutex
	header   http.Header
	deadline time.Time
	writes   int
	unarmed  int
}

func (s *stalledWriter) Header() http.Header { return s.header }
func (s *stalledWriter) WriteHeader(int)     {}
func (s *stalledWriter) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.deadline.IsZero() {
		s.unarmed++
	}
	s.deadline = time.Time{}
}
func (s *stalledWriter) SetWriteDeadline(t time.Time) error {
	s.mu.Lock()
	s.deadline = t
	s.mu.Unlock()
	return nil
}
func (s *stalledWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	s.writes++
	n, d := s.writes, s.deadline
	s.deadline = time.Time{} // the next write has to set its own
	if d.IsZero() {
		s.unarmed++
	}
	s.mu.Unlock()
	if n <= 2 {
		return len(p), nil
	}
	if d.IsZero() {
		return 0, errors.New("no write deadline")
	}
	time.Sleep(time.Until(d))
	return 0, os.ErrDeadlineExceeded
}

func TestDockerLogStreamGivesEveryWriteADeadline(t *testing.T) {
	old := dockerLogWriteTimeout
	dockerLogWriteTimeout = 100 * time.Millisecond
	t.Cleanup(func() { dockerLogWriteTimeout = old })
	payload := frame(strings.Repeat("z", 4000) + "\n")
	d := &fakeDocker{name: "openlist", logs: func(w io.Writer, ctx context.Context) {
		for ctx.Err() == nil {
			if _, err := w.Write(payload); err != nil {
				return
			}
		}
	}}
	a, mux := dockerAgent(t, d)
	w := &stalledWriter{header: http.Header{}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/tools/docker/logs/stream?id=aaaaaaaaaaaa", nil))
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream sat in a write to a viewer that stopped reading")
	}
	w.mu.Lock()
	writes, unarmed := w.writes, w.unarmed
	w.mu.Unlock()
	if writes < 3 || unarmed != 0 {
		t.Fatalf("%d writes, %d without a deadline of their own", writes, unarmed)
	}
	if len(a.toolbox().logSlots) != 0 || d.closed.Load() != 1 {
		t.Fatal("the slot or the Docker connection was kept after the write failed")
	}
}

// The same over a real socket: the tab keeps its connection and never reads.
func TestDockerLogStreamDropsAViewerThatStopsReading(t *testing.T) {
	old := dockerLogWriteTimeout
	dockerLogWriteTimeout = 150 * time.Millisecond
	t.Cleanup(func() { dockerLogWriteTimeout = old })
	payload := frame(strings.Repeat("z", 4000) + "\n")
	d := &fakeDocker{name: "openlist", logs: func(w io.Writer, ctx context.Context) {
		for ctx.Err() == nil {
			if _, err := w.Write(payload); err != nil {
				return
			}
		}
	}}
	a, mux := dockerAgent(t, d)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/v1/tools/docker/logs/stream?id=aaaaaaaaaaaa HTTP/1.1\r\nHost: x\r\n\r\n")
	slots := a.toolbox().logSlots
	deadline := time.Now().Add(10 * time.Second)
	for len(slots) == 0 && d.closed.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	for (len(slots) != 0 || d.closed.Load() == 0) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if len(slots) != 0 || d.closed.Load() == 0 {
		t.Fatal("a viewer that stopped reading kept the stream slot and the Docker connection")
	}
}

// ---- 9. usage scan ----

func TestUsagePartialScanIsMarkedAndNeverCached(t *testing.T) {
	_, nvme := testDrives(t)
	_, fx, mux := toolAgent(t)
	os.MkdirAll(filepath.Join(nvme, "media", "films"), 0700)
	whole := func(_ context.Context, c toolCmd) ([]byte, error) {
		target := c.Args[len(c.Args)-1]
		return []byte(fmt.Sprintf("900\t%s/films\n904\t%s\n", target, target)), nil
	}
	broken := func(_ context.Context, c toolCmd) ([]byte, error) {
		target := c.Args[len(c.Args)-1]
		return []byte(fmt.Sprintf("12\t%s/films\n16\t%s\n", target, target)), errors.New("exit status 1")
	}
	const post, cached = `{"root":"nvme","path":"/media"}`, "/api/v1/tools/storage/usage?root=nvme&path=/media"
	// With nothing stored yet a partial answer is shown, marked, and still not stored.
	fx.reply = broken
	rr := call(mux, "POST", "/api/v1/tools/storage/usage", post, "")
	if rr.Code != 200 || !strings.Contains(rr.Body.String(), `"partial":true`) || !strings.Contains(rr.Body.String(), `"totalKb":16`) {
		t.Fatal(rr.Code, rr.Body.String())
	}
	if rr = call(mux, "GET", cached, "", ""); !strings.Contains(rr.Body.String(), `"cached":false`) {
		t.Fatal("a partial scan was stored: " + rr.Body.String())
	}
	fx.reply = whole
	if rr = call(mux, "POST", "/api/v1/tools/storage/usage", post, ""); rr.Code != 200 || strings.Contains(rr.Body.String(), "partial") {
		t.Fatal(rr.Code, rr.Body.String())
	}
	// A later failing scan must not replace the complete one.
	fx.reply = broken
	call(mux, "POST", "/api/v1/tools/storage/usage", post, "")
	if rr = call(mux, "GET", cached, "", ""); !strings.Contains(rr.Body.String(), `"totalKb":904`) || strings.Contains(rr.Body.String(), "partial") {
		t.Fatal("the complete scan was overwritten: " + rr.Body.String())
	}
	// A child line alone must not manufacture a total of zero.
	fx.reply = func(_ context.Context, c toolCmd) ([]byte, error) {
		return []byte("12\t" + c.Args[len(c.Args)-1] + "/films\n"), nil
	}
	if rr = call(mux, "POST", "/api/v1/tools/storage/usage", post, ""); rr.Code != http.StatusBadGateway {
		t.Fatal(rr.Code, rr.Body.String())
	}
	// An error with nothing usable is a failure, not an empty directory.
	fx.reply = func(context.Context, toolCmd) ([]byte, error) { return nil, errors.New("signal: killed") }
	if rr = call(mux, "POST", "/api/v1/tools/storage/usage", post, ""); rr.Code != http.StatusBadGateway {
		t.Fatal(rr.Code, rr.Body.String())
	}
}

func TestUsageScanClaimsTheDiskOnlyWhileItRuns(t *testing.T) {
	testDrives(t)
	a, fx, mux := toolAgent(t)
	w := &a.toolbox().wake
	claim := func() (string, time.Duration) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.ownReason, time.Until(w.ownUntil)
	}
	// Refused after the confirmation was spent: no scan, so no claim on a later spin-up.
	if rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"sata","path":"/missing"}`, agedToken(a, "storage.scan", "sata:/missing")); rr.Code != 404 {
		t.Fatal(rr.Code)
	}
	if reason, left := claim(); reason != "" || left > 0 {
		t.Fatalf("a refused scan left its mark: %q %v", reason, left)
	}
	var during time.Duration
	fx.reply = func(_ context.Context, c toolCmd) ([]byte, error) {
		_, during = claim()
		return []byte("0\t" + c.Args[len(c.Args)-1] + "\n"), nil
	}
	if rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"sata","path":"/"}`, agedToken(a, "storage.scan", "sata:/")); rr.Code != 200 {
		t.Fatal(rr.Code, rr.Body.String())
	}
	if during < 180*time.Second {
		t.Fatalf("the scan must be covered while it runs: %v", during)
	}
	if reason, left := claim(); reason != "" || left > 0 {
		t.Fatalf("the claim must end with the scan: %q %v", reason, left)
	}
	// A failed start ends it as well.
	fx.reply = func(context.Context, toolCmd) ([]byte, error) { return nil, errToolUnavailable }
	w.markOwn("", 0)
	if rr := call(mux, "POST", "/api/v1/tools/storage/usage", `{"root":"sata","path":"/"}`, agedToken(a, "storage.scan", "sata:/")); rr.Code != 503 {
		t.Fatal(rr.Code)
	}
	if _, left := claim(); left > 0 {
		t.Fatalf("a failed scan kept its mark: %v", left)
	}
}

func TestWakeAttributionExcludesIOBeforeAndAfterScan(t *testing.T) {
	dir := t.TempDir()
	w := &wakeTracer{statPath: filepath.Join(dir, "stat"), procRoot: dir}
	write := func(n int) {
		if err := os.WriteFile(w.statPath, []byte(fmt.Sprintf("%d 0 0 0 0 0 0 0 0", n)), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, when := range []string{"before", "during", "after", "failed"} {
		w.havePrev = false
		write(10)
		w.sample(time.Now(), "standby")
		if when == "before" {
			write(11)
		}
		w.markOwn("scan", time.Minute)
		if when == "during" || when == "failed" {
			write(11)
		}
		w.endOwn("scan", when != "failed")
		if when == "after" {
			write(11)
		}
		ev := w.sample(time.Now(), "unknown")
		if ev == nil || (ev.Internal != "") != (when == "during") {
			t.Fatalf("%s: %+v", when, ev)
		}
	}
}

// ---- 10. spin-up trace ----

func TestWakeTracerDoesNotInventASleepFromItsFirstSample(t *testing.T) {
	stat := filepath.Join(t.TempDir(), "stat")
	w := &wakeTracer{statPath: stat, procRoot: t.TempDir(), mount: "/nonexistent"}
	write := func(reads int) {
		os.WriteFile(stat, []byte(fmt.Sprintf("%d 0 %d 0 0 0 0 0 0 0 0", reads, reads*8)), 0600)
	}
	now := time.Now()
	write(100)
	w.sample(now, "unknown")
	// The second sample is seconds later, not twenty minutes after the zero time.
	if w.sample(now.Add(15*time.Second), "unknown"); !w.awake {
		t.Fatal("one quiet sample with an unknown power state was taken for a long silence")
	}
	write(110)
	if ev := w.sample(now.Add(30*time.Second), "unknown"); ev != nil {
		t.Fatalf("ordinary I/O on a running disk recorded as a spin-up: %+v", ev)
	}
	if !w.lastIO.Equal(now.Add(30 * time.Second)) {
		t.Fatal("last I/O is the I/O that was seen")
	}
	// A really long silence without a power reading is only a presumption, and is labelled so.
	if w.sample(now.Add(10*time.Minute), "unknown"); !w.awake {
		t.Fatal("ten minutes is not enough to presume sleep")
	}
	if w.sample(now.Add(21*time.Minute), ""); w.awake || !w.inferred {
		t.Fatal("a long silence should be presumed sleep")
	}
	write(120)
	if ev := w.sample(now.Add(22*time.Minute), "unknown"); ev == nil || !ev.Inferred {
		t.Fatalf("%+v", ev)
	}
	// Reported standby is the definite case.
	if w.sample(now.Add(25*time.Minute), "standby"); w.awake || w.inferred {
		t.Fatal("reported standby not taken")
	}
	write(130)
	if ev := w.sample(now.Add(26*time.Minute), "standby"); ev == nil || ev.Inferred {
		t.Fatalf("%+v", ev)
	}
	// A disk known to be running is never presumed asleep.
	if w.sample(now.Add(90*time.Minute), "active"); !w.awake {
		t.Fatal("an active disk was presumed asleep")
	}
	w.sample(now.Add(111*time.Minute), "unknown")
	w.sample(now.Add(112*time.Minute), "active")
	write(140)
	if ev := w.sample(now.Add(113*time.Minute), "active"); ev != nil {
		t.Fatal("a confirmed active reading must cancel an inferred sleep")
	}
	// Before any I/O is seen there is no "last I/O" to report.
	fresh := &wakeTracer{statPath: stat, procRoot: t.TempDir(), mount: "/nonexistent"}
	fresh.sample(now, "unknown")
	if !fresh.lastIO.IsZero() || fresh.quietFrom.IsZero() {
		t.Fatal("the observation start must not be reported as I/O")
	}
}
