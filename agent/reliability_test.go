package main

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func localCall(ctx context.Context, method, path string) *http.Request {
	r := httptest.NewRequest(method, path, nil).WithContext(ctx)
	r.RemoteAddr = "127.0.0.1:35102"
	r.Host = "127.0.0.1"
	r.Header.Set("Origin", "http://127.0.0.1")
	return r
}

func TestOnlyLiveTelemetryKeepsSamplingActive(t *testing.T) {
	d := t.TempDir()
	a := &Agent{life: agentLifecycle{cfg: Config{StaticDir: d, DataDir: d}}, sub: agentSubsystems{traffic: NewTrafficCollector(d), audit: NewClientAuditStore(d)}}
	a.cache.cachedTelem.Store(encodeTelemetry(TelemetrySnapshot{Timestamp: time.Now().UnixMilli()}))
	h := a.routes()
	for _, p := range []string{"/analytics/traffic?window=24h", "/clients/audit?window=90d&mac=" + fixtureMAC, "/health", "/telemetry?compact=1"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, localCall(t.Context(), "GET", "/api/v1"+p))
		if w.Code != 200 || a.uiActive() != strings.HasPrefix(p, "/telemetry") {
			t.Fatal(p, w.Code, a.uiActive())
		}
	}
	a.life.lastUIHit.Add(-21000)
	if a.uiActive() {
		t.Fatal("no idle after telemetry stops")
	}
}

func TestCancelledWANLeavesNoWorkOrSuccess(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			d := t.TempDir()
			a := &Agent{life: agentLifecycle{cfg: Config{StaticDir: d, DataDir: d}, ctx: t.Context()}, ops: agentOpsLocks{proxyTestSem: make(chan struct{}, 1)}}
			a.ops.proxyTestSem <- struct{}{} // no real worker, even on failure
			method, path := "POST", "/api/v1/speedtest"
			if stream {
				method, path = "GET", path+"/stream"
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := httptest.NewRecorder()
			h := a.routes()
			done := make(chan struct{})
			go func() { defer close(done); h.ServeHTTP(w, localCall(ctx, method, path)) }()
			deadline := time.Now().Add(time.Second)
			busy := func() bool { a.ops.speedMu.Lock(); defer a.ops.speedMu.Unlock(); return a.ops.speedTesting }
			for !busy() && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if !busy() {
				t.Fatal("did not queue")
			}
			cancel()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("request cancellation did not stop queue")
			}
			if busy() || len(a.ops.proxyTestSem) != 1 {
				t.Fatal("wrong bandwidth slot owner")
			}
			if files, err := os.ReadDir(d); err != nil || len(files) > 0 {
				t.Fatal("cancelled result persisted", err)
			}
		})
	}
}

type cancelWriter struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
	bytes  int
}

func (w *cancelWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(b)
	w.bytes += n
	if w.bytes > 128 {
		w.cancel()
	}
	return n, err
}
func (w *cancelWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func TestDriveListingStreamsAndStops(t *testing.T) {
	site := installTestSite(t)
	site.EnableSharedStorage = true
	root, _ := testDrives(t)
	for i := 0; i < 385; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("photo-%03d.png", i)), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, ".hidden"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "folder"), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Agent{life: agentLifecycle{cfg: Config{StaticDir: t.TempDir()}, site: site}}
	h := a.routes()
	path := "/api/v1/files/list?root=sata&path=/"
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	w := &cancelWriter{ResponseRecorder: httptest.NewRecorder(), cancel: stop}
	h.ServeHTTP(w, localCall(ctx, "GET", path))
	if ctx.Err() == nil || w.bytes > 1000 || json.Valid(w.Body.Bytes()) {
		t.Fatal("did not stop streaming on cancellation", w.bytes)
	}
	for _, hidden := range []bool{true, false} {
		r := httptest.NewRecorder()
		p := path
		if hidden {
			p += "&hidden=1"
		}
		h.ServeHTTP(r, localCall(t.Context(), "GET", p))
		var v struct {
			OK      bool
			Entries []struct {
				Name  string
				IsDir bool
			}
			TotalCount, HiddenCount int
		}
		if err := json.Unmarshal(r.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		count := 386
		if hidden {
			count++
		}
		if !v.OK || v.TotalCount != count || len(v.Entries) != count || v.HiddenCount != 387-count {
			t.Fatal("wrong full listing", v.TotalCount, len(v.Entries), v.HiddenCount)
		}
	}
}

func TestHistoryAbortsBeforeNextRead(t *testing.T) {
	tc := NewTrafficCollector(t.TempDir())
	ctx, stop := context.WithCancel(t.Context())
	hot := []*HourlyTrafficRollup{{HourUnix: 3600}, {HourUnix: 7200}}
	n := 0
	for range tc.archivedHours(ctx, hot, 0, 10800, 0) {
		n++
		stop()
	}
	stop()
	if n != 1 {
		t.Fatal("archive walk continued after stop")
	}
	r := cancellableReader{ctx: ctx, r: strings.NewReader("must not be read")}
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, window := range []string{"24h", "90d"} {
		if tc.QueryJSON(ctx, window, "", fixtureMAC, "", "device", nil, nil, nil) != nil {
			t.Fatal("cancelled query produced data")
		}
	}
	if len(tc.queryCache) > 0 {
		t.Fatal("cached partial query")
	}
}

func TestLiveRankingPreservesTotalsAndTies(t *testing.T) {
	var inputs []liveConnection
	var sum uint64
	for i := 0; i < 750; i++ {
		c := liveConnection{ID: fmt.Sprintf("%04d", i), Download: uint64((i*7)%128) << 20, Upload: 1 << 20}
		c.Metadata.Host = "host-" + c.ID
		c.Metadata.SourceIP = fixtureIP
		inputs = append(inputs, c)
		sum += c.Download + c.Upload
	}
	payload, err := json.Marshal(map[string]any{"connections": inputs, "memory": 1048576, "downloadTotal": sum})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(payload) }))
	defer srv.Close()
	tc := NewTrafficCollector(t.TempDir())
	tc.direct = nil
	a := &Agent{life: agentLifecycle{ctx: t.Context(), cfg: Config{MihomoURL: srv.URL}, httpClient: srv.Client()}}
	tc.pollOnce(a)
	s := tc.LatestSummary()
	if !s.Online || s.MemoryMB != 1 || s.Connections != 750 || s.ConnsByIP[fixtureIP] != 750 || s.DirectBytes != float64(sum) || len(s.Flows) != 60 || cap(s.Flows) != 60 || len(s.DomainStats) != 30 || cap(s.DomainStats) != 30 {
		t.Fatal("lost accounting or retained whole snapshot", s.Connections, s.DirectBytes)
	}
	slices.SortFunc(inputs, func(a, b liveConnection) int {
		if a.Download != b.Download {
			return int(b.Download) - int(a.Download)
		}
		return strings.Compare(a.ID, b.ID)
	})
	for i, row := range s.Flows {
		if row.ID != inputs[i].ID {
			t.Fatal(i, row.ID, inputs[i].ID)
		}
	}
	var all []MihomoDomainStat
	for _, c := range inputs {
		all = append(all, MihomoDomainStat{Domain: c.Metadata.Host, Connections: 1, DownGB: round3(float64(c.Download) / (1 << 30)), UpGB: round3(float64(c.Upload) / (1 << 30))})
	}
	slices.SortFunc(all, func(a, b MihomoDomainStat) int { return compareDomain(b, a) })
	for i, row := range s.DomainStats {
		if row.Domain != all[i].Domain {
			t.Fatal(i, row.Domain, all[i].Domain)
		}
	}
}

func TestBoundedSnapshot(t *testing.T) {
	for _, bad := range []string{`{"connections":[{}`, `{"connections":{},"memory":1}`, `{"connections":[` + strings.Repeat("{},", maxLiveConnections) + "{}]}"} {
		if _, err := readConnections(strings.NewReader(bad)); err == nil {
			t.Fatal("accepted invalid or excessive connections")
		}
	}
	s, err := readConnections(strings.NewReader(`{"unknown":{"field":2},"connections":null,"uploadTotal":7}`))
	if err != nil || s.UploadTotal != 7 || len(s.Connections) != 0 {
		t.Fatal(err)
	}
}

func TestRouterBudgetAttachesLast(t *testing.T) {
	dir := t.TempDir()
	cfg := map[string]string{"memory.max": "536870912", "memory.high": "402653184", "cpu.max": "30000 20000", "cpu.weight": "25", "memory.oom.group": "1", "pids.max": "512", "cgroup.procs": "456"}
	for key := range cfg {
		if key != "cpu.max" {
			writeFixture(t, filepath.Join(dir, key), "")
		}
	}
	if enterBudget(dir, 456) == nil || readTrim(filepath.Join(dir, "cgroup.procs")) != "" {
		t.Fatal("attached before limits")
	}
	writeFixture(t, filepath.Join(dir, "cpu.max"), "")
	if err := enterBudget(dir, 456); err != nil {
		t.Fatal(err)
	}
	for key, want := range cfg {
		if got := readTrim(filepath.Join(dir, key)); got != want {
			t.Fatal(key, got)
		}
	}
}

func TestPausedAutopilotSkipsStartupProbe(t *testing.T) {
	ap := NewProxyAutopilot(t.TempDir(), testAutopilotTopology(t))
	ap.mode = autopilotModePaused
	ap.startupCycle(t.Context(), nil) // no agent calls allowed
	if ap.probing.Load() || ap.cycleSeq != 0 {
		t.Fatal("paused startup probed the network")
	}
}

func TestYearOfPendingMinutesAndDiskRecovery(t *testing.T) {
	tc := NewTrafficCollector(t.TempDir())
	// Exercise a full year of minute insertions against a blocked writer.
	now := time.Now().Truncate(time.Minute).Unix()
	for i := 365*24*60 - 1; i >= 0; i-- {
		tc.queueMinuteLocked(&TrafficMinuteBucket{MinuteUnix: now - int64(i)*60, ProxyUp: 10})
	}
	if len(tc.pendingSeal) != 120 || tc.pendingSeal[0].MinuteUnix != now-119*60 || tc.pendingSeal[119].MinuteUnix != now {
		t.Fatal("retry queue not bounded or not FIFO")
	}
	tc.pendingSeal = tc.pendingSeal[117:]
	writeFixture(t, tc.segDir, "not a directory")
	if tc.flushPendingSealed() || tc.segmentErr == "" || len(tc.pendingSeal) != 3 {
		t.Fatal("silent loss on disk failure")
	}
	delay := 10 * time.Second
	for i := 0; i < 100; i++ {
		delay = nextFlushDelay(delay, false)
	}
	if delay != 5*time.Minute || nextFlushDelay(delay, true) != 10*time.Second {
		t.Fatal("retry storm")
	}
	if err := os.Remove(tc.segDir); err != nil {
		t.Fatal(err)
	}
	if !tc.flushPendingSealed() || tc.segmentErr != "" || len(tc.pendingSeal) != 0 {
		t.Fatal("failed to recover")
	}
	fresh := NewTrafficCollector(filepath.Dir(tc.segDir))
	if len(fresh.sealed) != 3 {
		t.Fatal("missing persisted minutes", len(fresh.sealed))
	}
}

func TestCorruptDayCannotPinHourlyRAM(t *testing.T) {
	tc := NewTrafficCollector(t.TempDir())
	old := time.Now().Add(-80 * 24 * time.Hour).Truncate(time.Hour).Unix()
	tc.hourly[old] = &HourlyTrafficRollup{HourUnix: old}
	h := time.Now().Add(-2 * time.Hour).Truncate(time.Hour).Unix()
	tc.sealed[h] = newActiveBucket(h)
	tc.dirtyHours[h] = true
	date := time.Unix(h, 0).In(cstZone).Format("2006-01-02")
	tc.badDays[date] = true
	if tc.flushDirtyHours() || tc.hourly[old] != nil || tc.archiveErr == "" {
		t.Fatal("failed day pinned old buckets or was ignored")
	}
}

type blockingList struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release chan struct{}
}

func (b *blockingList) WriteString(s string) (int, error) {
	if s == `{"entries":[` {
		b.entered <- struct{}{}
		<-b.release
	}
	return io.WriteString(b.ResponseRecorder, s)
}
func TestListConcurrencyCannotBlockHealth(t *testing.T) {
	site := installTestSite(t)
	site.EnableSharedStorage = true
	testDrives(t)
	h := (&Agent{life: agentLifecycle{cfg: Config{StaticDir: t.TempDir()}, site: site}}).routes()
	url := "/api/v1/files/list?root=sata&path=/"
	entered, release, done := make(chan struct{}, 2), make(chan struct{}), make(chan struct{}, 2)
	defer func() { close(release); <-done; <-done }()
	for i := 0; i < 2; i++ {
		go func() {
			defer func() { done <- struct{}{} }()
			h.ServeHTTP(&blockingList{httptest.NewRecorder(), entered, release}, localCall(t.Context(), "GET", url))
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("list slot unavailable")
		}
	}
	for path, want := range map[string]int{url: 503, "/api/v1/health": 200} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, localCall(t.Context(), "GET", path))
		if w.Code != want {
			t.Fatal(path, w.Code)
		}
	}
}

// Advance calendar time with one known completed hour per day. This exercises
// real archive replacement, retention, hot/cold reads and a process restart.
func TestArchive365DaysAndRestart(t *testing.T) {
	dir := t.TempDir()
	tc := NewTrafficCollector(dir)
	now := time.Now().Truncate(time.Hour)
	for day := 364; day >= 0; day-- {
		at := now.Add(-time.Duration(day) * 24 * time.Hour)
		h := at.Add(-time.Hour).Unix()
		bk := newActiveBucket(h)
		bk.ProxyDown = 23
		bk.Clients[fixtureMAC] = &ClientBucketStat{ProxyDown: 23, Conns: 1}
		tc.sealed[h] = bk
		tc.dirtyHours[h] = true
		if !tc.flushDirtyHoursAt(at) || len(tc.hourly) > 3 {
			t.Fatalf("day %d, %d hot hours, %s", day, len(tc.hourly), tc.archiveErr)
		}
		delete(tc.sealed, h)
	}
	files, err := os.ReadDir(tc.hourlyDir())
	if err != nil || len(files) < 90 || len(files) > 91 {
		t.Fatal("retained", len(files), err)
	}
	tc = NewTrafficCollector(dir)
	if len(tc.hourly) > 3 {
		t.Fatal("loaded cold archive at startup")
	}
	for _, days := range []int{7, 30, 90} {
		w := fmt.Sprintf("%dd", days)
		got, _ := tc.query(t.Context(), w, "", fixtureMAC, "", "device", nil, nil, nil)
		if got["summary"].(map[string]any)["totalDown"] != uint64(days*23) {
			t.Fatalf("%s totals %v", w, got["summary"])
		}
		slots := tc.QueryClientTimeline(fixtureMAC, "", w, "", nil, nil, 0, 0)
		if len(slots) != days {
			t.Fatalf("%s timeline %d", w, len(slots))
		}
	}
}

func TestRetryHourAfter27HourDiskOutage(t *testing.T) {
	dir := t.TempDir()
	tc := NewTrafficCollector(dir)
	// Use an older day, so the final check goes through the cold archive.
	start := time.Now().In(cstZone).AddDate(0, 0, -6)
	hour := time.Date(start.Year(), start.Month(), start.Day(), 23, 0, 0, 0, cstZone)
	h := hour.Unix()
	b := newActiveBucket(h)
	b.ProxyDown = 91
	b.Clients[fixtureMAC] = &ClientBucketStat{ProxyDown: 91}
	tc.sealed[h] = b
	tc.dirtyHours[h] = true
	writeFixture(t, tc.hourlyDir(), "blocked")
	if tc.flushDirtyHoursAt(hour.Add(time.Hour)) || tc.hourly[h] == nil {
		t.Fatal("did not retain failed rollup")
	}
	delete(tc.sealed, h)
	if tc.flushDirtyHoursAt(hour.Add(26*time.Hour)) || !tc.dirtyHours[h] {
		t.Fatal("forgot pending hour after minute expiry")
	}
	if err := os.Remove(tc.hourlyDir()); err != nil {
		t.Fatal(err)
	}
	if !tc.flushDirtyHoursAt(hour.Add(28*time.Hour)) || tc.dirtyHours[h] {
		t.Fatal("retry did not finish")
	}
	tc = NewTrafficCollector(dir)
	if tc.hourly[h] != nil {
		t.Fatal("expected cold day")
	}
	got, _ := tc.query(t.Context(), "90d", "", fixtureMAC, "", "device", nil, nil, nil)
	if got["summary"].(map[string]any)["totalDown"] != uint64(91) {
		t.Fatal("missed cross-day retry", got["summary"])
	}
}

func TestLargeLegacyDayAndColdRead(t *testing.T) {
	// The same 4.0.4 envelope just below and just above 32 MiB. Repeated
	// text keeps the compressed fixture small. No live histories are used.
	for _, kb := range []int{1340, 1380} {
		t.Run(fmt.Sprint(kb), func(t *testing.T) {
			dir := t.TempDir()
			tc := NewTrafficCollector(dir)
			start := hotDay(time.Now()).AddDate(0, 0, -3)
			date := start.Format("2006-01-02")
			path := filepath.Join(tc.hourlyDir(), date+".json.gz")
			field := strings.Repeat("x", kb*1024)
			err := durableReplace(path, func(w io.Writer) error {
				gz := gzip.NewWriter(w)
				fmt.Fprintf(gz, "{\"date\":%q,\"hours\":[", date)
				for i := 0; i < 24; i++ {
					if i != 0 {
						fmt.Fprint(gz, ",")
					}
					hr := HourlyTrafficRollup{HourUnix: start.Unix() + int64(i)*3600, ProxyDown: 41, Clients: map[string]HourlyClientRollup{fixtureMAC: {ProxyDown: 41}}, TopDomains: []HourlyDomainStat{{Host: field}}}
					if err := json.NewEncoder(gz).Encode(hr); err != nil {
						return err
					}
				}
				fmt.Fprint(gz, "]}")
				return gz.Close()
			})
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			err = tc.visitDay(t.Context(), date, func(hr *HourlyTrafficRollup, _ int64) error {
				if len(hr.TopDomains) != 1 || len(hr.TopDomains[0].Host) != len(field) {
					return errors.New("truncated hour")
				}
				count++
				return nil
			})
			if err != nil || count != 24 {
				t.Fatal("legacy", count, err)
			}
			replacement := &HourlyTrafficRollup{HourUnix: start.Unix(), ProxyDown: 41, Clients: map[string]HourlyClientRollup{fixtureMAC: {ProxyDown: 41}}}
			if err := tc.writeHours(date, map[int64]*HourlyTrafficRollup{start.Unix(): replacement}); err != nil {
				t.Fatal(err)
			}
			fresh := NewTrafficCollector(dir)
			got, _ := fresh.query(t.Context(), "90d", "", fixtureMAC, "", "device", nil, nil, nil)
			if got["ok"] != true || got["summary"].(map[string]any)["totalDown"] != uint64(24*41) {
				t.Fatal("lost large day")
			}
			writeFixture(t, path, "bad gzip")
			var failed map[string]any
			if err := json.Unmarshal(fresh.QueryJSON(t.Context(), "90d", "", "", "", "", nil, nil, nil), &failed); err != nil || failed["ok"] != false || len(fresh.queryCache) != 0 {
				t.Fatal("corrupt cold archive reported success", err)
			}
		})
	}
}

func TestOversizeHotDaysStayOnDisk(t *testing.T) {
	dir := t.TempDir()
	tc := NewTrafficCollector(dir)
	start := hotDay(time.Now())
	// A deliberately large, compressible per-hour row. Multiple days must
	// retain no large strings after loading and still yield all real bytes.
	field := strings.Repeat("x", 1450<<10)
	var want int
	for d := 0; d < 3; d++ {
		day := start.AddDate(0, 0, d)
		rows := map[int64]*HourlyTrafficRollup{}
		for i := 0; i < 24; i++ {
			h := day.Add(time.Duration(i) * time.Hour).Unix()
			if h >= time.Now().Truncate(time.Hour).Unix() {
				break
			}
			rows[h] = &HourlyTrafficRollup{HourUnix: h, ProxyDown: 1, TopDomains: []HourlyDomainStat{{Host: field}}, Clients: map[string]HourlyClientRollup{fixtureMAC: {ProxyDown: 1}}}
			want++
		}
		if len(rows) > 0 {
			if err := tc.writeHours(day.Format("2006-01-02"), rows); err != nil {
				t.Fatal(err)
			}
		}
	}
	fresh := NewTrafficCollector(dir)
	if len(fresh.hourly) > 0 || len(fresh.badDays) > 0 {
		t.Fatal("oversized days pinned in memory or unreadable", len(fresh.hourly))
	}
	got, _ := fresh.query(t.Context(), "7d", "", fixtureMAC, "", "device", nil, nil, nil)
	if got["ok"] != true || got["summary"].(map[string]any)["totalDown"] != uint64(want) {
		t.Fatal("not all hot hours on disk counted")
	}
	rows := fresh.QueryClientTimeline(fixtureMAC, "", "7d", "", nil, nil, 0, 0)
	if len(rows) != want || rows[0].Ts <= rows[len(rows)-1].Ts {
		t.Fatal("wrong streamed timeline")
	}
}

func TestArchiveGapsSurviveRecoveryAndRestart(t *testing.T) {
	dir := t.TempDir()
	tc := NewTrafficCollector(dir)
	then := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Hour)
	a, b := then.Unix(), then.Add(5*time.Hour).Unix()
	for _, h := range []int64{a, b} {
		tc.sealed[h] = newActiveBucket(h)
		tc.dirtyHours[h] = true
	}
	writeFixture(t, tc.hourlyDir(), "blocked")
	writeFixture(t, tc.gapFile(), "")
	if err := os.Remove(tc.gapFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(tc.gapFile(), 0700); err != nil {
		t.Fatal(err)
	}
	if tc.flushDirtyHoursAt(then.Add(6 * time.Hour)) {
		t.Fatal("expected outage")
	}
	clear(tc.sealed)
	if tc.flushDirtyHoursAt(then.Add(4*24*time.Hour)) || len(tc.lostHours) != 2 || !tc.gapsDirty {
		t.Fatal("expected 2 gaps and a pending sidecar")
	}
	for _, path := range []string{tc.gapFile(), tc.hourlyDir()} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	if !tc.flushDirtyHours() || tc.gapsDirty {
		t.Fatal("recovery did not persist gap data")
	}
	fresh := NewTrafficCollector(dir)
	for _, h := range []int64{a, b} {
		if _, _, err := fresh.clientTimeline(t.Context(), fixtureMAC, "", "90d", "", nil, nil, h+60, h+120); err == nil {
			t.Fatal("reported missing archive hour as complete", h)
		}
	}
	if _, _, err := fresh.clientTimeline(t.Context(), fixtureMAC, "", "90d", "", nil, nil, a+3600, b); err != nil {
		t.Fatal("unrelated range affected", err)
	}
	if got, _ := fresh.query(t.Context(), "30d", "", fixtureMAC, "", "device", nil, nil, nil); got["ok"] != false {
		t.Fatal("missing data shown as complete")
	}
}

func TestKnownGapSurvivesPartialMinutesAtRestart(t *testing.T) {
	dir := t.TempDir()
	tc := NewTrafficCollector(dir)
	h := time.Now().Truncate(time.Hour).Add(-2 * time.Hour).Unix()
	tc.lostHours[h] = true
	tc.gapsDirty = true
	if !tc.persistGaps(time.Now()) {
		t.Fatal("gap write")
	}
	if err := tc.appendSealedBucket(&TrafficMinuteBucket{MinuteUnix: h + 60, ProxyDown: 91}); err != nil {
		t.Fatal(err)
	}
	fresh := NewTrafficCollector(dir)
	if len(fresh.sealed) != 1 || !fresh.hasArchiveGap(h, h+3600) || fresh.hourly[h] != nil || fresh.dirtyHours[h] {
		t.Fatal("partial minutes filled a known gap")
	}
}

func TestHistoryBudgetsRejectIncompleteResults(t *testing.T) {
	tc := NewTrafficCollector(t.TempDir())
	h := time.Now().Truncate(time.Hour).Add(-time.Hour).Unix()
	// Shared backing storage keeps the fixture small. Distinct hosts cause
	// retention across hours. Repeating the same host must only cost one key.
	field := strings.Repeat("x", 1<<20)
	for i := 0; i < 35; i++ {
		ts := h - int64(i)*3600
		doms := []HourlyDomainStat{{Host: fmt.Sprint(i), Egress: field}}
		tc.hourly[ts] = &HourlyTrafficRollup{HourUnix: ts, TopDomains: doms, Clients: map[string]HourlyClientRollup{fixtureMAC: {TopDomains: doms}}}
	}
	for _, mac := range []string{"", fixtureMAC} {
		var got map[string]any
		err := json.Unmarshal(tc.QueryJSON(t.Context(), "90d", "", mac, "", "", nil, nil, nil), &got)
		if err != nil || got["ok"] != false || got["error"] != errHistoryBudget.Error() || got["summary"] != nil || len(tc.queryCache) != 0 {
			t.Fatal("over-budget history published or cached", err)
		}
	}
	if rows, _, err := tc.clientTimeline(t.Context(), fixtureMAC, "", "90d", "", nil, nil, 0, 0); err != errHistoryBudget || rows != nil {
		t.Fatal("over-budget timeline published", err)
	}
	for _, hr := range tc.hourly {
		hr.TopDomains[0].Host = "same"
	}
	got, _ := tc.query(t.Context(), "90d", "", "", "", "", nil, nil, nil)
	if got["ok"] != true || got["bucketCount"] != 35 {
		t.Fatal("charged repeated keys more than once")
	}
	for ts := range tc.hourly {
		if ts < h-4*3600 {
			delete(tc.hourly, ts)
		}
	}
	for ts, hr := range tc.hourly {
		hr.TopDomains[0].Host = fmt.Sprint(ts)
	}
	if got, _ = tc.query(t.Context(), "90d", "", "", "", "", nil, nil, nil); got["error"] != errHistoryBudget.Error() {
		t.Fatal("unbounded returned labels")
	}
}

func TestArchiveGapsMergeAfterStartupReadFailure(t *testing.T) {
	dir := t.TempDir()
	original := NewTrafficCollector(dir)
	then := time.Now().Add(-8 * 24 * time.Hour).Truncate(time.Hour)
	old, a, b := then.Add(-2*time.Hour).Unix(), then.Unix(), then.Add(5*time.Hour).Unix()
	original.lostHours[old] = true
	original.gapsDirty = true
	if !original.persistGaps(then) {
		t.Fatal("initial gap write")
	}
	path := original.gapFile()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	// Use a directory to produce a real read failure even under root.
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	tc := NewTrafficCollector(dir)
	if !tc.gapReadErr || !tc.hasArchiveGap(a+3600, b) {
		t.Fatal("unreadable gap history treated as complete")
	}
	writeFixture(t, tc.hourlyDir(), "blocked")
	for _, h := range []int64{a, b} {
		tc.sealed[h] = newActiveBucket(h)
		tc.dirtyHours[h] = true
	}
	if tc.flushDirtyHoursAt(then.Add(6 * time.Hour)) {
		t.Fatal("expected outage")
	}
	clear(tc.sealed)
	if tc.flushDirtyHoursAt(then.Add(4*24*time.Hour)) || !tc.gapsDirty || len(tc.lostHours) != 2 {
		t.Fatal("missing pending gaps")
	}
	for _, p := range []string{path, tc.hourlyDir()} {
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture(t, path, "[0]partial")
	if tc.flushDirtyHours() || !tc.gapReadErr || !tc.gapsDirty {
		t.Fatal("accepted partial gap file")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "[0]partial" {
		t.Fatal("overwrote unreadable history", err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	if !tc.flushDirtyHours() || tc.gapReadErr || tc.gapsDirty {
		t.Fatal("failed to merge gaps on recovery")
	}
	for _, c := range []*TrafficCollector{tc, NewTrafficCollector(dir)} {
		if len(c.lostHours) != 3 {
			t.Fatal("wrong merged gap count", len(c.lostHours))
		}
		for _, h := range []int64{old, a, b} {
			if _, _, err := c.clientTimeline(t.Context(), fixtureMAC, "", "90d", "", nil, nil, h+60, h+120); err == nil {
				t.Fatal("lost gap", h)
			}
		}
		if _, _, err := c.clientTimeline(t.Context(), fixtureMAC, "", "90d", "", nil, nil, a+3600, b); err != nil {
			t.Fatal("intact interval not queryable", err)
		}
	}
}

func TestArchiveGapsRetryWithoutNewLoss(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "traffic-archive-gaps.json")
	writeFixture(t, path, "[")
	tc := NewTrafficCollector(dir)
	if !tc.gapReadErr || tc.gapsDirty {
		t.Fatal("missing initial read failure")
	}
	h := time.Now().Add(-3 * time.Hour).Truncate(time.Hour).Unix()
	writeFixture(t, path, fmt.Sprintf("[%d]", h))
	if !tc.flushDirtyHours() || tc.gapReadErr || !tc.hasArchiveGap(h, h+3600) || tc.hasArchiveGap(h+3600, h+7200) {
		t.Fatal("read failure did not recover without additional writes")
	}
}

func TestArchiveGapSurvivesDelayedPartialRetry(t *testing.T) {
	dir := t.TempDir()
	h := time.Now().Truncate(time.Hour).Add(-2 * time.Hour).Unix()
	setup := NewTrafficCollector(dir)
	if err := setup.appendSealedBucket(&TrafficMinuteBucket{MinuteUnix: h + 60, ProxyDown: 63}); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, setup.hourlyDir(), "blocked")
	writeFixture(t, setup.gapFile(), "[")
	tc := NewTrafficCollector(dir)
	if !tc.gapReadErr || !tc.dirtyHours[h] {
		t.Fatal("outage fixture did not start with pending partial write")
	}
	// Metadata becomes readable one retry before the hourly volume.
	writeFixture(t, tc.gapFile(), fmt.Sprintf("[%d]", h))
	if tc.flushDirtyHours() || tc.gapReadErr || !tc.lostHours[h] {
		t.Fatal("missing restored gap")
	}
	if err := os.Remove(tc.hourlyDir()); err != nil {
		t.Fatal(err)
	}
	if !tc.flushDirtyHours() || tc.dirtyHours[h] {
		t.Fatal("hourly retry failed")
	}
	for _, c := range []*TrafficCollector{tc, NewTrafficCollector(dir)} {
		if !c.hasArchiveGap(h, h+3600) || c.hasArchiveGap(h+3600, h+7200) {
			t.Fatal("partial retry cleared a known gap")
		}
	}
}
