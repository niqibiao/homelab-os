package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/config"
	gw "homelab-agent/internal/gateway"
	"homelab-agent/internal/mcp"
	"homelab-agent/internal/ops"
	"homelab-agent/internal/registry"
)

func TestMCPAndServicesHTTPBoundary(t *testing.T) {
	dir := t.TempDir()
	site := config.Default()
	site.LANSubnet = "192.0.2.0/24"
	site.GatewayIP = "192.0.2.1"
	site.AllowedHosts = []string{"homelab.example", "speed.example"}
	site.SpeedHosts = []string{"speed.example"}
	site.Normalize()

	prevSite := activeSite()
	setActiveSite(site)
	defer setActiveSite(prevSite)

	authCfg, err := auth.BuildConfig("AdminPass!2026", []auth.WhitelistEntry{
		{MAC: "02:00:00:00:01:11", Label: "Admin Mac"},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawAuth, err := json.Marshal(authCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), rawAuth, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	a := &Agent{
		life: agentLifecycle{ctx: ctx, site: site, cfg: Config{DataDir: dir}},
		sub: agentSubsystems{
			auth:     newAuthManager(dir),
			services: registry.NewStore(dir),
		},
		clients: agentClientIdentity{
			aliases:     map[string]string{"02:00:00:00:01:11": "Dev Mac"},
			ipToName:    map[string]string{"192.0.2.50": "Dev Mac"},
			ipToMac:     map[string]string{"192.0.2.50": "02:00:00:00:01:11"},
			macToIPv4:   map[string]string{"02:00:00:00:01:11": "192.0.2.50"},
			ipConflicts: map[string]bool{},
		},
		cache: agentTelemetryCaches{
			cachedSystem: SystemTelemetry{Host: "HomeLab Gateway", WanOnline: true},
			cachedClients: []ClientTelemetry{
				{MAC: "02:00:00:00:01:11", IP: "192.0.2.50", Hostname: "dev-mac", Alias: "Dev Mac", Online: true, Band: "wired"},
			},
		},
	}

	parsedAuth := a.sub.auth.currentConfig(time.Now())
	if err := a.sub.auth.mgr().SetMCPEnabled(parsedAuth, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, secret, err := a.sub.auth.mgr().CreateToken(parsedAuth, "Codex", []string{auth.ScopeRead, auth.ScopeRegistryWrite}, []string{"02:00:00:00:01:11"}, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	handler := a.routes()
	const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

	// 1. Non-browser Bearer request without Origin succeeds on /mcp (2026-07-28 headers + _meta).
	req := httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{`+modernMeta+`}}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("MCP-Protocol-Version", mcp.ModernProtocolVersion)
	req.Header.Set("Mcp-Method", "server/discover")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("non-browser Bearer /mcp want 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Cross-origin browser request with valid Bearer is still blocked by securityMiddleware.
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Origin", "https://evil.example")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin Bearer /mcp want 403, got %d", rec.Code)
	}

	// 3. Speed host blocks /mcp.
	req = httptest.NewRequest(http.MethodPost, "https://speed.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "speed.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("speed host /mcp want 403, got %d", rec.Code)
	}

	// 4. Corrupt site.json fails closed on /mcp.
	corruptSite := config.Default()
	corruptSite.Corrupt = true
	corruptSite.LANSubnet = "192.0.2.0/24"
	setActiveSite(corruptSite)
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.RemoteAddr = "127.0.0.1:54321"
	req.Host = "127.0.0.1"
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable && rec.Code != http.StatusForbidden {
		t.Fatalf("corrupt site.json /mcp want 503/403, got %d", rec.Code)
	}
	setActiveSite(site)

	// 5. End-to-end REST upsert (created -> unchanged -> rejected) + MCP read-back + audit read-back.
	for i, wantOutcome := range []string{registry.OutcomeCreated, registry.OutcomeUnchanged} {
		req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services", bytes.NewBufferString(`{"ip":"192.0.2.50","port":3773,"proto":"http","name":"T4 Code"}`))
		req.RemoteAddr = "192.0.2.50:54321"
		req.Host = "homelab.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Authorization", "Bearer "+secret)
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"outcome":"`+wantOutcome+`"`)) {
			t.Fatalf("REST upsert #%d want outcome=%s, got %d: %s", i, wantOutcome, rec.Code, rec.Body.String())
		}
	}
	// Rejected REST upsert (forbidden gateway host) must also be audited.
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services", bytes.NewBufferString(`{"hostKind":"gateway","port":8080,"proto":"http","name":"Denied"}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden gateway upsert want 403, got %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{`+modernMeta+`,"name":"homelab_list_services","arguments":{}}}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("MCP-Protocol-Version", mcp.ModernProtocolVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "homelab_list_services")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("T4 Code")) || !bytes.Contains(rec.Body.Bytes(), []byte(`"resultType":"complete"`)) {
		t.Fatalf("MCP list_services did not reflect REST upsert: %d %s", rec.Code, rec.Body.String())
	}

	// MCP update (audited as mcp/updated) and MCP forbidden host (audited as mcp/rejected).
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{`+modernMeta+`,"name":"homelab_upsert_service","arguments":{"externalKey":"app:t4","ip":"192.0.2.50","port":3773,"proto":"http","name":"T4 Code Updated"}}}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("MCP-Protocol-Version", mcp.ModernProtocolVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "homelab_upsert_service")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`\"outcome\":\"updated\"`)) {
		t.Fatalf("MCP update failed: %d %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{`+modernMeta+`,"name":"homelab_upsert_service","arguments":{"hostKind":"gateway","port":8080,"proto":"http","name":"Denied MCP"}}}`))
	req.RemoteAddr = "192.0.2.50:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("MCP-Protocol-Version", mcp.ModernProtocolVersion)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", "homelab_upsert_service")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"isError":true`)) {
		t.Fatalf("MCP forbidden upsert want tool error: %d %s", rec.Code, rec.Body.String())
	}

	// Log in as console admin to get a real session cookie, then create unassigned -> bind (console/bound) -> delete (console/deleted).
	loginReq := httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/auth/login", bytes.NewBufferString(`{"password":"AdminPass!2026"}`))
	loginReq.RemoteAddr = "192.0.2.50:54321"
	loginReq.Host = "homelab.example"
	loginReq.Header.Set("X-Forwarded-Proto", "https")
	loginReq.Header.Set("Origin", "https://homelab.example")
	loginRec := httptest.NewRecorder()
	handler.ServeHTTP(loginRec, loginReq)
	adminCookies := loginRec.Result().Cookies()
	if loginRec.Code != http.StatusOK || len(adminCookies) == 0 {
		t.Fatalf("console login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	attachAdmin := func(r *http.Request) {
		r.RemoteAddr = "192.0.2.50:54321"
		r.Host = "homelab.example"
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Origin", "https://homelab.example")
		for _, ck := range adminCookies {
			r.AddCookie(ck)
		}
	}

	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services", bytes.NewBufferString(`{"ip":"192.0.2.88","port":9090,"proto":"http","name":"Pending Bind"}`))
	attachAdmin(req)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var createdPending struct {
		Service registry.ResolvedService `json:"service"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &createdPending) != nil || createdPending.Service.ID == "" {
		t.Fatalf("console unassigned create failed: %d %s", rec.Code, rec.Body.String())
	}

	bindBody := `{"id":"` + createdPending.Service.ID + `","hostKind":"gateway","expectedRevision":1}`
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services/bind", bytes.NewBufferString(bindBody))
	attachAdmin(req)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("console bind failed: %d %s", rec.Code, rec.Body.String())
	}

	delBody := `{"id":"` + createdPending.Service.ID + `","expectedRevision":2}`
	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services/delete", bytes.NewBufferString(delBody))
	attachAdmin(req)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("console delete failed: %d %s", rec.Code, rec.Body.String())
	}

	// Flush async audit queue and verify full REST + MCP + Console audit matrix without leaking secret.
	cancel()
	<-a.toolbox().audit.stopped
	page := a.toolbox().audit.query(ops.AuditQuery{Since: 0, Until: time.Now().Add(time.Minute).UnixMilli(), Limit: 50})
	seenTuples := map[string]bool{}
	for _, ev := range page.Events {
		tuple := ev.Fields["source"] + ":" + ev.Fields["action"] + ":" + ev.Fields["result"]
		seenTuples[tuple] = true
		if bytes.Contains([]byte(ev.Summary), []byte(secret)) {
			t.Fatalf("audit summary leaked token secret")
		}
	}
	wantTuples := []string{
		"rest:upsert:created",
		"rest:upsert:unchanged",
		"rest:upsert:rejected",
		"mcp:homelab_upsert_service:updated",
		"mcp:homelab_upsert_service:rejected",
		"console:upsert:created",
		"console:bind:bound",
		"console:delete:deleted",
	}
	for _, want := range wantTuples {
		if !seenTuples[want] {
			t.Fatalf("missing audited tuple %q in %+v", want, seenTuples)
		}
	}
}

func TestCollectionPipelinePreservesIPConflictAsHTTP409(t *testing.T) {
	dir := t.TempDir()
	site := config.Default()
	site.LANSubnet = "192.0.2.0/24"
	site.GatewayIP = "192.0.2.1"
	site.AllowedHosts = []string{"homelab.example"}
	site.Normalize()

	prevSite := activeSite()
	setActiveSite(site)
	defer setActiveSite(prevSite)

	authCfg, err := auth.BuildConfig("AdminPass!2026", nil)
	if err != nil {
		t.Fatal(err)
	}
	rawAuth, _ := json.Marshal(authCfg)
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), rawAuth, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	a := &Agent{
		life: agentLifecycle{ctx: ctx, site: site, cfg: Config{DataDir: dir}},
		sub: agentSubsystems{
			auth:     newAuthManager(dir),
			services: registry.NewStore(dir),
		},
		clients: agentClientIdentity{
			aliases:     map[string]string{},
			ipToName:    map[string]string{},
			ipToMac:     map[string]string{},
			macToIPv4:   map[string]string{},
			ipConflicts: map[string]bool{},
		},
	}
	defer func() {
		cancel()
		a.life.workers.Wait()
	}()

	// Case 1: Two leased MACs with distinct DHCP IPs where live IPv4 neighbor table shows MAC B claiming MAC A's IP.
	byMAC := map[string]*ClientTelemetry{
		"02:00:00:00:01:11": {MAC: "02:00:00:00:01:11", IP: "192.0.2.50", Hostname: "host-a", Online: true, Band: "wired"},
		"02:00:00:00:01:22": {MAC: "02:00:00:00:01:22", IP: "192.0.2.60", Hostname: "host-b", Online: true, Band: "wired"},
	}
	neighOut := "192.0.2.50 lladdr 02:00:00:00:01:22 REACHABLE\n192.0.2.60 lladdr 02:00:00:00:01:22 STALE\n"
	reach, failed, ipClaims := mergeIPv4NeighborLines(neighOut, byMAC, nil, nil, map[string]int{"192.0.2.50": 2}, site)
	nextConflicts := detectIPConflicts(byMAC, ipClaims)
	if !nextConflicts["192.0.2.50"] {
		t.Fatalf("expected neighbor-vs-DHCP IP conflict for 192.0.2.50, got %+v", nextConflicts)
	}
	bestByIP := selectBestClientsByIP(byMAC, nil, map[string]bool{"02:00:00:00:01:11": true, "02:00:00:00:01:22": true}, reach, failed)
	_, nextIPToName, nextIPToMac, nextMacToIPv4 := buildClientsAndIPv4Maps(a, byMAC, bestByIP, nil, nil, reach)
	applyIPv6NeighborsAndSwap(a, byMAC, nextIPToName, nextIPToMac, nextMacToIPv4, nextConflicts)

	parsedAuth := a.sub.auth.currentConfig(time.Now())
	_, secret, err := a.sub.auth.mgr().CreateToken(parsedAuth, "SyncAgent", []string{auth.ScopeRegistryWrite}, nil, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services", bytes.NewBufferString(`{"ip":"192.0.2.50","port":8080,"proto":"http","name":"Conflict Service"}`))
	req.RemoteAddr = "192.0.2.10:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("neighbor-vs-DHCP conflicting IP want HTTP 409, got %d: %s", rec.Code, rec.Body.String())
	}

	// Case 2: Two MACs with the exact same IP in byMAC before selectBestClientsByIP deduplicates them.
	byMACDup := map[string]*ClientTelemetry{
		"02:00:00:00:01:11": {MAC: "02:00:00:00:01:11", IP: "192.0.2.51", Hostname: "host-a", Online: true, Band: "wired"},
		"02:00:00:00:01:22": {MAC: "02:00:00:00:01:22", IP: "192.0.2.51", Hostname: "host-b", Online: true, Band: "wired"},
	}
	nextConflictsDup := detectIPConflicts(byMACDup)
	bestDup := selectBestClientsByIP(byMACDup, nil, map[string]bool{"02:00:00:00:01:11": true}, map[string]bool{"02:00:00:00:01:11": true}, nil)
	_, ipNames2, ipMacs2, macV42 := buildClientsAndIPv4Maps(a, byMACDup, bestDup, nil, nil, map[string]bool{"02:00:00:00:01:11": true})
	applyIPv6NeighborsAndSwap(a, byMACDup, ipNames2, ipMacs2, macV42, nextConflictsDup)

	req = httptest.NewRequest(http.MethodPost, "https://homelab.example/api/v1/services", bytes.NewBufferString(`{"ip":"192.0.2.51","port":8080,"proto":"http","name":"Conflict Service 2"}`))
	req.RemoteAddr = "192.0.2.10:54321"
	req.Host = "homelab.example"
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("Authorization", "Bearer "+secret)
	rec = httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict {
		t.Fatalf("duplicate DHCP IP want HTTP 409, got %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAIOverviewPortsAndWANRateFreshness(t *testing.T) {
	now := time.Now()
	a := &Agent{
		cache: agentTelemetryCaches{
			cachedSystem: SystemTelemetry{Host: "HomeLab Gateway", WanOnline: true},
			cachedPorts: []PortTelemetry{
				{ID: "eth0", WAN: true, Status: "up-2.5g"},
				{ID: "eth1", Status: "up-1g"},
				{ID: "eth2", Status: "down"},
			},
		},
		rates: agentRateState{
			prevPortSamples: make(map[string]prevPortState),
			// Stale sample (60s old) must be omitted.
			wanRates: []RateSample{{At: now.Add(-60 * time.Second).UnixMilli(), Up: 1000000, Down: 2000000}},
		},
	}

	ov := (aiBackend{a}).Overview(context.Background())
	if ov.PortsUp != 2 || ov.PortsTotal != 3 {
		t.Fatalf("portsUp want 2 of 3, got %d of %d", ov.PortsUp, ov.PortsTotal)
	}
	if ov.WANUpMbps != nil || ov.WANDownMbps != nil {
		t.Fatalf("stale wanRates should be omitted, got up=%v down=%v", ov.WANUpMbps, ov.WANDownMbps)
	}

	// Restored pending sample even if recent must also be omitted until live delta arrives.
	a.rates.wanRates = []RateSample{{At: now.Add(-2 * time.Second).UnixMilli(), Up: 1000000, Down: 2000000}}
	a.rates.wanRatePending = true
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps != nil || ov.WANDownMbps != nil {
		t.Fatalf("pending restored wanRates should be omitted, got up=%v down=%v", ov.WANUpMbps, ov.WANDownMbps)
	}

	// Fresh live sample is included when eth0 is up.
	a.rates.wanRatePending = false
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps == nil || ov.WANDownMbps == nil || *ov.WANUpMbps != 8 || *ov.WANDownMbps != 16 {
		t.Fatalf("fresh live wanRates want 8/16 Mbps, got up=%v down=%v", ov.WANUpMbps, ov.WANDownMbps)
	}

	// Disconnected eth0 with recent sample must omit WAN rates immediately.
	a.cache.cachedPorts = []PortTelemetry{{ID: "eth0", WAN: true, Status: "down"}}
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.PortsUp != 0 || ov.WANUpMbps != nil || ov.WANDownMbps != nil {
		t.Fatalf("down eth0 must omit WAN rates, got portsUp=%d up=%v down=%v", ov.PortsUp, ov.WANUpMbps, ov.WANDownMbps)
	}

	// Exercise live applyPortReads transitions: baseline -> delta -> link down -> vanish -> re-baseline -> live delta.
	t0 := time.Now().Add(-3 * time.Second)
	applyPortReads(a, []rawPortRead{{name: "eth0", state: "up", speed: 2500, speedOK: true, rxB: 1000, rxOK: true, txB: 500, txOK: true, sampleAt: t0}}, map[string]bool{"eth0": true}, t0, gw.WANStatus{Device: "eth0"})
	if !a.rates.wanRatePending {
		t.Fatalf("first eth0 baseline sample must stay pending")
	}
	t1 := t0.Add(2 * time.Second)
	applyPortReads(a, []rawPortRead{{name: "eth0", state: "up", speed: 2500, speedOK: true, rxB: 1000 + 4_000_000, rxOK: true, txB: 500 + 2_000_000, txOK: true, sampleAt: t1}}, map[string]bool{"eth0": true}, t1, gw.WANStatus{Device: "eth0"})
	if a.rates.wanRatePending {
		t.Fatalf("valid eth0 delta should clear wanRatePending")
	}
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps == nil || ov.WANDownMbps == nil {
		t.Fatalf("expected live WAN rates after valid delta")
	}
	// Link down clears availability immediately.
	t2 := t1.Add(time.Second)
	applyPortReads(a, []rawPortRead{{name: "eth0", state: "down", sampleAt: t2}}, map[string]bool{"eth0": true}, t2, gw.WANStatus{Device: "eth0"})
	if !a.rates.wanRatePending {
		t.Fatalf("eth0 down must set wanRatePending=true")
	}
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps != nil || ov.WANDownMbps != nil {
		t.Fatalf("expected omitted WAN rates while eth0 down")
	}
	// Interface vanishes -> stays pending.
	applyPortReads(a, nil, map[string]bool{}, t2.Add(time.Second), gw.WANStatus{Device: "eth0"})
	if !a.rates.wanRatePending {
		t.Fatalf("missing eth0 must set wanRatePending=true")
	}
	// Reconnect first sample only re-baselines -> still pending and omitted.
	t3 := time.Now().Add(-2 * time.Second)
	applyPortReads(a, []rawPortRead{{name: "eth0", state: "up", speed: 2500, speedOK: true, rxB: 10_000, rxOK: true, txB: 5_000, txOK: true, sampleAt: t3}}, map[string]bool{"eth0": true}, t3, gw.WANStatus{Device: "eth0"})
	if !a.rates.wanRatePending {
		t.Fatalf("eth0 reconnect baseline must stay pending")
	}
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps != nil || ov.WANDownMbps != nil {
		t.Fatalf("expected omitted WAN rates on reconnect baseline")
	}
	// Second sample after reconnect produces valid live delta.
	t4 := t3.Add(2 * time.Second)
	applyPortReads(a, []rawPortRead{{name: "eth0", state: "up", speed: 2500, speedOK: true, rxB: 10_000 + 2_000_000, rxOK: true, txB: 5_000 + 1_000_000, txOK: true, sampleAt: t4}}, map[string]bool{"eth0": true}, t4, gw.WANStatus{Device: "eth0"})
	if a.rates.wanRatePending {
		t.Fatalf("eth0 second sample after reconnect should clear wanRatePending")
	}
	ov = (aiBackend{a}).Overview(context.Background())
	if ov.WANUpMbps == nil || ov.WANDownMbps == nil {
		t.Fatalf("expected live WAN rates after reconnect delta")
	}
}

func TestAllowedHostsEnforcedAcrossDevicesAndServices(t *testing.T) {
	dir := t.TempDir()
	site := config.Default()
	site.LANSubnet = "192.0.2.0/24"
	site.GatewayIP = "192.0.2.1"
	site.AllowedHosts = []string{"homelab.example"}
	site.Normalize()

	prevSite := activeSite()
	setActiveSite(site)
	defer setActiveSite(prevSite)

	authCfg, err := auth.BuildConfig("AdminPass!2026", nil)
	if err != nil {
		t.Fatal(err)
	}
	rawAuth, _ := json.Marshal(authCfg)
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), rawAuth, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Agent{
		life: agentLifecycle{ctx: ctx, site: site, cfg: Config{DataDir: dir}},
		sub: agentSubsystems{
			auth:     newAuthManager(dir),
			services: registry.NewStore(dir),
		},
		clients: agentClientIdentity{
			aliases:     map[string]string{"02:00:00:00:01:11": "Host A", "02:00:00:00:01:22": "Host B"},
			ipToName:    map[string]string{"192.0.2.50": "Host A", "192.0.2.60": "Host B"},
			ipToMac:     map[string]string{"192.0.2.50": "02:00:00:00:01:11", "192.0.2.60": "02:00:00:00:01:22"},
			macToIPv4:   map[string]string{"02:00:00:00:01:11": "192.0.2.50", "02:00:00:00:01:22": "192.0.2.60"},
			ipConflicts: map[string]bool{},
		},
		cache: agentTelemetryCaches{
			cachedSystem: SystemTelemetry{Host: "HomeLab Gateway", WanOnline: true},
			cachedClients: []ClientTelemetry{
				{MAC: "02:00:00:00:01:11", IP: "192.0.2.50", Hostname: "host-a", Alias: "Host A", Online: true, Band: "wired"},
				{MAC: "02:00:00:00:01:22", IP: "192.0.2.60", Hostname: "host-b", Alias: "Host B", Online: true, Band: "wired"},
			},
		},
	}

	parsed := a.sub.auth.currentConfig(time.Now())
	if err := a.sub.auth.mgr().SetMCPEnabled(parsed, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	_, allSec, err := a.sub.auth.mgr().CreateToken(parsed, "All", []string{auth.ScopeRead}, nil, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, gwSec, err := a.sub.auth.mgr().CreateToken(parsed, "GWOnly", []string{auth.ScopeRead}, []string{auth.HostScopeGateway}, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, devSec, err := a.sub.auth.mgr().CreateToken(parsed, "DevAOnly", []string{auth.ScopeRead}, []string{"02:00:00:00:01:11"}, 30, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	handler := a.routes()
	const modernMeta = `"_meta":{"io.modelcontextprotocol/protocolVersion":"2026-07-28","io.modelcontextprotocol/clientCapabilities":{}}`

	getDevicesREST := func(tok string) int {
		req := httptest.NewRequest(http.MethodGet, "https://homelab.example/api/v1/ai/devices", nil)
		req.RemoteAddr = "192.0.2.10:54321"
		req.Host = "homelab.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out struct {
			Total int `json:"total"`
		}
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("REST ai/devices failed: %d %s", rec.Code, rec.Body.String())
		}
		return out.Total
	}
	callMCPTool := func(tok, tool, argsJSON string) (int, string) {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{` + modernMeta + `,"name":"` + tool + `","arguments":` + argsJSON + `}}`
		req := httptest.NewRequest(http.MethodPost, "https://homelab.example/mcp", bytes.NewBufferString(body))
		req.RemoteAddr = "192.0.2.10:54321"
		req.Host = "homelab.example"
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("MCP-Protocol-Version", mcp.ModernProtocolVersion)
		req.Header.Set("Mcp-Method", "tools/call")
		req.Header.Set("Mcp-Name", tool)
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}

	// REST ai/devices enforces allowedHosts identically.
	if got := getDevicesREST(allSec); got != 2 {
		t.Fatalf("unrestricted REST ai/devices want 2, got %d", got)
	}
	if got := getDevicesREST(gwSec); got != 0 {
		t.Fatalf("gateway-only REST ai/devices want 0, got %d", got)
	}
	if got := getDevicesREST(devSec); got != 1 {
		t.Fatalf("device-scoped REST ai/devices want 1, got %d", got)
	}

	// MCP homelab_list_devices enforces allowedHosts.
	if code, body := callMCPTool(gwSec, "homelab_list_devices", `{}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`\"total\":0`)) {
		t.Fatalf("gateway-only MCP list_devices want total 0, got %d %s", code, body)
	}
	if code, body := callMCPTool(devSec, "homelab_list_devices", `{}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`\"total\":1`)) || bytes.Contains([]byte(body), []byte("02:00:00:00:01:22")) {
		t.Fatalf("device-scoped MCP list_devices leaked or miscounted: %d %s", code, body)
	}

	// MCP homelab_get_device enforces allowedHosts for gateway, MAC, and IP lookups.
	if code, body := callMCPTool(gwSec, "homelab_get_device", `{"gateway":true}`); code != http.StatusOK || bytes.Contains([]byte(body), []byte(`"isError":true`)) {
		t.Fatalf("gateway-only token should read gateway: %d %s", code, body)
	}
	if code, body := callMCPTool(gwSec, "homelab_get_device", `{"mac":"02:00:00:00:01:11"}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"isError":true`)) || !bytes.Contains([]byte(body), []byte("host_forbidden")) {
		t.Fatalf("gateway-only token must be denied device MAC: %d %s", code, body)
	}
	if code, body := callMCPTool(gwSec, "homelab_get_device", `{"ip":"192.0.2.50"}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"isError":true`)) || !bytes.Contains([]byte(body), []byte("host_forbidden")) {
		t.Fatalf("gateway-only token must be denied device IP: %d %s", code, body)
	}
	if code, body := callMCPTool(devSec, "homelab_get_device", `{"mac":"02:00:00:00:01:11"}`); code != http.StatusOK || bytes.Contains([]byte(body), []byte(`"isError":true`)) {
		t.Fatalf("device-scoped token should read its own device: %d %s", code, body)
	}
	if code, body := callMCPTool(devSec, "homelab_get_device", `{"gateway":true}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"isError":true`)) || !bytes.Contains([]byte(body), []byte("host_forbidden")) {
		t.Fatalf("device-scoped token must be denied gateway: %d %s", code, body)
	}
	if code, body := callMCPTool(devSec, "homelab_get_device", `{"ip":"192.0.2.60"}`); code != http.StatusOK || !bytes.Contains([]byte(body), []byte(`"isError":true`)) || !bytes.Contains([]byte(body), []byte("host_forbidden")) {
		t.Fatalf("device-scoped token must be denied other device IP: %d %s", code, body)
	}
}
