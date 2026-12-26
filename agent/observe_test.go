package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"homelab-agent/internal/dnsrewrite"
)

func dnsLine(ts time.Time, serial int, client, rest string) string {
	return fmt.Sprintf("%s dnsmasq[1]: %d %s/5353 %s\n", ts.Format("Jan _2 15:04:05"), serial, client, rest)
}

func appendFile(t testing.TB, path, body string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err = f.WriteString(body); err != nil {
		t.Fatal(err)
	}
}

func TestDNSStreamNeedsViewerAndClassifiesEvidence(t *testing.T) {
	g, m := fixtureTracker(t)
	now := time.Now().Truncate(time.Second)
	writeFixture(t, g.dnsLogPath, "")
	g.MaintainDNSLog(m, now) // startup read: history is never replayed
	exchange := func(serial int, name, tail string) string {
		return dnsLine(now, serial, fixtureIP, "query[A] "+name+" from "+fixtureIP) + tail
	}
	appendFile(t, g.dnsLogPath, exchange(1, "idle.test", dnsLine(now, 1, fixtureIP, "cached idle.test is 9.9.9.9")))
	g.MaintainDNSLog(m, now)
	if ev, _, _, _ := g.dnsObs.Page(0, 0); len(ev) != 0 {
		t.Fatalf("stored %d events without a viewer", len(ev))
	}
	if st := g.dnsObs.Stats(now); st.Queries != 1 || st.Cached != 1 {
		t.Fatalf("idle counters %+v", st)
	}
	g.dnsObs.Watch(now)
	appendFile(t, g.dnsLogPath,
		exchange(2, "Up.Test", dnsLine(now, 2, fixtureIP, "forwarded up.test to 223.5.5.5")+
			dnsLine(now, 2, fixtureIP, "forwarded up.test to 198.51.100.53")+
			dnsLine(now, 2, fixtureIP, "reply up.test is <CNAME>")+
			dnsLine(now, 2, fixtureIP, "reply up.test is 8.8.4.4")+dnsLine(now, 2, fixtureIP, "reply up.test is 8.8.8.8"))+
			exchange(3, "gone.test", dnsLine(now, 3, fixtureIP, "forwarded gone.test to 223.5.5.5")+dnsLine(now, 3, fixtureIP, "reply gone.test is NXDOMAIN"))+
			exchange(4, "home.test", dnsLine(now, 4, fixtureIP, "config home.test is 192.0.2.1"))+
			exchange(5, "nas.lan", dnsLine(now, 5, fixtureIP, "/tmp/hosts/dhcp.cfg01411c nas.lan is 192.0.2.9"))+
			exchange(6, "v6.test", dnsLine(now, 6, fixtureIP, "cached v6.test is NODATA-IPv6"))+
			dnsLine(now, 7, fixtureIP, "query[AAAA] open.test from "+fixtureIP))
	g.MaintainDNSLog(m, now)
	events, next, _, _ := g.dnsObs.Page(0, 0)
	got := map[string]DNSQueryEvent{}
	for _, ev := range events {
		got[ev.Name] = ev
	}
	want := map[string][3]string{
		"up.test": {"forwarded", "8.8.4.4", "223.5.5.5"}, "gone.test": {"nxdomain", "", "223.5.5.5"},
		"home.test": {"local", "192.0.2.1", ""}, "nas.lan": {"local", "192.0.2.9", ""},
		"v6.test": {"nodata", "", ""}, "open.test": {"pending", "", ""},
	}
	// Six queries plus every forward and answer that changed a row.
	if len(events) != len(want) || next != 13 {
		t.Fatalf("events %d next %d: %+v", len(events), next, events)
	}
	for name, w := range want {
		ev := got[name]
		if ev.Result != w[0] || ev.Answer != w[1] || ev.Upstream != w[2] || ev.MAC != fixtureMAC || ev.Client != fixtureIP {
			t.Errorf("%s: %+v", name, ev)
		}
	}
	if got["open.test"].Type != "AAAA" {
		t.Fatal("query type lost")
	}
	if st := g.dnsObs.Stats(now); st.Queries != 7 || st.Cached != 2 || st.Forwarded != 2 || st.Local != 2 || st.NXDomain != 1 {
		t.Fatalf("counters %+v", st)
	}
	if after, _, _, _ := g.dnsObs.Page(next, 0); len(after) != 0 {
		t.Fatal("cursor returned old rows")
	}
	// The lease ends: later queries are counted but not stored.
	later := now.Add(dnsStreamLease + time.Second)
	appendFile(t, g.dnsLogPath, dnsLine(later, 8, fixtureIP, "query[A] late.test from "+fixtureIP))
	g.MaintainDNSLog(m, later)
	if ev, _, _, _ := g.dnsObs.Page(next, 0); len(ev) != 0 {
		t.Fatal("stored after lease expiry")
	}
}

func TestDNSStreamIsBounded(t *testing.T) {
	o := newDNSObserver()
	now := time.Now()
	o.Watch(now.Add(time.Hour))
	for i := 0; i < 3*dnsStreamCapacity; i++ {
		ts := now.Add(time.Duration(i/100) * time.Second)
		o.record(now, ts, fmt.Sprint(i), "192.0.2.1", "", []string{"query[A]", "a.test", "from", "192.0.2.1"})
	}
	events, next, dropped, _ := o.Page(0, 1000)
	if len(events) != dnsStreamPageLimit || next != 3*dnsStreamCapacity || dropped != 0 || len(o.open) != dnsStreamCapacity {
		t.Fatalf("page %d next %d dropped %d open %d", len(events), next, dropped, len(o.open))
	}
	if events[len(events)-1].Seq != next || events[0].Seq != next-dnsStreamPageLimit+1 {
		t.Fatal("page is not the newest rows in order")
	}
	for i := 0; i < 2*dnsStreamPerSecond; i++ {
		o.record(now, now.Add(time.Hour), fmt.Sprint("b", i), "192.0.2.1", "", []string{"query[A]", "b.test", "from", "192.0.2.1"})
	}
	if _, _, dropped, _ = o.Page(0, 1); dropped != dnsStreamPerSecond {
		t.Fatalf("rate cap dropped %d", dropped)
	}
	for i := 0; i < 2*dnsGapCapacity; i++ {
		o.gap(now, now, "truncated")
	}
	if _, _, _, gaps := o.Page(o.cursor, 1); len(gaps) != dnsGapCapacity {
		t.Fatalf("gaps %d", len(gaps))
	}
}

// Another process emptying, replacing or removing the log must show up as a
// gap, and the agent's own cap must not.
func TestDNSLogSingleOwnerAndGaps(t *testing.T) {
	g, m := fixtureTracker(t)
	now := time.Now()
	line := func(i int) string {
		return fmt.Sprintf("dnsmasq[1]: %d %s/99 reply n%d.test is 8.8.9.%d\n", i, fixtureIP, i, i)
	}
	gaps := func() []DNSLogGap { _, _, _, gs := g.dnsObs.Page(0, 1); return gs }
	resolved := func(i int) bool {
		return g.lookupDomainLocked(fixtureMAC, netip.MustParseAddr(fmt.Sprintf("8.8.9.%d", i)), now) == fmt.Sprintf("n%d.test", i)
	}
	g.maxDNSLogBytes = 0
	writeFixture(t, g.dnsLogPath, line(1)+line(2))
	g.MaintainDNSLog(m, now)
	if len(gaps()) != 0 || !resolved(2) {
		t.Fatal("clean first read reported a gap")
	}
	// 1. Emptied by someone else and refilled with fewer bytes.
	writeFixture(t, g.dnsLogPath, line(3))
	g.MaintainDNSLog(m, now)
	if gs := gaps(); len(gs) != 1 || gs[0].Reason != "truncated" || !resolved(3) {
		t.Fatalf("external truncate: %+v", gs)
	}
	// 2. Emptied and refilled beyond the old offset between two reads.
	f, err := os.OpenFile(g.dnsLogPath, os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(line(4) + line(5) + line(6))
	f.Close()
	g.MaintainDNSLog(m, now)
	if gs := gaps(); len(gs) != 2 || gs[1].Reason != "rewritten" || !resolved(4) || !resolved(6) {
		t.Fatalf("rewrite past offset: %+v", gs)
	}
	// 3. Unchanged file and plain appends are not gaps.
	g.MaintainDNSLog(m, now)
	appendFile(t, g.dnsLogPath, line(7))
	g.MaintainDNSLog(m, now)
	if len(gaps()) != 2 || !resolved(7) {
		t.Fatal("append reported as a gap")
	}
	// 4. The agent's own cap empties the file in place without a gap.
	g.maxDNSLogBytes = 1
	g.MaintainDNSLog(m, now)
	if fi, _ := os.Stat(g.dnsLogPath); fi.Size() != 0 || g.truncateCount != 1 || len(gaps()) != 2 {
		t.Fatalf("own truncate: %+v", g.Health())
	}
	g.maxDNSLogBytes = 0
	appendFile(t, g.dnsLogPath, line(8))
	g.MaintainDNSLog(m, now)
	if len(gaps()) != 2 || !resolved(8) {
		t.Fatal("read after own truncate reported a gap")
	}
	// 5. Replaced by a new inode, then removed.
	if err = os.Rename(g.dnsLogPath, g.dnsLogPath+".old"); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, g.dnsLogPath, line(9)+line(10)+line(11))
	g.MaintainDNSLog(m, now)
	if gs := gaps(); len(gs) != 3 || gs[2].Reason != "replaced" || !resolved(11) {
		t.Fatalf("replaced: %+v", gs)
	}
	os.Remove(g.dnsLogPath)
	g.MaintainDNSLog(m, now)
	g.MaintainDNSLog(m, now)
	h := g.Health()
	if gs := gaps(); len(gs) != 4 || gs[3].Reason != "missing" || !h.DNSLogMissing || h.ForeignTruncates != 3 || h.TruncateCount != 1 {
		t.Fatalf("missing: %+v %+v", gs, h)
	}
	writeFixture(t, g.dnsLogPath, line(12))
	g.MaintainDNSLog(m, now)
	if !resolved(12) || g.Health().DNSLogMissing {
		t.Fatal("did not resume after the log returned")
	}
}

type fakeRewriteExec struct {
	hosts     map[string]string
	reloads   int
	failNext  error
	failWrite error
	reserved  []string
	log       []string
	checks    [][]rewriteCheck
	onVerify  func()
}

func (f *fakeRewriteExec) WriteHosts(path string, data []byte) error {
	f.log = append(f.log, "write")
	if f.failWrite != nil {
		return f.failWrite
	}
	if len(data) == 0 {
		delete(f.hosts, path)
	} else {
		f.hosts[path] = string(data)
	}
	return nil
}
func (f *fakeRewriteExec) Reload() error { f.reloads++; f.log = append(f.log, "hup"); return nil }
func (f *fakeRewriteExec) Verify(_ context.Context, checks []rewriteCheck) error {
	f.log = append(f.log, "verify")
	f.checks = append(f.checks, checks)
	if f.onVerify != nil {
		f.onVerify()
	}
	err := f.failNext
	f.failNext = nil
	return err
}
func (f *fakeRewriteExec) Reserved() []string { return f.reserved }

func TestDNSRewritesTransaction(t *testing.T) {
	installTestSite(t)
	dir := t.TempDir()
	fake := &fakeRewriteExec{hosts: map[string]string{}, reserved: []string{"nas.example.com"}}
	s := &DNSRewriteStore{statePath: filepath.Join(dir, "state.json"), hostsPath: "/tmp/hosts/homelab-rewrites", exec: fake}
	ctx, now := context.Background(), time.Unix(1800000000, 0)
	if _, err := s.Change(ctx, DNSRewrite{Domain: "a.example.com", A: "192.0.2.9"}, false, now); !errors.Is(err, errRewriteClosed) || len(fake.log) != 0 {
		t.Fatalf("closed store wrote: %v %v", err, fake.log)
	}
	s.writable = true
	for _, bad := range []DNSRewrite{
		{Domain: "console.example", A: "192.0.2.9"}, {Domain: "HomeLab.Example.", A: "192.0.2.9"},
		{Domain: "nas.example.com", A: "192.0.2.9"}, {Domain: "x.homeassistant.local", A: "192.0.2.9"},
		{Domain: "a.example.com"}, {Domain: "a.example.com", A: "0.0.0.0"}, {Domain: "a.example.com", A: "127.0.0.1"},
		{Domain: "a.example.com", A: "fd00::1"}, {Domain: "a.example.com", AAAA: "192.0.2.9"}, {Domain: "a.example.com", AAAA: "::1"},
		{Domain: "a b.example.com", A: "192.0.2.9"}, {Domain: "a.example.com\n1.2.3.4 evil.test", A: "192.0.2.9"},
		{Domain: "single", A: "192.0.2.9"}, {Domain: "-a.example.com", A: "192.0.2.9"},
	} {
		if _, err := s.Change(ctx, bad, false, now); err == nil {
			t.Errorf("accepted %+v", bad)
		}
	}
	if len(fake.log) != 0 {
		t.Fatalf("rejected input reached the router: %v", fake.log)
	}
	list, err := s.Change(ctx, DNSRewrite{Domain: " B.Example.com ", A: "192.0.2.9", AAAA: "fd00::9"}, false, now)
	if err != nil || len(list) != 1 || list[0].Domain != "b.example.com" {
		t.Fatalf("set: %v %+v", err, list)
	}
	if got := fake.hosts[s.hostsPath]; !strings.HasSuffix(got, "192.0.2.9 b.example.com\nfd00::9 b.example.com\n") {
		t.Fatalf("hosts %q", got)
	}
	if strings.Join(fake.log, ",") != "write,hup,verify" || fake.reloads != 1 {
		t.Fatalf("order %v", fake.log)
	}
	// The recovery basis is on disk before the hosts file is touched.
	var mid dnsRewriteState
	s.exec = &probeExec{fakeRewriteExec: fake, onWrite: func() {
		b, _ := os.ReadFile(s.statePath + ".pending")
		_ = json.Unmarshal(b, &mid)
	}}
	if _, err = s.Change(ctx, DNSRewrite{Domain: "a.example.com", A: "192.0.2.8"}, false, now); err != nil {
		t.Fatal(err)
	}
	if mid.Previous == nil || len(*mid.Previous) != 1 || len(mid.Entries) != 2 {
		t.Fatalf("no recovery basis during write: %+v", mid)
	}
	s.exec = fake
	// A failed check restores the previous file and list.
	before := fake.hosts[s.hostsPath]
	fake.failNext, fake.log = errors.New("no answer"), nil
	if _, err = s.Change(ctx, DNSRewrite{Domain: "c.example.com", A: "192.0.2.7"}, false, now); !errors.Is(err, errRewriteRolled) {
		t.Fatalf("expected rollback, got %v", err)
	}
	if fake.hosts[s.hostsPath] != before || strings.Join(fake.log, ",") != "write,hup,verify,write,hup,verify" {
		t.Fatalf("not restored: %v", fake.log)
	}
	if list, _ = s.List(); len(list) != 2 {
		t.Fatalf("list after rollback %+v", list)
	}
	// Reboot: /tmp is empty, the list is rebuilt once and then left alone.
	delete(fake.hosts, s.hostsPath)
	s.hostsPath = filepath.Join(dir, "hosts")
	fake.log = nil
	if err = s.Rebuild(ctx); err != nil || fake.reloads == 0 || !strings.Contains(fake.hosts[s.hostsPath], "a.example.com") {
		t.Fatalf("rebuild: %v %v", err, fake.hosts)
	}
	_ = os.WriteFile(s.hostsPath, []byte(fake.hosts[s.hostsPath]), 0o644)
	fake.log = nil
	// Matching content still reloads so deleted names are dropped, then verifies.
	if err = s.Rebuild(ctx); err != nil || strings.Join(fake.log, ",") != "hup,verify" {
		t.Fatalf("rebuild rewrote an identical file: %v", fake.log)
	}
	// An interrupted change is rolled back on the next start.
	prev := []DNSRewrite{{Domain: "old.example.com", A: "192.0.2.3"}}
	_ = s.save(dnsRewriteState{Entries: []DNSRewrite{{Domain: "half.example.com", A: "192.0.2.4"}}, Previous: &prev})
	if err = s.Rebuild(ctx); err != nil || strings.Contains(fake.hosts[s.hostsPath], "half") || !strings.Contains(fake.hosts[s.hostsPath], "old.example.com") {
		t.Fatalf("interrupted change survived: %v %q", err, fake.hosts[s.hostsPath])
	}
	if list, _ = s.Change(ctx, DNSRewrite{Domain: "old.example.com"}, true, now); len(list) != 0 || fake.hosts[s.hostsPath] != "" {
		t.Fatalf("delete left %+v %q", list, fake.hosts[s.hostsPath])
	}
	if _, err = s.Change(ctx, DNSRewrite{Domain: "old.example.com"}, true, now); err == nil {
		t.Fatal("deleted a missing entry")
	}
}

type probeExec struct {
	*fakeRewriteExec
	onWrite func()
}

func (p *probeExec) WriteHosts(path string, data []byte) error {
	p.onWrite()
	return p.fakeRewriteExec.WriteHosts(path, data)
}

func TestMixinRewritesBlock(t *testing.T) {
	mixin := "geox-url:\n  geoip: x\ndns:\n  fake-ip-filter:\n    - \"*.lan\"\nlisteners:\n  - name: a\nnikki-rules:\n  - DOMAIN,a.b,DIRECT\n"
	entries := []DNSRewrite{{Domain: "b.example.com", A: "192.0.2.9", AAAA: "fd00::9"}, {Domain: "c.example.com", A: "192.0.2.7"}}
	out, err := renderMixinRewrites([]byte(mixin), entries)
	if err != nil {
		t.Fatal(err)
	}
	want := "geox-url:\n  geoip: x\ndns:\n  fake-ip-filter:\n    " + mixinFilterBegin + "\n    - \"b.example.com\"\n    - \"c.example.com\"\n    " + mixinFilterEnd +
		"\n    - \"*.lan\"\nlisteners:\n  - name: a\nnikki-rules:\n  - DOMAIN,a.b,DIRECT\n" + mixinHostsBegin +
		"\nhosts:\n  \"b.example.com\": [\"192.0.2.9\", \"fd00::9\"]\n  \"c.example.com\": [\"192.0.2.7\"]\n" + mixinHostsEnd + "\n"
	if string(out) != want {
		t.Fatalf("got\n%s", out)
	}
	if again, _ := renderMixinRewrites(out, entries); string(again) != want {
		t.Fatal("not idempotent")
	}
	if back, _ := renderMixinRewrites(out, nil); string(back) != mixin {
		t.Fatalf("removal left\n%s", back)
	}
	if _, err = renderMixinRewrites([]byte("hosts:\n  a.b: 1.2.3.4\n"), entries); err == nil {
		t.Fatal("merged into a hand-written hosts map")
	}
	if _, err = renderMixinRewrites([]byte(mixinHostsBegin+"\nhosts:\n"), entries); err == nil {
		t.Fatal("accepted an unterminated block")
	}
}

func TestHealthHistorySeriesKeepsMissingAndSeparatesConnections(t *testing.T) {
	dir := t.TempDir()
	h := NewHealthHistory(dir, false)
	now := time.Now().Truncate(time.Minute)
	for i := 10; i >= 1; i-- {
		if i == 5 {
			continue // one missed sample
		}
		h.Record(now.Add(-time.Duration(i)*time.Minute), 3000+i, 40+i, i != 3, float64(i), i != 2)
	}
	if h.Record(now.Add(-time.Minute), 1, 1, true, 1, true) {
		t.Fatal("duplicate minute accepted")
	}
	pts := h.Series(now, "1h", nil, nil)
	if len(pts) != 60 || pts[59].Ts != now.Unix() {
		t.Fatalf("1h buckets %d", len(pts))
	}
	at := func(i int) HealthPoint { return pts[59-i] }
	if p := at(4); p.Kernel == nil || *p.Kernel != 3004 || *p.Mihomo != 44 || *p.LatencyMs != 4 || p.Probes != 1 || p.ProbesOK != 1 {
		t.Fatalf("sample %+v", p)
	}
	if p := at(5); p.Kernel != nil || p.Mihomo != nil || p.Probes != 0 || p.Down != nil || p.LatencyMs != nil {
		t.Fatalf("missing minute was filled: %+v", p)
	}
	if p := at(3); p.Kernel == nil || p.Mihomo != nil {
		t.Fatalf("offline Mihomo shown as a count: %+v", p)
	}
	if p := at(2); p.ProbesOK != 0 || p.Probes != 1 {
		t.Fatalf("failed probe: %+v", p)
	}
	if p := at(20); p.Kernel != nil || p.Down != nil {
		t.Fatal("bucket before the first sample has data")
	}
	// Hour roll-ups carry traffic and Wi-Fi; a week without records stays empty.
	hour := now.Unix() / 3600 * 3600
	h.setTraffic(hour-3600, 100, 10, 50, 5, 7, false)
	h.setTraffic(hour-3600, 999, 999, 999, 999, 9, false) // archive must not overwrite live data
	h.setWifi(hour-3600, []RadioHistoryPoint{{Ts: hour - 3600, Clients5g: 4, Clients24g: 2, AvgSnr5g: 40, WeakClients: 1}, {Ts: hour - 3300, Clients5g: 6, Clients24g: 2, AvgSnr5g: 30}})
	day := h.Series(now, "1d", nil, nil)
	var hit *HealthPoint
	for i := range day {
		if day[i].Ts == hour-3600 {
			hit = &day[i]
		}
	}
	if hit == nil || *hit.Down != 150 || *hit.Up != 15 || *hit.Proxy != 110 || *hit.NewConns != 7 {
		t.Fatalf("hour traffic %+v", hit)
	}
	day = h.Series(now, "1d", nil, []RadioHistoryPoint{{Ts: hour - 3600, Clients5g: 4, Clients24g: 2, AvgSnr5g: 40, WeakClients: 2}})
	for i := range day {
		if day[i].Ts == hour-3600 && (day[i].Snr5 == nil || *day[i].Snr5 != 40 || day[i].Snr24 != nil || *day[i].Clients5 != 4 || *day[i].Weak != 2) {
			t.Fatalf("wifi %+v", day[i])
		}
	}
	week, month := h.Series(now, "1w", nil, nil), h.Series(now, "1m", nil, nil)
	if len(week) != 28 || len(month) != 30 || week[0].Down != nil || month[0].Kernel != nil {
		t.Fatalf("long windows %d %d", len(week), len(month))
	}
	if _, off := now.Zone(); (month[29].Ts+int64(off))%86400 != 0 {
		t.Fatal("day buckets do not start at local midnight")
	}
	if h.Series(now, "2y", nil, nil) != nil {
		t.Fatal("unknown window")
	}
	// Month total reports where its coverage starts.
	mt := h.Month(now, nil)
	y, mo, _ := now.Date()
	first := time.Date(y, mo, 1, 0, 0, 0, 0, now.Location()).Unix()
	if hour-3600 >= first {
		if mt == nil || mt.Down != 150 || mt.Up != 15 || mt.Complete != (hour-3600 <= first) || mt.Since != hour-3600 {
			t.Fatalf("month %+v", mt)
		}
	}
	h.persist(true)
	again := NewHealthHistory(dir, false)
	if len(again.minutes) != len(h.minutes) || len(again.hours) != len(h.hours) || again.Series(now, "1h", nil, nil)[59-4].Probes != 1 {
		t.Fatal("history not restored")
	}
	for i := 0; i < healthMinuteCap+50; i++ {
		h.Record(now.Add(time.Duration(i+1)*time.Minute), 1, 1, true, 1, true)
	}
	if len(h.minutes) != healthMinuteCap || len(h.hours) > healthHourCap {
		t.Fatalf("unbounded: %d minutes %d hours", len(h.minutes), len(h.hours))
	}
}

func TestHealthPingOnlyRunsForViewers(t *testing.T) {
	installTestSite(t)
	var calls atomic.Int32
	p := NewHealthPinger(func(_ context.Context, host string) (float64, string) {
		calls.Add(1)
		switch host {
		case "google.com":
			return 0, pingTimeout
		case "1.1.1.1":
			return 0, pingUnavailable
		}
		return 12.5, pingOK
	})
	ctx := context.Background()
	now := time.Now()
	wait := func(n int32) {
		t.Helper()
		for i := 0; i < 400; i++ {
			p.mu.Lock()
			running := p.running
			p.mu.Unlock()
			if calls.Load() == n && !running {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("calls %d, want %d", calls.Load(), n)
	}
	if first := p.View(ctx, now); first[0].LatencyMs != nil || first[0].Lost || first[0].At != 0 {
		t.Fatalf("unmeasured target has a value: %+v", first[0])
	}
	wait(5)
	for i := 0; i < 50; i++ {
		p.View(ctx, now.Add(healthPingInterval-time.Second))
	}
	wait(5) // polling faster than the interval starts nothing
	got := p.View(ctx, now.Add(time.Second))
	if got[0].LatencyMs == nil || *got[0].LatencyMs != 12.5 || got[3].LatencyMs != nil || !got[3].Lost {
		t.Fatalf("results %+v", got)
	}
	// A probe that could not run is not a lost packet.
	if got[2].Lost || got[2].LatencyMs != nil || got[2].State != pingUnavailable || got[2].At == 0 {
		t.Fatalf("unavailable probe %+v", got[2])
	}
	p.View(ctx, now.Add(healthPingInterval))
	wait(10)
	// Nobody asked for a long time: old numbers are not presented as current.
	p.mu.Lock()
	for i := range p.targets {
		p.targets[i].At = time.Now().Add(-healthPingFresh - time.Second).UnixMilli()
	}
	p.started = time.Now()
	p.mu.Unlock()
	if stale := p.View(ctx, time.Now()); stale[0].LatencyMs != nil || stale[3].Lost {
		t.Fatalf("stale result shown: %+v", stale)
	}
	wait(10)
	done, cancel := context.WithCancel(ctx)
	cancel()
	p.View(done, time.Now().Add(time.Hour))
	wait(10)
}

func TestAgentProbeHealthTargetMihomoGitHub(t *testing.T) {
	installTestSite(t)
	t.Run("prefers Dev group and returns proxy delay", func(t *testing.T) {
		var gotPath, gotURL string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			gotURL = r.URL.Query().Get("url")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"delay":154}`))
		}))
		defer srv.Close()

		a := &Agent{life: agentLifecycle{cfg: Config{MihomoURL: srv.URL}, httpClient: srv.Client()}}
		ms, state := (gatewayBridge{a}).probeHealthTarget(context.Background(), "github.com")
		if state != pingOK || ms != 154 {
			t.Fatalf("got (%v, %q), want (154, %q)", ms, state, pingOK)
		}
		if gotPath != "/proxies/Dev/delay" || gotURL != githubProbeTargetURL {
			t.Fatalf("unexpected request path=%q url=%q", gotPath, gotURL)
		}
	})

	t.Run("falls back to the next group when Dev group is missing", func(t *testing.T) {
		var seen []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			if r.URL.Path == "/proxies/Dev/delay" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"delay":142}`))
		}))
		defer srv.Close()

		a := &Agent{life: agentLifecycle{cfg: Config{MihomoURL: srv.URL}, httpClient: srv.Client()}}
		ms, state := (gatewayBridge{a}).probeHealthTarget(context.Background(), "github.com")
		if state != pingOK || ms != 142 || len(seen) != 2 {
			t.Fatalf("got (%v, %q, seen=%v), want (142, ok, 2 calls)", ms, state, seen)
		}
	})

	t.Run("reports timeout without falling through when Dev times out", func(t *testing.T) {
		calls := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusGatewayTimeout)
			_, _ = w.Write([]byte(`{"message":"Timeout"}`))
		}))
		defer srv.Close()

		a := &Agent{life: agentLifecycle{cfg: Config{MihomoURL: srv.URL}, httpClient: srv.Client()}}
		ms, state := (gatewayBridge{a}).probeHealthTarget(context.Background(), "github.com")
		if state != pingTimeout || ms != 0 || calls != 1 {
			t.Fatalf("got (%v, %q, calls=%d), want (0, timeout, 1)", ms, state, calls)
		}
	})

	t.Run("reports unavailable when Mihomo is not configured", func(t *testing.T) {
		a := &Agent{}
		ms, state := (gatewayBridge{a}).probeHealthTarget(context.Background(), "github.com")
		if state != pingUnavailable || ms != 0 {
			t.Fatalf("got (%v, %q), want (0, unavailable)", ms, state)
		}
	})

	t.Run("prefers targetProxyGroups override for google.com and falls back on 404", func(t *testing.T) {
		prev := activeSite()
		override := *prev
		override.ProbeTargets.ProxyGroups = []string{"Dev", "Proxy"}
		override.ProbeTargets.TargetProxyGroups = map[string][]string{"google": {"AiGroup"}}
		setActiveSite(&override)
		t.Cleanup(func() { setActiveSite(prev) })

		var seen []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			seen = append(seen, r.URL.Path)
			if r.URL.Path == "/proxies/AiGroup/delay" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"delay":91}`))
		}))
		defer srv.Close()

		a := &Agent{life: agentLifecycle{cfg: Config{MihomoURL: srv.URL}, httpClient: srv.Client()}}
		ms, state := (gatewayBridge{a}).probeHealthTarget(context.Background(), "google.com")
		if state != pingOK || ms != 91 || len(seen) != 2 || seen[0] != "/proxies/AiGroup/delay" || seen[1] != "/proxies/Dev/delay" {
			t.Fatalf("got (%v, %q, seen=%v), want (91, ok, [AiGroup Dev])", ms, state, seen)
		}
	})
}

func TestObserveRoutes(t *testing.T) {
	m := http.NewServeMux()
	(&Agent{}).registerRoutes(m)
	for _, path := range []string{"/api/v1/observe/health", "/api/v1/observe/overview", "/api/v1/observe/dns/queries",
		"/api/v1/observe/topology/events", "/api/v1/system/dns-rewrites", "/api/v1/nikki/dns-rewrites"} {
		req := httptest.NewRequest("GET", path, nil)
		if _, pattern := m.Handler(req); pattern != path {
			t.Errorf("%s routed to %q", path, pattern)
		}
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	if rec := call("GET", "/api/v1/observe/health?window=5y", ""); rec.Code != 400 {
		t.Fatalf("bad window %d", rec.Code)
	}
	for _, path := range []string{"/api/v1/observe/health?window=1h", "/api/v1/observe/overview", "/api/v1/observe/dns/queries"} {
		if rec := call("POST", path, ""); rec.Code != 405 {
			t.Fatalf("POST %s: %d", path, rec.Code)
		}
	}
	// Off the router every write stays closed and nothing is executed.
	if rec := call("POST", "/api/v1/system/dns-rewrites", `{"action":"set","domain":"a.example.com","a":"192.0.2.9"}`); rec.Code != 503 {
		t.Fatalf("rewrite write open off-router: %d %s", rec.Code, rec.Body)
	}
	if rec := call("POST", "/api/v1/nikki/dns-rewrites", ""); rec.Code != 503 {
		t.Fatalf("mihomo sync open off-router: %d", rec.Code)
	}
	if rec := call("POST", "/api/v1/system/dns-rewrites", `{"action":"wipe"}`); rec.Code != 400 {
		t.Fatalf("unknown action %d", rec.Code)
	}
}

func TestObserveHandlersWithAgent(t *testing.T) {
	installTestSite(t)
	a := &Agent{life: agentLifecycle{cfg: Config{DataDir: t.TempDir()}}, sub: agentSubsystems{traffic: NewTrafficCollector(t.TempDir()), audit: NewClientAuditStore(t.TempDir())}}
	m := http.NewServeMux()
	(observeRoutes{a}).register(m)
	get := func(path string) map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		var out map[string]any
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out["ok"] != true {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		return out
	}
	for window, n := range map[string]int{"1h": 60, "1d": 24, "1w": 28, "1m": 30} {
		if pts := get("/api/v1/observe/health?window=" + window)["points"].([]any); len(pts) != n {
			t.Fatalf("%s: %d points", window, len(pts))
		}
	}
	// With no provider and no data, optional rows are absent rather than zero.
	over := get("/api/v1/observe/overview")
	for _, key := range []string{"cake", "controls", "month", "wifi"} {
		if _, ok := over[key]; ok {
			t.Fatalf("overview invented %s: %v", key, over[key])
		}
	}
	if len(over["pings"].([]any)) != 5 {
		t.Fatal("ping targets")
	}
	observeCakeStatus = func(*Agent) any { return map[string]any{"mode": "upload"} }
	defer func() { observeCakeStatus = nil }()
	if get("/api/v1/observe/overview")["cake"] == nil {
		t.Fatal("provider result not passed through")
	}
	// Opening the DNS page starts the lease; the response joins live Mihomo flows.
	obs := a.sub.traffic.direct.dnsObs
	if obs.watched(time.Now()) {
		t.Fatal("stream watched before any request")
	}
	get("/api/v1/observe/dns/queries")
	now := time.Now()
	obs.record(now, now, "1", "192.0.2.20", "", []string{"query[A]", "video.test", "from", "192.0.2.20"})
	a.sub.traffic.latestSummary.Store(&LiveMihomoConnSummary{Flows: []MihomoFlow{{SourceIP: "192.0.2.20", Host: "video.test", Egress: "US-Own", Rule: "DOMAIN-SUFFIX", IsProxy: true}}})
	dns := get("/api/v1/observe/dns/queries")
	row := dns["events"].([]any)[0].(map[string]any)
	if row["egress"] != "US-Own" || row["isProxy"] != true || row["result"] != "pending" || dns["seq"] != float64(1) {
		t.Fatalf("dns row %+v", row)
	}
	obs.record(now, now, "1", "192.0.2.20", "", []string{"reply", "video.test", "is", "192.0.2.1"})
	late := get("/api/v1/observe/dns/queries?after=1")
	update := late["events"].([]any)[0].(map[string]any)
	if row["id"] == nil || update["id"] != row["id"] || update["answer"] != "192.0.2.1" || late["seq"] != float64(2) || late["gaps"] == nil {
		t.Fatalf("late answer: %v", late)
	}
	if _, has := row["latencyMs"]; has {
		t.Fatal("DNS rows must not carry an upstream latency")
	}
	if ev := get("/api/v1/observe/topology/events?hours=9999"); ev["hours"] != float64(24) {
		t.Fatalf("hours clamp %v", ev["hours"])
	}
	rw := get("/api/v1/system/dns-rewrites")
	if rw["writable"] != false || len(rw["entries"].([]any)) != 0 {
		t.Fatalf("rewrites view %+v", rw)
	}
}

func (s *DNSRewriteStore) List() ([]DNSRewrite, error) {
	entries, _, err := s.View()
	return entries, err
}

func (s *DNSRewriteStore) load() (st dnsRewriteState, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.retry != nil {
		return *s.retry, nil
	}
	b, err := os.ReadFile(s.statePath + ".pending")
	if os.IsNotExist(err) {
		b, err = os.ReadFile(s.statePath)
	}
	if os.IsNotExist(err) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	err = json.Unmarshal(b, &st)
	return st, err
}

func (s *DNSRewriteStore) verifyPath() string { return s.statePath + ".verify" }

func (s *DNSRewriteStore) save(st dnsRewriteState) (err error) {
	s.withStore(func(in *dnsrewrite.Store) { err = in.SaveState(st) })
	return
}

func (s *DNSRewriteStore) saveVerifyFrom(from []DNSRewrite) (err error) {
	s.withStore(func(in *dnsrewrite.Store) { err = in.SaveVerifyFrom(from) })
	return
}

func (s *DNSRewriteStore) loadVerifyFrom() (from []DNSRewrite, err error) {
	s.withStore(func(in *dnsrewrite.Store) { from, err = in.LoadVerifyFrom() })
	return
}

func rewriteProtected(domain string, reserved []string) bool {
	return dnsrewrite.IsProtected(domain, activeSite(), reserved)
}

func renderRewriteHosts(entries []DNSRewrite) []byte { return dnsrewrite.RenderHosts(entries) }

func rebuildChecks(basis, entries []DNSRewrite) []rewriteCheck {
	return dnsrewrite.RebuildChecks(basis, entries)
}

func rewriteAnswerOK(c rewriteCheck, got []netip.Addr, err error) bool {
	return dnsrewrite.AnswerOK(c, got, err)
}
