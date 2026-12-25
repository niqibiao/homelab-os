package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testDrives(t *testing.T) (string, string) {
	t.Helper()
	original := allowedDriveRoots
	t.Cleanup(func() { allowedDriveRoots = original })
	root := t.TempDir()
	sata, nvme := filepath.Join(root, "sata"), filepath.Join(root, "nvme")
	for _, dir := range []string{sata, nvme, filepath.Join(nvme, "apps", "hl-home"), filepath.Join(nvme, "docker")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	allowedDriveRoots = []driveFileRoot{{ID: "sata", MountPoint: sata, Label: "测试数据盘", Filesystem: "exfat"}, {ID: "nvme", MountPoint: nvme, Label: "测试应用盘", Filesystem: "ext4"}}
	return sata, nvme
}

func fileRequest(t *testing.T, endpoint, body string, status int) string {
	t.Helper()
	site := installTestSite(t)
	site.EnableSharedStorage = true
	a := &Agent{life: agentLifecycle{cfg: Config{StaticDir: t.TempDir()}, site: site}}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/files/"+endpoint, strings.NewReader(body))
	if strings.HasPrefix(endpoint, "upload?") {
		buf := new(bytes.Buffer)
		writer := multipart.NewWriter(buf)
		for _, s := range strings.Split(body, ";") {
			name, data, _ := strings.Cut(s, "=")
			part, err := writer.CreateFormFile("file", name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write([]byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		writer.Close()
		r = httptest.NewRequest(http.MethodPost, "/api/v1/files/"+endpoint, buf)
		r.Header.Set("Content-Type", writer.FormDataContentType())
	}
	r.RemoteAddr = "127.0.0.1:1234"
	r.Host = "console.example"
	r.Header.Set("Origin", "http://console.example")
	if endpoint == "delete" && status != http.StatusPreconditionRequired {
		var delReq struct {
			Root  string   `json:"root"`
			Dir   string   `json:"dir"`
			Names []string `json:"names"`
		}
		if json.Unmarshal([]byte(body), &delReq) == nil && delReq.Root != "" && len(delReq.Names) > 0 {
			tok, ok := a.toolbox().confirm.issue("drive-delete", driveDeleteTarget(delReq.Root, delReq.Dir, delReq.Names), "127.0.0.1", time.Now().Add(-time.Second))
			if ok {
				r.Header.Set("X-HL-Confirm", tok)
			}
		}
	}
	w := httptest.NewRecorder()
	a.routes().ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s: %d != %d, %s", endpoint, w.Code, status, w.Body.String())
	}
	return w.Body.String()
}

func TestDriveProtectAndDelete(t *testing.T) {
	sata, nvme := testDrives(t)
	if err := os.Symlink(filepath.Join(nvme, "apps"), filepath.Join(nvme, "link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/apps", "/link", "/docker", "/apps/hl-home", "/../"} {
		fileRequest(t, "mkdir", fmt.Sprintf(`{"root":"nvme","dir":%q,"name":"child"}`, dir), 403)
	}
	fileRequest(t, "delete", `{"root":"nvme","dir":"/","names":["docker"]}`, 403)
	fileRequest(t, "move", `{"root":"sata","fromDir":"/","toDir":"/../","names":["a"]}`, 403)
	fileRequest(t, "upload?root=nvme&dir=/apps", "test.txt=x", 403)
	fileRequest(t, "mkdir", `{"root":"sata","name":"目录"}`, 200)
	fileRequest(t, "mkdir", `{"root":"sata","name":"目录"}`, 409)
	fileRequest(t, "mkdir", `{"root":"sata","name":"bad?"}`, 400)
	fileRequest(t, "delete", `{"root":"sata","names":["目录",".."]}`, 400)
	fileRequest(t, "delete", `{"root":"sata","names":["目录","missing"]}`, 404)
	if err := os.Symlink(nvme, filepath.Join(sata, "目录", "link")); err != nil {
		t.Fatal(err)
	}
	fileRequest(t, "delete", `{"root":"sata","names":["目录"]}`, 428)
	fileRequest(t, "delete", `{"root":"sata","names":["目录"]}`, 200)
	if _, err := os.Stat(filepath.Join(nvme, "docker")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sata, "目录")); !os.IsNotExist(err) {
		t.Fatal("directory remains")
	}
	allowedDriveRoots[0].requireMount = true
	fileRequest(t, "mkdir", `{"root":"sata","name":"unmounted"}`, 503)
}

func TestDriveLinuxAtomicOperations(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("needs Linux amd64 for renameat2")
	}
	sata, _ := testDrives(t)
	fileRequest(t, "mkdir", `{"root":"sata","name":"target"}`, 200)
	fileRequest(t, "upload?root=sata&dir=/", "a.txt=alpha;b.txt=beta", 200)
	fileRequest(t, "upload?root=sata&dir=/", "a.txt=other", 409)
	fileRequest(t, "upload?root=sata&dir=/target", "b.txt=original", 200)
	fileRequest(t, "move", `{"root":"sata","toDir":"/target","names":["target"]}`, 400)
	result := fileRequest(t, "move", `{"root":"sata","toDir":"/target","names":["a.txt","b.txt"]}`, 409)
	if !strings.Contains(result, `"rolledBack":true`) {
		t.Fatal(result)
	}
	for name, expect := range map[string]string{"a.txt": "alpha", "b.txt": "beta", "target/b.txt": "original"} {
		data, err := os.ReadFile(filepath.Join(sata, name))
		if err != nil || string(data) != expect {
			t.Fatal(name, err)
		}
	}
	fileRequest(t, "delete", `{"root":"sata","dir":"/target","names":["b.txt"]}`, 200)
	fileRequest(t, "move", `{"root":"sata","toDir":"/target","names":["a.txt","b.txt"]}`, 200)
	fileRequest(t, "delete", `{"root":"sata","dir":"/target","names":["a.txt","b.txt"]}`, 200)
	fileRequest(t, "delete", `{"root":"sata","names":["target"]}`, 200)
	if entries, err := os.ReadDir(sata); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
}

func TestMountProtection(t *testing.T) {
	mounts := map[string]bool{"/volume": true, "/volume/folder/nested": true}
	root := driveFileRoot{ID: "sata", MountPoint: "/volume", requireMount: true}
	if !containsMount("/volume/folder", mounts) || containsMount("/volume/fol", mounts) {
		t.Fatal("mount ancestor check")
	}
	if status, _ := driveWriteRestriction(root, "/volume", "/volume/folder/nested/child", "/folder/nested/child", mounts); status != 403 {
		t.Fatal(status)
	}
	if status, _ := driveWriteRestriction(root, "/volume", "/volume/folder/peer", "/folder/peer", mounts); status != 0 {
		t.Fatal(status)
	}
}

func TestDriveBlocksSecretReadsAndLists(t *testing.T) {
	_, nvme := testDrives(t)
	filesToCreate := []string{
		"apps/hl-home/auth.json",
		"apps/hl-home/deploy/Caddyfile",
		"apps/hl-home/site.json",
		"apps/hl-home/aliases.json",
		"apps/hl-home/audit/audit-2026-12-21.jsonl",
		"apps/homeassistant/.storage/auth",
		"apps/caddy/Caddyfile",
		"apps/docker/daemon.json",
		"apps/openlist/safe.txt",
		"media/safe.txt",
		"media/auth.json",
		"media/Caddyfile",
		"media/site.json",
		"media/aliases.json",
		"media/tls.key",
		"media/cert.pem",
		"media/.storage/secret",
	}
	for _, rel := range filesToCreate {
		full := filepath.Join(nvme, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("secret-content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Symlink inside non-protected dir pointing to secret must also be blocked on raw and omitted from list.
	if err := os.Symlink(filepath.Join(nvme, "apps/hl-home/auth.json"), filepath.Join(nvme, "media/leak.txt")); err != nil {
		t.Fatal(err)
	}

	site := installTestSite(t)
	site.EnableSharedStorage = true
	a := &Agent{life: agentLifecycle{cfg: Config{StaticDir: t.TempDir()}, site: site}}
	h := a.routes()
	get := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.Host = "127.0.0.1"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// Required P0-1 secret raw reads must ALL return 404 (not 200/403/500).
	for _, secretPath := range []string{
		"/apps/hl-home/auth.json",
		"/apps/homeassistant/.storage/auth",
		"/apps/hl-home/deploy/Caddyfile",
		"/apps/hl-home/site.json",
		"/apps/hl-home/aliases.json",
		"/apps/hl-home/audit/audit-2026-12-21.jsonl",
		"/apps/caddy/Caddyfile",
		"/apps/docker/daemon.json",
		"/media/auth.json",
		"/media/Caddyfile",
		"/media/site.json",
		"/media/aliases.json",
		"/media/tls.key",
		"/media/cert.pem",
		"/media/.storage/secret",
		"/media/leak.txt",
	} {
		rec := get("/api/v1/files/raw?root=nvme&path=" + secretPath)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("files/raw %s: want 404, got %d (%s)", secretPath, rec.Code, rec.Body.String())
		}
		recDL := get("/api/v1/files/raw?root=nvme&download=1&path=" + secretPath)
		if recDL.Code != http.StatusNotFound {
			t.Fatalf("files/raw download %s: want 404, got %d", secretPath, recDL.Code)
		}
	}

	// Normal file still readable.
	if rec := get("/api/v1/files/raw?root=nvme&path=/media/safe.txt"); rec.Code != http.StatusOK {
		t.Fatalf("files/raw /media/safe.txt: want 200, got %d", rec.Code)
	}

	// files/list on /apps (even with hidden=1) must return 404 (entire /apps tree blocked including openlist).
	for _, hidden := range []string{"0", "1"} {
		rec := get("/api/v1/files/list?root=nvme&path=/apps&hidden=" + hidden)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("files/list /apps hidden=%s: want 404, got %d (%s)", hidden, rec.Code, rec.Body.String())
		}
	}
	// Root listing on nvme must omit /apps altogether.
	if rec := get("/api/v1/files/list?root=nvme&path=/&hidden=1"); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"apps"`) {
		t.Fatalf("files/list / leaked apps or failed: code=%d body=%s", rec.Code, rec.Body.String())
	}

	// files/list on /media (even with hidden=1) must omit all secret files, .storage, and secret symlinks.
	rec := get("/api/v1/files/list?root=nvme&path=/media&hidden=1")
	if rec.Code != http.StatusOK {
		t.Fatalf("files/list /media: got %d (%s)", rec.Code, rec.Body.String())
	}
	mediaBody := rec.Body.String()
	for _, forbidden := range []string{`"auth.json"`, `"Caddyfile"`, `"site.json"`, `"aliases.json"`, `"tls.key"`, `"cert.pem"`, `".storage"`, `"leak.txt"`} {
		if strings.Contains(mediaBody, forbidden) {
			t.Fatalf("files/list /media leaked %s: %s", forbidden, mediaBody)
		}
	}
	if !strings.Contains(mediaBody, `"safe.txt"`) {
		t.Fatalf("files/list /media missing safe.txt: %s", mediaBody)
	}

	// Direct files/list on protected subdirs returns 404.
	for _, secretDir := range []string{"/apps/hl-home", "/apps/homeassistant", "/apps/caddy", "/apps/docker", "/media/.storage"} {
		if rec := get("/api/v1/files/list?root=nvme&path=" + secretDir); rec.Code != http.StatusNotFound {
			t.Fatalf("files/list %s: want 404, got %d", secretDir, rec.Code)
		}
	}
}
