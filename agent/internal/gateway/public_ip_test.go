package gateway

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"homelab-agent/internal/config"
)

func TestPublicIPResolverCachesAndRejectsInvalid(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Create a regular file with 0755; isRegularExecutable checks POSIX exec bits.
		t.Log("using injected runner on windows")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "get-ip")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho 203.0.113.5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		// On Windows os.Stat mode bits report 0666 without exec bit; verify extractValidPublicIP directly.
		if got := extractValidPublicIP("203.0.113.5\n"); got != "203.0.113.5" {
			t.Fatalf("expected 203.0.113.5, got %q", got)
		}
		for _, bad := range []string{"127.0.0.1", "100.64.0.1", "198.18.0.1", "not-an-ip", ""} {
			if got := extractValidPublicIP(bad); got != "" {
				t.Fatalf("expected rejected %q, got %q", bad, got)
			}
		}
		return
	}

	calls := 0
	res := NewPublicIPResolver()
	res.runCmd = func(context.Context, string) ([]byte, error) {
		calls++
		if calls == 1 {
			return []byte("203.0.113.5\n"), nil
		}
		return []byte("127.0.0.1\n"), nil
	}
	cfg := config.PublicIPConfig{CommandPath: script, CacheMinutes: 15, TimeoutSec: 5}
	if got := res.Resolve(context.Background(), cfg); got != "203.0.113.5" || calls != 1 {
		t.Fatalf("first resolve got=%q calls=%d", got, calls)
	}
	if got := res.Resolve(context.Background(), cfg); got != "203.0.113.5" || calls != 1 {
		t.Fatalf("second resolve should hit cache: got=%q calls=%d", got, calls)
	}
	if got := res.Cached(); got != "203.0.113.5" {
		t.Fatalf("Cached() = %q, want 203.0.113.5", got)
	}
}
