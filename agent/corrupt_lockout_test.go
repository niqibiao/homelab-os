package main

import (
	"bytes"
	"homelab-agent/internal/config"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCtlDeviceBookCorruptBackupAndWriteLockout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control-devices.json")
	payload := []byte(`{"roles":{"02:00:00:00:00:01":"iot"},corrupt`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	book := newCtlDeviceBook(dir)
	if !book.corrupt {
		t.Fatal("expected corrupt lockout flag on ctlDeviceBook")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt control-devices.json to be renamed away, stat err=%v", err)
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 .corrupt-* backup for control-devices.json, got %v (err=%v)", backups, err)
	}
	gotBackup, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(gotBackup, payload) {
		t.Fatalf("backup content mismatch: got %q err=%v", string(gotBackup), err)
	}

	if err := book.SetRole("02:00:00:00:00:02", "iot"); err == nil {
		t.Fatal("expected SetRole to refuse overwrite while locked out")
	}
	if err := book.Trust("02:00:00:00:00:02", ""); err == nil {
		t.Fatal("expected Trust to refuse overwrite while locked out")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("control-devices.json must not be recreated while locked out, stat err=%v", err)
	}
}

func TestCtlDeviceBookOversizedBackupAndWriteLockout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "control-devices.json")
	oversized := bytes.Repeat([]byte(" "), ctlDevicesMaxSize+16)
	if err := os.WriteFile(path, oversized, 0o644); err != nil {
		t.Fatal(err)
	}

	book := newCtlDeviceBook(dir)
	if !book.corrupt {
		t.Fatal("expected oversized control-devices.json to trigger corrupt lockout")
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 .corrupt-* backup for oversized control-devices.json, got %v (err=%v)", backups, err)
	}
	if err := book.SetRole("02:00:00:00:00:03", "iot"); err == nil {
		t.Fatal("expected SetRole to refuse overwrite after oversized file lockout")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("control-devices.json must not be recreated while locked out, stat err=%v", err)
	}
}

func TestStorageUsageCacheCorruptBackupAndWriteLockout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage-cache.json")
	payload := []byte(`{"nvme:/": {bad json`)
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	cache := &usageCache{path: path}
	if _, ok := cache.get("nvme:/"); ok {
		t.Fatal("expected cache miss after corrupt usage-cache.json")
	}
	if !cache.corrupt {
		t.Fatal("expected corrupt lockout flag on usageCache")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt usage-cache.json to be renamed away, stat err=%v", err)
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 .corrupt-* backup for usage-cache.json, got %v (err=%v)", backups, err)
	}
	gotBackup, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(gotBackup, payload) {
		t.Fatalf("backup content mismatch: got %q err=%v", string(gotBackup), err)
	}

	if err := cache.put("nvme:/", usageResult{Root: "nvme", Path: "/", TotalKB: 123, ScannedAt: time.Now().UnixMilli()}); err == nil {
		t.Fatal("expected usageCache.put to refuse overwrite while locked out")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("usage-cache.json must not be recreated while locked out, stat err=%v", err)
	}
}

func TestIPVendorCorruptBackupAndSaveErrorHandling(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ip-vendors.json")
	payload := []byte(`{"192.0.2.10": corrupt`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	r := NewIPVendorResolver(dir)
	if !r.corrupt {
		t.Fatal("expected corrupt lockout flag on IPVendorResolver")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected corrupt ip-vendors.json to be renamed away, stat err=%v", err)
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 .corrupt-* backup for ip-vendors.json, got %v (err=%v)", backups, err)
	}
	gotBackup, err := os.ReadFile(backups[0])
	if err != nil || !bytes.Equal(gotBackup, payload) {
		t.Fatalf("backup content mismatch: got %q err=%v", string(gotBackup), err)
	}

	if err := r.save(); err == nil {
		t.Fatal("expected IPVendorResolver.save to refuse overwrite while locked out")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("ip-vendors.json must not be recreated while locked out, stat err=%v", err)
	}

	// Verify atomic rename / write error is surfaced rather than silently discarded.
	errDir := t.TempDir()
	r2 := NewIPVendorResolver(errDir)
	if err := os.Mkdir(filepath.Join(errDir, "ip-vendors.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r2.save(); err == nil {
		t.Fatal("expected IPVendorResolver.save to return error when target path is a directory")
	}
}

func TestPortHistoryCorruptBackupAndWriteLockout(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "port-history.json")
	payload := []byte(`{"eth0":[corrupt`)
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	store := NewPortHistoryStore(dir)
	if !store.corrupt {
		t.Fatal("expected corrupt lockout flag on PortHistoryStore")
	}
	backups, err := filepath.Glob(path + ".corrupt-*")
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 .corrupt-* backup for port-history.json, got %v (err=%v)", backups, err)
	}

	store.Record(time.Now(), []portSampleInput{{ID: "eth0", LinkUp: true, RxDelta: 1024, RxValid: true}})
	store.Flush()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("port-history.json must not be recreated while locked out, stat err=%v", err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDockerInspectCorruptJSONReturns502(t *testing.T) {
	id64 := strings.Repeat("a", 64)
	// Valid Id/Name for dockerIdentify, but malformed RestartCount type for inspect unmarshal.
	body := `{"Id":"` + id64 + `","Name":"/demo","Config":{"Tty":false},"RestartCount":"corrupt-type"}`
	a := &Agent{
		life: agentLifecycle{
			site: &config.SiteConfig{EnableContainers: true},
			dockerClient: &http.Client{
				Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode: http.StatusOK,
						Header:     make(http.Header),
						Body:       io.NopCloser(strings.NewReader(body)),
					}, nil
				}),
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/tools/docker/inspect?id="+id64[:12], nil)
	rec := httptest.NewRecorder()
	(dockerBridge{a}).handleDockerInspect(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 Bad Gateway on malformed docker inspect JSON, got %d (body=%q)", rec.Code, rec.Body.String())
	}
}
