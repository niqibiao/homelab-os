package drive

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"homelab-agent/internal/config"
)

func TestIsProtectedRelPath(t *testing.T) {
	blocked := []struct {
		rootID string
		rel    string
	}{
		{"nvme", "/apps"},
		{"nvme", "/apps/openlist"},
		{"nvme", "/apps/openlist/safe.txt"},
		{"nvme", "/apps/openlist/data/data.db"},
		{"nvme", "/apps/openlist/config.json"},
		{"nvme", "/apps/hl-home/auth.json"},
		{"nvme", "/apps/homeassistant/.storage/auth"},
		{"nvme", "/apps/caddy/Caddyfile"},
		{"nvme", "/apps/docker/daemon.json"},
		{"nvme", "/docker/volumes"},
		{"nvme", "/hl-home/site.json"},
		{"nvme", "/openlist/data/data.db"},
		{"sata", "/media/.env"},
		{"sata", "/media/.env.local"},
		{"sata", "/media/.ENV.production"},
		{"sata", "/media/secret.db"},
		{"sata", "/media/secret.db-wal"},
		{"sata", "/media/secret.db-shm"},
		{"sata", "/media/app.sqlite"},
		{"sata", "/media/app.sqlite3"},
		{"sata", "/keys/id_rsa"},
		{"sata", "/keys/id_rsa.pub"},
		{"sata", "/keys/id_ed25519"},
		{"sata", "/keys/id_ed25519.pub"},
		{"sata", "/keys/id_ecdsa"},
		{"sata", "/keys/id_ecdsa_sk.pub"},
		{"sata", "/keys/authorized_keys"},
		{"sata", "/keys/known_hosts"},
		{"sata", "/certs/tls.key"},
		{"sata", "/certs/cert.pem"},
		{"sata", "/certs/bundle.p12"},
		{"sata", "/certs/client.pfx"},
		{"sata", "/media/config.json"},
		{"sata", "/media/auth.json"},
		{"sata", "/media/Caddyfile"},
		{"sata", "/media/site.json"},
		{"sata", "/media/aliases.json"},
		{"sata", "/media/notify.json"},
		{"sata", "/media/.storage"},
		{"sata", "/media/.storage/secret"},
	}
	for _, tc := range blocked {
		if !IsProtectedRelPath(Root{ID: tc.rootID}, tc.rel) {
			t.Errorf("IsProtectedRelPath(%q, %q) = false, want true", tc.rootID, tc.rel)
		}
	}

	allowed := []struct {
		rootID string
		rel    string
	}{
		{"nvme", "/"},
		{"nvme", "/media/movie.mp4"},
		{"nvme", "/backups/notes.txt"},
		{"nvme", "/downloads/archive.tar.gz"},
		{"sata", "/photos/2026/a.jpg"},
		{"sata", "/media/movie.mp4"},
		{"sata", "/backups/notes.txt"},
		{"sata", "/downloads/archive.tar.gz"},
	}
	for _, tc := range allowed {
		if IsProtectedRelPath(Root{ID: tc.rootID}, tc.rel) {
			t.Errorf("IsProtectedRelPath(%q, %q) = true, want false", tc.rootID, tc.rel)
		}
	}
}

func TestResolveSafeDrivePathTraversalSymlinkAndSecrets(t *testing.T) {
	tmp := t.TempDir()
	nvme := filepath.Join(tmp, "nvme")
	outside := filepath.Join(tmp, "outside")
	for _, d := range []string{
		filepath.Join(nvme, "media"),
		filepath.Join(nvme, "backups"),
		filepath.Join(nvme, "downloads"),
		filepath.Join(nvme, "apps", "hl-home", "audit"),
		filepath.Join(nvme, "apps", "openlist", "data"),
		outside,
	} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(nvme, "media", "movie.mp4"),
		filepath.Join(nvme, "backups", "notes.txt"),
		filepath.Join(nvme, "downloads", "archive.tar.gz"),
		filepath.Join(nvme, "media", ".env"),
		filepath.Join(nvme, "media", "secret.db"),
		filepath.Join(nvme, "media", "id_rsa"),
		filepath.Join(nvme, "media", "config.json"),
		filepath.Join(nvme, "apps", "openlist", "data", "data.db"),
		filepath.Join(nvme, "apps", "openlist", "config.json"),
		filepath.Join(nvme, "apps", "hl-home", "auth.json"),
		filepath.Join(nvme, "apps", "hl-home", "audit", "audit-2026-12-21.jsonl"),
		filepath.Join(outside, "escape.txt"),
	} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(outside, "escape.txt"), filepath.Join(nvme, "media", "escape.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(nvme, "apps", "hl-home", "auth.json"), filepath.Join(nvme, "media", "secret-link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(nvme, "apps"), filepath.Join(nvme, "apps-link")); err != nil {
		t.Fatal(err)
	}

	roots := []Root{{ID: "nvme", MountPoint: nvme, Label: "NVMe"}}

	if _, _, _, _, status, _ := ResolveSafeDrivePath(roots, "unknown", "/"); status != http.StatusBadRequest {
		t.Fatalf("unknown root status = %d, want 400", status)
	}
	if _, _, _, _, status, _ := ResolveSafeDrivePath(roots, "nvme", "/media/\x00bad"); status != http.StatusBadRequest {
		t.Fatalf("nul byte status = %d, want 400", status)
	}
	if _, _, _, _, status, _ := ResolveSafeDrivePath(roots, "nvme", "/media/../apps"); status != http.StatusForbidden {
		t.Fatalf("traversal status = %d, want 403", status)
	}
	if _, _, _, _, status, _ := ResolveSafeDrivePath(roots, "nvme", "/media/escape.txt"); status != http.StatusForbidden {
		t.Fatalf("symlink escape status = %d, want 403", status)
	}
	for _, secret := range []string{
		"/media/secret-link.txt",
		"/apps",
		"/apps-link",
		"/apps/hl-home/auth.json",
		"/apps/openlist/data/data.db",
		"/apps/openlist/config.json",
		"/media/.env",
		"/media/secret.db",
		"/media/id_rsa",
		"/media/config.json",
	} {
		if _, _, _, _, status, _ := ResolveSafeDrivePath(roots, "nvme", secret); status != http.StatusNotFound {
			t.Fatalf("secret %s status = %d, want 404", secret, status)
		}
	}

	for _, safe := range []string{"/media/movie.mp4", "/backups/notes.txt", "/downloads/archive.tar.gz"} {
		root, base, target, clean, status, msg := ResolveSafeDrivePath(roots, "nvme", safe)
		if status != 0 || msg != "" || root.ID != "nvme" || clean != safe || !IsSubpath(base, target) {
			t.Fatalf("safe path %s failed: status=%d msg=%q clean=%q target=%q", safe, status, msg, clean, target)
		}
	}
	if _, _, _, _, status, _ := WritableDriveDir(roots, "nvme", "/apps-link", map[string]bool{}); status != http.StatusForbidden {
		t.Fatalf("symlink to /apps write status = %d, want 403", status)
	}
}

func TestWritableDriveDirAndMounts(t *testing.T) {
	tmp := t.TempDir()
	sata := filepath.Join(tmp, "sata")
	if err := os.MkdirAll(filepath.Join(sata, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	realSata, err := filepath.EvalSymlinks(sata)
	if err != nil {
		t.Fatal(err)
	}
	roots := []Root{{ID: "sata", MountPoint: realSata, RequireMount: true}}

	if _, _, _, _, status, _ := WritableDriveDir(roots, "sata", "/dir", map[string]bool{}); status != http.StatusServiceUnavailable {
		t.Fatalf("unmounted status = %d, want 503", status)
	}
	mounts := map[string]bool{realSata: true, filepath.Join(realSata, "dir"): true}
	if !ContainsMount(realSata, mounts) {
		t.Fatal("expected ContainsMount true for parent of nested mount")
	}
	if _, _, _, _, status, _ := WritableDriveDir(roots, "sata", "/dir", mounts); status != http.StatusForbidden {
		t.Fatalf("nested mount status = %d, want 403", status)
	}
	if _, _, _, _, status, _ := WritableDriveDir(roots, "sata", "/dir", map[string]bool{realSata: true}); status != 0 {
		t.Fatalf("writable dir status = %d, want 0", status)
	}
}

func TestRootsFromSiteAndHelpers(t *testing.T) {
	if got := RootsFromSite(nil); len(got) != 0 {
		t.Fatalf("nil site roots = %d, want 0 (fail-closed neutral default)", len(got))
	}
	site := &config.SiteConfig{
		DriveRoots: []config.DriveRoot{
			{Key: "custom", Path: t.TempDir(), Label: "Custom", RequireMount: false},
		},
	}
	roots := RootsFromSite(site)
	if len(roots) != 1 || roots[0].ID != "custom" {
		t.Fatalf("unexpected custom roots: %+v", roots)
	}
	built := BuildFileRoots(roots)
	if len(built) != 1 || !built[0].Exists {
		t.Fatalf("expected existing root from BuildFileRoots: %+v", built)
	}
	if !IsValidFileName("report-2026.pdf") || IsValidFileName("..") || IsValidFileName("a/b") || IsValidFileName("bad\x00name") {
		t.Fatal("IsValidFileName mismatch")
	}
	if ClassifyPreviewKind("jpg") != "image" || SafeInlineMime("pdf") != "application/pdf" || SafeInlineMime("html") != "" {
		t.Fatal("preview/mime classification mismatch")
	}
}

func TestDataDirSelfMountAndExtraProtectedSegments(t *testing.T) {
	tmp := t.TempDir()
	dataDir := filepath.Join(tmp, "hl-home")
	subDir := filepath.Join(dataDir, "audit")
	if err := os.MkdirAll(subDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "a.jsonl"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		root Root
	}{
		{"equal", Root{ID: "system", MountPoint: dataDir, DataDir: dataDir}},
		{"inside", Root{ID: "audit", MountPoint: subDir, DataDir: dataDir}},
	} {
		if !IsProtectedRelPath(tc.root, "/") || !IsProtectedRelPath(tc.root, "/notes.txt") {
			t.Fatalf("%s: expected IsProtectedRelPath true for self/sub mount", tc.name)
		}
		if !IsProtectedDrivePath(tc.root, tc.root.MountPoint, tc.root.MountPoint) {
			t.Fatalf("%s: expected IsProtectedDrivePath true for mount point", tc.name)
		}
		if !ProtectedEntry(tc.root, "/", "new.txt") {
			t.Fatalf("%s: expected ProtectedEntry true", tc.name)
		}
		if _, _, _, _, status, _ := ResolveSafeDrivePath([]Root{tc.root}, tc.root.ID, "/"); status != http.StatusNotFound {
			t.Fatalf("%s: ResolveSafeDrivePath status = %d, want 404", tc.name, status)
		}
	}
	// Parent mount containing DataDir must still allow unrelated paths while blocking DataDir.
	parentRoot := Root{ID: "data", MountPoint: tmp, DataDir: dataDir}
	if !IsProtectedDrivePath(parentRoot, tmp, dataDir) || !IsProtectedDrivePath(parentRoot, tmp, filepath.Join(subDir, "a.jsonl")) {
		t.Fatal("expected DataDir inside parent mount to be protected")
	}
	if IsProtectedRelPath(parentRoot, "/media/video.mp4") {
		t.Fatal("unrelated path under parent mount should stay accessible")
	}
	// RootsFromSite retains DataDir even when driveRoot equals or sits beneath RouterDataDir.
	site := &config.SiteConfig{
		DriveRoots:    []config.DriveRoot{{Key: "self", Path: dataDir, Label: "Self"}, {Key: "sub", Path: subDir, Label: "Sub"}},
		StorageMounts: config.StorageMountsConfig{RouterDataDir: dataDir},
	}
	for _, r := range RootsFromSite(site) {
		if !IsProtectedRelPath(r, "/") {
			t.Fatalf("RootsFromSite root %s was not locked down", r.ID)
		}
	}
	// Extra sensitive segments are always blocked.
	for _, seg := range []string{"/dist/sw.js", "/ssh/known_hosts", "/audit/a.jsonl", "/wan-addresses/current.json", "/config-snapshots/snap.json"} {
		if !IsProtectedRelPath(Root{ID: "sata"}, seg) {
			t.Fatalf("expected protected segment %q to be blocked", seg)
		}
	}
}
