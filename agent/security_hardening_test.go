package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/config"
	"homelab-agent/internal/httpx"
	"homelab-agent/internal/mcp"
)

func setupHardeningAgent(t *testing.T, publicSpeed bool) (*Agent, string, http.Handler) {
	t.Helper()
	site := installTestSite(t)
	site.PublicSpeedHost = publicSpeed
	site.Normalize()

	dir := t.TempDir()
	cfg, err := auth.BuildConfig("AdminPass!2026", []auth.WhitelistEntry{
		{MAC: "02:00:00:00:01:10", Label: "TrustedPhone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.WhitelistTailscaleIPs = []auth.WhitelistTailscaleEntry{
		{IP: "100.64.0.10", Label: "TrustedTS"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	a := &Agent{
		life: agentLifecycle{cfg: Config{DataDir: dir, StaticDir: dir}, site: site, ctx: ctx, cancel: cancel},
		sub: agentSubsystems{
			auth:    newAuthManager(dir),
			traffic: NewTrafficCollector(dir),
		},
	}
	a.toolbox()
	t.Cleanup(func() {
		cancel()
		a.life.workers.Wait()
	})
	return a, cfg.ProxySecretHex, a.routes()
}

func loginCookie(t *testing.T, h http.Handler, host, clientIP, proxySecret, password string) *http.Cookie {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"password": password})
	req := httptest.NewRequest(http.MethodPost, "https://"+host+"/api/v1/auth/login", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:45678"
	req.Host = host
	req.Header.Set("Origin", "https://"+host)
	req.Header.Set("X-Forwarded-For", clientIP)
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set(auth.ProxyHeaderName, proxySecret)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			return c
		}
	}
	t.Fatal("login response missing session cookie")
	return nil
}

func TestSystemBackupHardening(t *testing.T) {
	binDir := t.TempDir()
	rhcWriteStubBin(t, binDir, "sysupgrade", `dd if=/dev/zero bs=2048 count=1 2>/dev/null`)
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	a, proxySecret, h := setupHardeningAgent(t, false)
	cookie := loginCookie(t, h, "console.example", "192.0.2.50", proxySecret, "AdminPass!2026")

	makeReq := func(method, origin, body, confirmTok string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "https://console.example/api/v1/system/backup", strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "console.example"
		req.Header.Set("X-Forwarded-For", "192.0.2.50")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.ProxyHeaderName, proxySecret)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if confirmTok != "" {
			req.Header.Set("X-HL-Confirm", confirmTok)
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := makeReq(http.MethodGet, "", "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET backup want 405, got %d", rec.Code)
	}
	if rec := makeReq(http.MethodPost, "https://evil.example", `{"currentPassword":"AdminPass!2026"}`, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST backup want 403, got %d", rec.Code)
	}
	if rec := makeReq(http.MethodPost, "https://console.example", `{}`, ""); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty password POST backup want 400, got %d", rec.Code)
	}
	if rec := makeReq(http.MethodPost, "https://console.example", `{"currentPassword":"wrong"}`, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("wrong password POST backup want 403, got %d", rec.Code)
	}
	if rec := makeReq(http.MethodPost, "https://console.example", `{"currentPassword":"AdminPass!2026"}`, ""); rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("missing confirm token POST backup want 428, got %d", rec.Code)
	}
	tok, ok := a.toolbox().confirm.issue("system.backup", "router", "192.0.2.50", time.Now().Add(-time.Second))
	if !ok {
		t.Fatal("failed to issue backup confirm token")
	}
	if rec := makeReq(http.MethodPost, "https://console.example", `{"currentPassword":"AdminPass!2026"}`, tok); rec.Code != http.StatusOK || rec.Body.Len() != 2048 {
		t.Fatalf("valid POST backup want 200 (2048B), got %d len=%d (%s)", rec.Code, rec.Body.Len(), rec.Body.String())
	}

	// Verify direct non-cookie whitelist call to handleSystemBackup is also refused with 403.
	mux := http.NewServeMux()
	(systemRoutes{a}).register(mux)
	wlReq := httptest.NewRequest(http.MethodPost, "/api/v1/system/backup", strings.NewReader(`{"currentPassword":"AdminPass!2026"}`))
	wlReq = wlReq.WithContext(auth.WithDecision(wlReq.Context(), auth.Decision{Authenticated: true, AuthEnabled: true, Method: "whitelist"}))
	wlRec := httptest.NewRecorder()
	mux.ServeHTTP(wlRec, wlReq)
	if wlRec.Code != http.StatusForbidden {
		t.Fatalf("whitelist backup handler want 403, got %d", wlRec.Code)
	}
}

func TestWhitelistStepUpEnforcement(t *testing.T) {
	site := installTestSite(t)
	dir := t.TempDir()
	cfg, err := auth.BuildConfig("AdminPass!2026", []auth.WhitelistEntry{
		{MAC: "02:00:00:00:01:10", Label: "TrustedPhone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg.WhitelistTailscaleIPs = []auth.WhitelistTailscaleEntry{
		{IP: "100.64.0.10", Label: "TrustedTS"},
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := auth.NewManager(dir)
	var audits int
	deps := auth.Deps{
		SiteConfig: func() *config.SiteConfig { return site },
		LookupMAC: func(ip string) string {
			if ip == "192.0.2.10" {
				return "02:00:00:00:01:10"
			}
			return ""
		},
		RecordAudit: func(category, level, _ string, _ map[string]string) {
			if category == "security" && level == "warn" {
				audits++
			}
		},
	}
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux, deps)
	okHandler := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}
	sensitive := []string{
		"/api/v1/system/crontab",
		"/api/v1/system/backup",
		"/api/v1/system/port-forwards",
		"/api/v1/system/samba-shares",
		"/api/v1/files/mkdir",
		"/api/v1/files/upload",
		"/api/v1/files/delete",
		"/api/v1/files/batch-rename",
		"/api/v1/notify",
		"/api/v1/notify/config",
	}
	for _, p := range sensitive {
		mux.HandleFunc(p, okHandler)
	}
	h := mgr.Middleware(mux, deps)

	for _, clientIP := range []string{"192.0.2.10", "100.64.0.10"} {
		for _, p := range sensitive {
			req := httptest.NewRequest(http.MethodPost, "https://console.example"+p, nil)
			req.RemoteAddr = "127.0.0.1:41234"
			req.Header.Set("X-Forwarded-For", clientIP)
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set(auth.ProxyHeaderName, cfg.ProxySecretHex)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("whitelist %s POST %s want 403, got %d", clientIP, p, rec.Code)
			}
		}
		cookie := loginCookie(t, h, "console.example", clientIP, cfg.ProxySecretHex, "AdminPass!2026")
		for _, p := range sensitive {
			req := httptest.NewRequest(http.MethodPost, "https://console.example"+p, nil)
			req.RemoteAddr = "127.0.0.1:41234"
			req.Header.Set("X-Forwarded-For", clientIP)
			req.Header.Set("X-Forwarded-Proto", "https")
			req.Header.Set(auth.ProxyHeaderName, cfg.ProxySecretHex)
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("cookie step-up %s POST %s want 200, got %d", clientIP, p, rec.Code)
			}
		}
	}
	if audits != len(sensitive)*2 {
		t.Fatalf("expected %d security warn audits, got %d", len(sensitive)*2, audits)
	}
}

func TestLoopbackSpoofedProxyHeadersStripped(t *testing.T) {
	site := installTestSite(t)
	dir := t.TempDir()
	cfg, err := auth.BuildConfig("AdminPass!2026", nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	mgr := auth.NewManager(dir)
	var seenIP, seenProto string
	h := securityMiddlewareWithAuth(mgr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenIP = httpx.ClientIP(r)
		seenProto = r.Header.Get("X-Forwarded-Proto")
		w.WriteHeader(http.StatusOK)
	}))
	for _, peer := range []struct{ addr, wantIP string }{
		{"127.0.0.1:50001", "127.0.0.1"},
		{"[::1]:50002", "::1"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+site.AllowedHosts[0]+"/api/v1/health", nil)
		req.RemoteAddr = peer.addr
		req.Host = site.AllowedHosts[0]
		req.Header.Set("X-Forwarded-For", "192.0.2.99")
		req.Header.Set("X-Forwarded-Proto", "https")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("unexpected status %d", rec.Code)
		}
		if seenIP != peer.wantIP || seenProto != "" {
			t.Fatalf("spoofed header leaked for %s: ip=%q proto=%q", peer.addr, seenIP, seenProto)
		}
	}

	// Valid X-HL-Proxy preserves forwarded IP and proto.
	okReq := httptest.NewRequest(http.MethodGet, "https://"+site.AllowedHosts[0]+"/api/v1/health", nil)
	okReq.RemoteAddr = "127.0.0.1:50003"
	okReq.Host = site.AllowedHosts[0]
	okReq.Header.Set("X-Forwarded-For", "192.0.2.42")
	okReq.Header.Set("X-Forwarded-Proto", "https")
	okReq.Header.Set(auth.ProxyHeaderName, cfg.ProxySecretHex)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, okReq)
	if seenIP != "192.0.2.42" || seenProto != "https" {
		t.Fatalf("valid proxy header not preserved: ip=%q proto=%q", seenIP, seenProto)
	}
}

func TestPublicSpeedHostDefaultClosedAndSharedBucket(t *testing.T) {
	_, _, hClosed := setupHardeningAgent(t, false)
	req := httptest.NewRequest(http.MethodGet, "http://speed.example/api/v1/speed-history", nil)
	req.RemoteAddr = "192.0.2.77:55555"
	req.Host = "speed.example"
	rec := httptest.NewRecorder()
	hClosed.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("speed.example with publicSpeedHost=false want 401, got %d", rec.Code)
	}

	_, _, hOpen := setupHardeningAgent(t, true)
	reqOpen := httptest.NewRequest(http.MethodGet, "http://speed.example/api/v1/speed-history", nil)
	reqOpen.RemoteAddr = "192.0.2.77:55555"
	reqOpen.Host = "speed.example"
	recOpen := httptest.NewRecorder()
	hOpen.ServeHTTP(recOpen, reqOpen)
	if recOpen.Code != http.StatusOK {
		t.Fatalf("speed.example with publicSpeedHost=true want 200, got %d", recOpen.Code)
	}

	// Shared rate limit bucket across POST /api/v1/speedtest and GET /api/v1/speedtest/stream.
	mw := securityMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	r1 := httptest.NewRequest(http.MethodPost, "/api/v1/speedtest", nil)
	r1.RemoteAddr = "192.0.2.88:44444"
	r1.Host = "speed.example"
	r1.Header.Set("Origin", "http://speed.example")
	rec1 := httptest.NewRecorder()
	mw.ServeHTTP(rec1, r1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("first POST speedtest want 200, got %d", rec1.Code)
	}
	r2 := httptest.NewRequest(http.MethodGet, "/api/v1/speedtest/stream", nil)
	r2.RemoteAddr = "192.0.2.88:44445"
	r2.Host = "speed.example"
	r2.Header.Set("Sec-Fetch-Site", "same-origin")
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, r2)
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("subsequent GET speedtest/stream should share bucket and return 429, got %d", rec2.Code)
	}
}

func TestReservedGatewayPortsExpanded(t *testing.T) {
	for _, port := range []int{1080, 7890, 7891, 7892, 8443, 8444, 9090, 41641, 41642, 41643, 41644, 41645} {
		if rp, blocked := hitsReservedGatewayPort(port, port); !blocked || rp != port {
			t.Fatalf("expected port %d to be reserved, got blocked=%v rp=%d", port, blocked, rp)
		}
	}
}

func TestSambaPathSymlinkSecondaryAndAncestor(t *testing.T) {
	tmp := t.TempDir()
	primary := filepath.Join(tmp, "primary")
	secondary := filepath.Join(tmp, "secondary")
	outside := filepath.Join(tmp, "outside")
	for _, d := range []string{primary, secondary, outside} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prev := activeSite()
	site := &config.SiteConfig{
		StorageMounts: config.StorageMountsConfig{
			PrimaryMount:   primary,
			SecondaryMount: secondary,
			RouterDataDir:  filepath.Join(primary, "agent"),
		},
	}
	site.Normalize()
	setActiveSite(site)
	t.Cleanup(func() { setActiveSite(prev) })

	if err := os.Symlink(outside, filepath.Join(secondary, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "missing"), filepath.Join(secondary, "dangling")); err != nil {
		t.Fatal(err)
	}
	if _, err := validateSambaPath(filepath.Join(secondary, "escape-dir"), true); err == nil {
		t.Fatal("expected secondary symlink escape to be rejected")
	}
	if _, err := validateSambaPath(filepath.Join(secondary, "escape-dir", "not-created-yet"), true); err == nil {
		t.Fatal("expected nonexistent leaf under symlinked ancestor to be rejected")
	}
	if _, err := validateSambaPath(filepath.Join(secondary, "dangling"), true); err == nil {
		t.Fatal("expected dangling symlink to be rejected")
	}
	if _, err := validateSambaPath(filepath.Join(secondary, "new-folder"), true); err != nil {
		t.Fatalf("expected safe nonexistent dir inside secondary to pass, got %v", err)
	}
}

func TestWirelessSSHAndMCPHostnameHardening(t *testing.T) {
	prev := activeSite()
	t.Cleanup(func() { setActiveSite(prev) })

	badSite := &config.SiteConfig{
		APNodes: []config.APNode{{ID: "ap1", SSHHost: "-oProxyCommand=bad", SSHUser: "root"}},
	}
	badSite.Normalize()
	if got := badSite.PrimaryAPSSHTarget(); got != "" {
		t.Fatalf("expected dash-prefixed SSH host rejected, got %q", got)
	}
	badUserSite := &config.SiteConfig{
		APNodes: []config.APNode{{ID: "ap1", SSHHost: "192.0.2.2", SSHUser: "-admin"}},
	}
	badUserSite.Normalize()
	if got := badUserSite.PrimaryAPSSHTarget(); got != "" {
		t.Fatalf("expected dash-prefixed SSH user rejected, got %q", got)
	}

	okSite := &config.SiteConfig{
		APNodes: []config.APNode{{ID: "ap1", SSHHost: "192.0.2.2", SSHUser: "admin", SSHKeyPath: filepath.Join(t.TempDir(), "k")}},
	}
	okSite.Normalize()
	setActiveSite(okSite)
	args := apSSHArgs("echo ok", 2)
	hasPlusRSA := false
	hasDashDash := false
	for i, arg := range args {
		if arg == "HostKeyAlgorithms=+ssh-rsa" {
			hasPlusRSA = true
		}
		if arg == "--" && i+1 < len(args) && args[i+1] == "admin@192.0.2.2" {
			hasDashDash = true
		}
	}
	if !hasPlusRSA || !hasDashDash {
		t.Fatalf("expected HostKeyAlgorithms=+ssh-rsa and -- before target in %v", args)
	}

	rawName := "phone\r\n\t\x00\u2028\u2029-" + strings.Repeat("a", 80)
	clean := mcp.SanitizeDeviceHostname(rawName)
	if strings.ContainsAny(clean, "\r\n\t\x00\u2028\u2029") {
		t.Fatalf("sanitized hostname still has control chars: %q", clean)
	}
	if utf8.RuneCountInString(clean) != 63 {
		t.Fatalf("sanitized hostname rune len = %d, want 63", utf8.RuneCountInString(clean))
	}
}

func TestSharedStorageHardLockoutDefaultClosed(t *testing.T) {
	a, proxySecret, h := setupHardeningAgent(t, false)
	if a.siteConfig().SharedStorageEnabled() {
		t.Fatal("expected EnableSharedStorage to default to false")
	}
	cookie := loginCookie(t, h, "console.example", "192.0.2.50", proxySecret, "AdminPass!2026")

	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/v1/files/roots", ""},
		{http.MethodGet, "/api/v1/files/list?root=nvme&path=/", ""},
		{http.MethodGet, "/api/v1/files/raw?root=nvme&path=/test.txt", ""},
		{http.MethodPost, "/api/v1/files/mkdir", `{"root":"nvme","dir":"/","name":"x"}`},
		{http.MethodPost, "/api/v1/files/upload?root=nvme&dir=/", ""},
		{http.MethodPost, "/api/v1/files/delete", `{"root":"nvme","dir":"/","names":["x"]}`},
		{http.MethodPost, "/api/v1/files/move", `{"root":"nvme","fromDir":"/","toDir":"/sub","names":["x"]}`},
		{http.MethodPost, "/api/v1/files/batch-rename", `{"root":"nvme","dir":"/","items":[{"from":"a","to":"b"}]}`},
		{http.MethodGet, "/api/v1/system/samba-shares", ""},
		{http.MethodPost, "/api/v1/system/samba-shares", `{"action":"delete","id":"hl_smb_1"}`},
		{http.MethodGet, "/api/v1/system/hd-idle", ""},
		{http.MethodPost, "/api/v1/system/hd-idle", `{"enabled":true,"idleMinutes":15}`},
		{http.MethodGet, "/api/v1/tools/storage/wake", ""},
		{http.MethodGet, "/api/v1/tools/storage/samba", ""},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, "https://console.example"+tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "console.example"
		req.Header.Set("X-Forwarded-For", "192.0.2.50")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.ProxyHeaderName, proxySecret)
		if tc.method == http.MethodPost {
			req.Header.Set("Origin", "https://console.example")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("authenticated %s %s with enableSharedStorage=false want 404, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Defense in depth: bare mux bypassing securityMiddleware must still return 404.
	bare := http.NewServeMux()
	(filesRoutes{a}).register(bare)
	(fileWritesRoutes{deps: agentFileWritesDeps{a}}).register(bare)
	(gatewayOpsRoutes{deps: agentGatewayDeps{a}}).register(bare)
	(toolsRoutes{a}).register(bare)
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		bare.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("bare handler %s %s with enableSharedStorage=false want 404, got %d (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Non-storage health endpoint remains reachable.
	healthReq := httptest.NewRequest(http.MethodGet, "https://console.example/api/v1/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:50000"
	healthReq.Host = "console.example"
	healthReq.Header.Set("X-Forwarded-For", "192.0.2.50")
	healthReq.Header.Set("X-Forwarded-Proto", "https")
	healthReq.Header.Set(auth.ProxyHeaderName, proxySecret)
	healthReq.AddCookie(cookie)
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health want 200, got %d", healthRec.Code)
	}
}

func TestContainersHardLockoutAndPollingDisabledByDefault(t *testing.T) {
	a, proxySecret, h := setupHardeningAgent(t, false)
	if a.siteConfig().ContainersEnabled() {
		t.Fatal("expected EnableContainers to default to false")
	}
	var dockerHits atomic.Int32
	spyClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			dockerHits.Add(1)
			return nil, http.ErrServerClosed
		}),
	}
	a.life.dockerClient = spyClient
	a.life.dockerActionClient = spyClient

	cookie := loginCookie(t, h, "console.example", "192.0.2.50", proxySecret, "AdminPass!2026")
	assertNotFoundJSON := func(label string, rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s want 404, got %d (%s)", label, rec.Code, rec.Body.String())
		}
		var payload map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatalf("%s invalid json %q: %v", label, rec.Body.String(), err)
		}
		if payload["code"] != "not_found" || payload["error"] != "not found" || payload["ok"] != false || len(payload) != 3 {
			t.Fatalf("%s unexpected payload: %s", label, rec.Body.String())
		}
	}

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/docker"},
		{http.MethodGet, "/api/v1/docker/"},
		{http.MethodGet, "/api/v1/docker/111111111111/logs"},
		{http.MethodPost, "/api/v1/docker/111111111111/start"},
		{http.MethodPost, "/api/v1/docker/111111111111/stop"},
		{http.MethodPost, "/api/v1/docker/111111111111/restart"},
		{http.MethodGet, "/api/v1/containers"},
		{http.MethodGet, "/api/v1/containers/111111111111"},
		{http.MethodPost, "/api/v1/containers/111111111111/restart"},
		{http.MethodGet, "/api/v1/tools/docker/logs/stream?id=111111111111"},
		{http.MethodGet, "/api/v1/tools/docker/history?name=caddy"},
		{http.MethodGet, "/api/v1/tools/docker/inspect?id=111111111111"},
		{http.MethodGet, "/api/v1/tools/caddy/routes"},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(tc.method, "https://console.example"+tc.path, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req.Host = "console.example"
		req.Header.Set("X-Forwarded-For", "192.0.2.50")
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set(auth.ProxyHeaderName, proxySecret)
		if tc.method == http.MethodPost {
			req.Header.Set("Origin", "https://console.example")
		} else if strings.HasSuffix(tc.path, "/stream") || strings.Contains(tc.path, "/stream?") {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		assertNotFoundJSON("authenticated "+tc.method+" "+tc.path, rec)
	}

	// Defense in depth: bare mux bypassing securityMiddleware must still return 404.
	bare := http.NewServeMux()
	(dockerRoutes{a}).register(bare)
	(toolsRoutes{a}).register(bare)
	bareCases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/docker/111111111111/logs"},
		{http.MethodPost, "/api/v1/docker/111111111111/start"},
		{http.MethodGet, "/api/v1/tools/docker/logs/stream?id=111111111111"},
		{http.MethodGet, "/api/v1/tools/docker/history?name=caddy"},
		{http.MethodGet, "/api/v1/tools/docker/inspect?id=111111111111"},
		{http.MethodGet, "/api/v1/tools/caddy/routes"},
	}
	for _, tc := range bareCases {
		rec := httptest.NewRecorder()
		bare.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		assertNotFoundJSON("bare "+tc.method+" "+tc.path, rec)
	}

	// dockerd service control must be rejected when containers are disabled.
	svcReq := httptest.NewRequest(http.MethodPost, "https://console.example/api/v1/service", strings.NewReader(`{"name":"dockerd","action":"start"}`))
	svcReq.RemoteAddr = "127.0.0.1:50000"
	svcReq.Host = "console.example"
	svcReq.Header.Set("X-Forwarded-For", "192.0.2.50")
	svcReq.Header.Set("X-Forwarded-Proto", "https")
	svcReq.Header.Set("Origin", "https://console.example")
	svcReq.Header.Set(auth.ProxyHeaderName, proxySecret)
	svcReq.AddCookie(cookie)
	svcRec := httptest.NewRecorder()
	h.ServeHTTP(svcRec, svcReq)
	if svcRec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/v1/service dockerd start with enableContainers=false want 403, got %d (%s)", svcRec.Code, svcRec.Body.String())
	}

	// Polling helpers must short-circuit without touching the Docker socket.
	if stats := a.fetchDockerStats(); len(stats) != 0 {
		t.Fatalf("expected empty docker stats when disabled, got %+v", stats)
	}
	if list := (dockerBridge{a}).readDocker(); list != nil {
		t.Fatalf("expected nil docker list when disabled, got %+v", list)
	}
	if dockerHits.Load() != 0 {
		t.Fatalf("expected zero docker socket hits when disabled, got %d", dockerHits.Load())
	}

	// AI/MCP overview must omit dockerRunning/dockerTotal when disabled.
	ov := (aiBackend{a}).Overview(context.Background())
	if ov.DockerRunning != nil || ov.DockerTotal != nil {
		t.Fatalf("expected nil Docker counts in overview, got running=%v total=%v", ov.DockerRunning, ov.DockerTotal)
	}
	rawOv, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawOv), "dockerRunning") || strings.Contains(string(rawOv), "dockerTotal") {
		t.Fatalf("overview JSON must omit dockerRunning/dockerTotal when disabled: %s", string(rawOv))
	}

	// Non-container health endpoint remains reachable.
	healthReq := httptest.NewRequest(http.MethodGet, "https://console.example/api/v1/health", nil)
	healthReq.RemoteAddr = "127.0.0.1:50000"
	healthReq.Host = "console.example"
	healthReq.Header.Set("X-Forwarded-For", "192.0.2.50")
	healthReq.Header.Set("X-Forwarded-Proto", "https")
	healthReq.Header.Set(auth.ProxyHeaderName, proxySecret)
	healthReq.AddCookie(cookie)
	healthRec := httptest.NewRecorder()
	h.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/health want 200, got %d", healthRec.Code)
	}
}
