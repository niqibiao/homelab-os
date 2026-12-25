package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"homelab-agent/internal/model"
	"homelab-agent/internal/traffic"
)

// Env bundles the runtime host-agent callbacks shared across gateway operations.
type Env struct {
	Clients         ClientMaps
	ReadUCI         func(ctx context.Context, pkg string) ([]InventorySection, error)
	ReadWAN         func(ctx context.Context) WANStatus
	RunCmd          func(ctx context.Context, name string, args ...string) ([]byte, error)
	ReadLeases      func(path string) ([]byte, error)
	AuditOutcome    func(ctx context.Context, suffix, level string)
	AuditStore      *traffic.ClientAuditStore
	Health          *HealthHistory
	MihomoReqCtx    func(ctx context.Context, method, path string, body io.Reader) (*http.Response, error)
	CachedSystem    *model.SystemTelemetry
	Proxies         *map[string]json.RawMessage
	LookupControl   func(mac string) (string, int64)
	JournalDir      string
	BootID          string
	VolumeReady     func() bool
	RecordAudit     func(kind, level, summary string, fields map[string]string)
	OnAddressChange func()
	LoadWANSummary  func() *model.WANAddressSummary
	StoreWANSummary func(*model.WANAddressSummary)
	RunWANDeps      RunWANDeps
}

func (e Env) UPnPStatus(ctx context.Context) UPnPStatus {
	return CollectUPnPStatus(ctx, e.ReadUCI, e.ReadLeases, e.Clients, e.AuditOutcome)
}

func (e Env) Exposure(ctx context.Context) ExposureView {
	return CollectExposure(ctx, ExposureDeps{
		ReadUCI:  e.ReadUCI,
		ReadUPnP: e.UPnPStatus,
		ReadWAN:  e.ReadWAN,
		RunCmd:   e.RunCmd,
		Clients:  e.Clients,
	})
}

func (e Env) ReadLedger(ctx context.Context, secs []InventorySection, ok, pools bool) DHCPLedger {
	return ReadLedger(ctx, secs, ok, pools, LedgerDeps{
		RunCmd:     e.RunCmd,
		ReadLeases: e.ReadLeases,
		Audit:      e.AuditStore,
		Clients:    e.Clients,
	})
}

func (e Env) WatchWAN(ctx context.Context) {
	WatchWANAddresses(ctx, WatchWANDeps{
		Dir:             e.JournalDir,
		BootID:          e.BootID,
		VolumeReady:     e.VolumeReady,
		Audit:           func(ev WANTimelineEvent) { AuditWAN(ev, e.RecordAudit) },
		OnAddressChange: e.OnAddressChange,
		Health:          e.Health,
		StoreSummary:    e.StoreWANSummary,
	})
}

func (e Env) WANEvents(ctx context.Context, now time.Time) WANEventsResponse {
	var sum *model.WANAddressSummary
	if e.LoadWANSummary != nil {
		sum = e.LoadWANSummary()
	}
	return CollectWANEvents(ctx, now, e.Health, e.JournalDir, sum)
}

func (e Env) RunWAN(ctx context.Context, progress func(WANEvent)) (model.SpeedTestResult, bool, error) {
	return RunWAN(ctx, e.RunWANDeps, progress)
}

func (e Env) Diagnose(ctx context.Context, mac, ip, domain string) DiagReport {
	return DiagnoseConnectivity(ctx, DiagDeps{
		MAC:           mac,
		IP:            ip,
		Domain:        domain,
		Clients:       e.Clients,
		CachedSystem:  e.CachedSystem,
		Proxies:       e.Proxies,
		LookupControl: e.LookupControl,
		MihomoReqCtx:  e.MihomoReqCtx,
	})
}
