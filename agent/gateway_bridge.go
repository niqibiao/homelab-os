package main

import (
	"context"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gw "homelab-agent/internal/gateway"
	"homelab-agent/internal/model"
	"homelab-agent/internal/policy"
	"homelab-agent/internal/traffic"
)

const defaultConntrackPath, wanJournalName, dnsStreamCapacity, dnsStreamLease, dnsStreamPerSecond, dnsStreamPageLimit, dnsGapCapacity, healthMinuteCap, healthHourCap, healthPingInterval, healthPingFresh, githubProbeTargetURL, pingOK, pingTimeout, pingUnavailable, pingUnparsed = gw.DefaultConntrackPath, gw.WANJournalName, gw.DNSStreamCapacity, gw.DNSStreamLease, gw.DNSStreamPerSecond, gw.DNSStreamPageLimit, gw.DNSGapCapacity, gw.HealthMinuteCap, gw.HealthHourCap, gw.HealthPingInterval, gw.HealthPingFresh, gw.GitHubProbeTargetURL, gw.PingOK, gw.PingTimeout, gw.PingUnavailable, gw.PingUnparsed

var canonicalIPString, expandProtoSet, kernelEntry, kernelExposure, classifyPing, healthWindow, readRuntimeLeases, upnpMu, probeEvents, runWANWorker, runProxyWorker, newWANClient, selectFallbackWANServers = gw.CanonicalIPString, gw.ExpandProtoSet, gw.KernelEntry, gw.KernelExposure, gw.ClassifyPing, gw.HealthWindow, gw.ReadRuntimeLeases, &gw.UPnPMu, gw.ProbeEvents, gw.RunWANWorker, gw.RunProxyWorker, gw.NewWANClient, gw.SelectFallbackWANServers
var wanSpeedSampler, measureWAN, readWANEvents, readNikkiCustomRulesWithVersion, renderNikkiRules, readNikkiMixedProxyURL, diagDomainRe, matchDiagConns, diagSourceIPs = gw.WANSpeedSampler, gw.MeasureWAN, gw.ReadWANEvents, gw.ReadNikkiCustomRulesWithVersion, gw.RenderNikkiRules, gw.ReadNikkiMixedProxyURL, gw.DiagDomainRe, gw.MatchDiagConns, gw.DiagSourceIPs
var runProxySpeed = gw.RunProxy
var speedSampler = gw.ProxySpeedSampler

type (
	DirectFlowEntry   = gw.DirectFlowEntry
	directFlowKey     = gw.DirectFlowKey
	ConntrackSnapshot = gw.ConntrackSnapshot
	DNSQueryEvent     = gw.DNSQueryEvent
	DNSLogGap         = gw.DNSLogGap
	exposureView      = gw.ExposureView
	dhcpPool          = gw.DHCPPool
	healthHour        = gw.HealthHour
	healthHourFile    = gw.HealthHourFile
	HealthPoint       = gw.HealthPoint
	wanAddressSummary = model.WANAddressSummary
	wanAssignment     = gw.WANAssignment
	wanTimelineEvent  = gw.WANTimelineEvent
	wanObservation    = gw.WANObservation
	wanEvent          = gw.WANEvent
	mihomoConnList    = gw.MihomoConnList
	dnsSlot           struct {
		ev  DNSQueryEvent
		key string
	}
	dnsObserver struct {
		*gw.DNSObserver
		open    map[string]uint64
		cursor  uint64
		ring    [dnsStreamCapacity]dnsSlot
		record  func(time.Time, time.Time, string, string, string, []string)
		gap     func(time.Time, time.Time, string)
		watched func(time.Time) bool
	}
	DirectGatewayTracker struct {
		*gw.DirectGatewayTracker
		nikkiConfigPath, dnsLogPath, conntrackPath string
		maxDNSLogBytes                             int64
		bypassedMACs                               map[string]struct{}
		lastNetRefresh, lastNikkiCheck             time.Time
		truncateCount, dnsIno                      uint64
		dnsMissing                                 bool
		dnsObs                                     *dnsObserver
		conntrackSnap                              *atomic.Pointer[ConntrackSnapshot]
		lookupDomainLocked                         func(string, netip.Addr, time.Time) string
	}
	probeTrace   struct{ *gw.ProbeTrace }
	healthCached struct {
		at      time.Time
		payload []byte
	}
	HealthHistory struct {
		*gw.HealthHistory
		mu             *sync.Mutex
		probes         probeTrace
		minutes        []gw.HealthMinute
		hours          []healthHour
		hourPath       string
		backfilled     bool
		cache          map[string]healthCached
		record         func(time.Time, int, int, bool, float64, bool, bool) bool
		recordSample   func(gw.HealthSample) bool
		setTraffic     func(int64, uint64, uint64, uint64, uint64, uint32, bool)
		setWifi        func(int64, []RadioHistoryPoint)
		persist        func(bool)
		backfill       func(context.Context, *TrafficCollector)
		hourLocked     func(int64) *healthHour
		recordPing     func(string, time.Time, float64, string)
		quality        func(time.Time, string) []gw.PingQuality
		noteAssignment func(int64, bool)
		assignmentGaps func(int64, int64) []wanTimelineEvent
		Series         func(time.Time, string, *TrafficCollector, []RadioHistoryPoint) []HealthPoint
		Month          func(time.Time, *TrafficCollector) *gw.MonthTraffic
	}
	HealthPinger struct {
		*gw.HealthPinger
		mu      *sync.Mutex
		targets []gw.PingTarget
		started time.Time
		running bool
		observe func(string, time.Time, float64, string)
	}
	dhcpLedger struct{ gw.DHCPLedger }
	upnpDeps   struct {
		uci     func(string) string
		read    func(string) ([]byte, error)
		write   func(string, []byte) error
		restart func(context.Context) error
		version func(string) (string, error)
	}
)

func newDNSObserver() *dnsObserver {
	in := gw.NewDNSObserver()
	o := &dnsObserver{in, in.Open, 0, [dnsStreamCapacity]dnsSlot{}, in.Record, in.Gap, in.Watched}
	in.Attach(func(i int, s gw.DNSSlot, c uint64) { o.ring[i], o.cursor = dnsSlot{s.Ev, s.Key}, c })
	return o
}
func NewDirectGatewayTracker() *DirectGatewayTracker {
	in, obs := gw.NewDirectGatewayTracker(), newDNSObserver()
	in.DNSObs = obs.DNSObserver
	g := &DirectGatewayTracker{in, in.NikkiConfigPath, in.DNSLogPath, in.ConntrackPath, in.MaxDNSLogBytes, in.BypassedMACs, in.LastNetRefresh, in.LastNikkiCheck, 0, 0, false, obs, &in.ConntrackSnap, in.LookupDomainLocked}
	in.Attach(func() {
		g.truncateCount, g.dnsMissing, g.dnsIno, g.lastNetRefresh, g.lastNikkiCheck = in.TruncateCount, in.DNSMissing, in.DNSIno, in.LastNetRefresh, in.LastNikkiCheck
	}, func() {
		in.NikkiConfigPath, in.DNSLogPath, in.ConntrackPath, in.MaxDNSLogBytes, in.LastNetRefresh, in.LastNikkiCheck, in.DNSObs = g.nikkiConfigPath, g.dnsLogPath, g.conntrackPath, g.maxDNSLogBytes, g.lastNetRefresh, g.lastNikkiCheck, gw.Ptr(g.dnsObs, func(o *dnsObserver) *gw.DNSObserver { return o.DNSObserver })
	})
	return g
}
func (t *probeTrace) record(p wanObservation, emit func(wanTimelineEvent)) { t.Record(p, emit) }
func toRS(pts []RadioHistoryPoint) []gw.RadioSample {
	return gw.MapSlice(pts, func(p RadioHistoryPoint) gw.RadioSample {
		return gw.RadioSample{Ts: p.Ts, Clients5g: p.Clients5g, Clients24g: p.Clients24g, AvgSnr5g: p.AvgSnr5g, AvgSnr24g: p.AvgSnr24g, WeakClients: p.WeakClients}
	})
}
func tcIn(tc *TrafficCollector) *traffic.Collector {
	return gw.Ptr(tc, func(t *TrafficCollector) *traffic.Collector { return t.Collector })
}
func NewHealthHistory(dataDir string, router bool) *HealthHistory {
	in := gw.NewHealthHistory(dataDir, router, onSpinningDisk)
	h := &HealthHistory{in, &in.Mu, probeTrace{&in.Probes}, in.Minutes, in.Hours, in.HourPath, in.Backfilled, map[string]healthCached{}, in.RecordWithWAN, in.RecordSample, in.SetTraffic, func(ts int64, p []RadioHistoryPoint) { in.SetWifi(ts, toRS(p)) }, in.Persist, func(c context.Context, tc *TrafficCollector) { in.Backfill(c, tcIn(tc)) }, in.HourLocked, in.RecordPing, in.Quality, in.NoteAssignment, in.AssignmentGaps, func(n time.Time, w string, tc *TrafficCollector, r []RadioHistoryPoint) []HealthPoint {
		return in.Series(n, w, tcIn(tc), toRS(r))
	}, func(n time.Time, tc *TrafficCollector) *gw.MonthTraffic { return in.Month(n, tcIn(tc)) }}
	in.Attach(func() { h.minutes, h.hours, h.backfilled = in.Minutes, in.Hours, in.Backfilled }, func() { in.Minutes, in.Hours, in.Backfilled = h.minutes, h.hours, h.backfilled })
	return h
}
func NewHealthPinger(ping func(context.Context, string) (float64, string)) *HealthPinger {
	in := gw.NewHealthPinger(activeSite(), ping)
	p := &HealthPinger{in, &in.Mu, in.Targets, in.Started, false, nil}
	in.Attach(func() { p.running, p.started = in.Running, in.Started }, func() { in.Started, in.Observe = p.started, p.observe })
	return p
}
func toSecs(s []inventorySection) []gw.InventorySection {
	return gw.MapSlice(s, func(x inventorySection) gw.InventorySection {
		return gw.InventorySection{ID: x.id, Kind: x.kind, Options: x.options}
	})
}
func (d dhcpLedger) checkPin(ip, mac string) (int, string) { return d.CheckPin(ip, mac) }
func (d upnpDeps) gw() gw.UPnPDeps {
	return gw.UPnPDeps{UCI: d.uci, Read: d.read, Write: d.write, Restart: d.restart, Version: d.version, AuditOutcome: setAuditOutcome}
}
func (d upnpDeps) revoke(c context.Context, p string, n int) error { return d.gw().Revoke(c, p, n) }
func systemUPnP() upnpDeps {
	g := gw.SystemUPnP(setAuditOutcome)
	return upnpDeps{g.UCI, g.Read, g.Write, g.Restart, g.Version}
}

type gatewayBridge struct{ a *Agent }

func (a *Agent) gwEnv() gw.Env {
	g := gatewayBridge{a}
	a.cache.mu.RLock()
	clientsSnap := slices.Clone(a.cache.cachedClients)
	sysSnap := a.cache.cachedSystem
	a.cache.mu.RUnlock()

	a.mihomo.mu.Lock()
	proxiesSnap := maps.Clone(a.mihomo.mihomoProxies)
	a.mihomo.mu.Unlock()

	return gw.Env{
		Clients: gw.ClientMaps{
			Mu:        &a.clients.mu,
			Aliases:   &a.clients.aliases,
			IPToName:  &a.clients.ipToName,
			IPToMAC:   &a.clients.ipToMac,
			MACToIPv4: &a.clients.macToIPv4,
			Clients:   &clientsSnap,
		},
		ReadUCI: func(c context.Context, p string) ([]gw.InventorySection, error) {
			s, e := g.inventoryUCI(c, p)
			return toSecs(s), e
		},
		ReadWAN: func(c context.Context) gw.WANStatus {
			a.cache.mu.RLock()
			wan := a.cache.cachedWAN
			a.cache.mu.RUnlock()
			if wan.Up && wan.IPv4() != "" {
				return wan
			}
			return gw.WANStatus{}
		},
		RunCmd:       g.inventoryCommand,
		ReadLeases:   a.toolbox().readLeases,
		AuditOutcome: setAuditOutcome,
		AuditStore:   gw.Ptr(a.sub.audit, func(x *ClientAuditStore) *traffic.ClientAuditStore { return x.ClientAuditStore }),
		Health:       gw.Ptr(a.sub.health, func(h *HealthHistory) *gw.HealthHistory { return h.HealthHistory }),
		MihomoReqCtx: (opsBridge{a}).mihomoReqCtx,
		CachedSystem: &sysSnap,
		Proxies:      &proxiesSnap,
		LookupControl: func(m string) (string, int64) {
			return gw.FindControl(gw.SlicePtr(a.sub.ctl, func(x *controlPlane) []policy.DeviceStatus { return x.Status(ctlOperator{}).Devices }), func(d policy.DeviceStatus) (string, int64, bool) { return d.Mode, d.EmergencySec, d.MAC == m })
		},
		JournalDir:      dataFile(a.life.cfg.DataDir, wanJournalName),
		BootID:          readTrim("/proc/sys/kernel/random/boot_id"),
		VolumeReady:     func() bool { return routerVolumeReady(a.life.cfg.DataDir) },
		RecordAudit:     a.recordAudit,
		OnAddressChange: func() { a.sub.notify.publish("address", "wan", "公网地址变化", "") },
		LoadWANSummary:  a.rates.wanAddress.Load,
		StoreWANSummary: func(s *wanAddressSummary) { a.rates.wanAddress.Store(s) },
		RunWANDeps: gw.RunWANDeps{
			AcquireSlot:     a.acquireWANBandwidthSlot,
			ReleaseSlot:     a.releaseWANBandwidthSlot,
			LoadLast:        func() SpeedTestResult { return loadSpeedTest(a) },
			SaveResult:      func(r SpeedTestResult) { saveSpeedTest(a, r) },
			InstalledRouter: installedRouter,
			Site:            a.siteConfig().SpeedTest,
			AppendHistory: func(r SpeedTestResult, d, u SpeedSamples) error {
				return gw.ErrOnly(a.appendSpeedHistory(SpeedHistoryItem{Type: "wan", DownMbps: r.DownMbps, UpMbps: &r.UpMbps, DownBytes: r.DownBytes, UpBytes: r.UpBytes, DownSamples: d, UpSamples: u, LatencyMs: r.LatencyMs, JitterMs: r.JitterMs, Target: r.Server, Device: a.siteConfig().GatewayDeviceLabel(), Source: "speedtest-go"}))
			},
		},
	}
}
func (g gatewayBridge) exposure(c context.Context) exposureView    { return g.a.gwEnv().Exposure(c) }
func (g gatewayBridge) upnpStatus(c context.Context) gw.UPnPStatus { return g.a.gwEnv().UPnPStatus(c) }
func (g gatewayBridge) readLedger(c context.Context, s []inventorySection, ok, p bool) dhcpLedger {
	return dhcpLedger{g.a.gwEnv().ReadLedger(c, toSecs(s), ok, p)}
}
func (g gatewayBridge) healthSample(t time.Time) gw.HealthSample {
	var ct *ConntrackSnapshot
	var sum *traffic.LiveMihomoConnSummary
	if g.a.sub.traffic != nil {
		ct = g.a.sub.traffic.LatestConntrackSnapshot()
		sum = g.a.sub.traffic.LatestSummary()
	}
	return gw.BuildHealthSample(t, &g.a.rates.mu, &g.a.rates.wanProbeAt, &g.a.rates.wanProbeOnline, &g.a.rates.wanLatencyMs, ct, sum)
}
func (g gatewayBridge) healthSampler(h *HealthHistory) {
	gw.RunHealthSampler(g.a.life.ctx, h.HealthHistory, gw.HealthSamplerDeps{
		Sample:  g.healthSample,
		Traffic: tcIn(g.a.sub.traffic),
		RadioSnapshot: func() []gw.RadioSample {
			return gw.SlicePtr(g.a.sub.radioHistory, func(r *RadioHistoryStore) []gw.RadioSample { return toRS(r.Snapshot()) })
		},
	})
}
func (g gatewayBridge) probeHealthTarget(c context.Context, h string) (float64, string) {
	targetID := ""
	switch h {
	case "google.com":
		targetID = "google"
	case "github.com":
		targetID = "github"
	}
	return gw.ProbeHealthTarget(c, h, g.a.siteConfig().TargetLatencyProxyGroups(targetID), g.a != nil && strings.TrimSpace(g.a.life.cfg.MihomoURL) != "" && g.a.life.httpClient != nil, opsBridge(g).mihomoReqCtx)
}
func (g gatewayBridge) watchWANAddresses()          { g.a.gwEnv().WatchWAN(g.a.life.ctx) }
func (g gatewayBridge) auditWAN(e wanTimelineEvent) { gw.AuditWAN(e, g.a.recordAudit) }
func (g gatewayBridge) wanEvents(c context.Context, t time.Time) any {
	return g.a.gwEnv().WANEvents(c, t)
}
func (g gatewayBridge) runWAN(p context.Context, cb func(wanEvent)) (SpeedTestResult, bool, error) {
	return g.a.gwEnv().RunWAN(p, cb)
}
func (g gatewayBridge) runProxy(p context.Context, cfg gw.ProxyWorkerConfig, cb func(gw.ProxyEvent)) (gw.ProxyRunResult, error) {
	return runProxySpeed(p, gw.RunProxyDeps{InstalledRouter: installedRouter}, cfg, cb)
}
func (g gatewayBridge) diagnoseConnectivity(c context.Context, m, i, d string) gw.DiagReport {
	return g.a.gwEnv().Diagnose(c, m, i, d)
}
