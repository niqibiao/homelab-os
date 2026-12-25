package gateway

import (
	"context"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/sysx"
)

const publicIPFailBackoff = 2 * time.Minute

// PublicIPResolver executes a site-configured local executable (without a shell)
// to obtain the real public egress IPv4 on single-arm gateways, enforcing >=15 min caching.
type PublicIPResolver struct {
	mu           sync.Mutex
	cachedIP     string
	updatedAt    time.Time
	lastAttempt  time.Time
	cacheTTL     time.Duration
	runCmd       func(ctx context.Context, path string) ([]byte, error)
}

// NewPublicIPResolver creates a PublicIPResolver backed by direct command execution.
func NewPublicIPResolver() *PublicIPResolver {
	return &PublicIPResolver{
		cacheTTL: config.DefaultPublicIPCacheMinutes * time.Minute,
		runCmd: func(ctx context.Context, path string) ([]byte, error) {
			return sysx.Command(ctx, path).Output()
		},
	}
}

func isRegularExecutable(path string) bool {
	fi, err := os.Stat(path)
	if err != nil {
		return false
	}
	return fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

func extractValidPublicIP(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		cand := strings.TrimSpace(line)
		if cand == "" {
			continue
		}
		addr, err := netip.ParseAddr(cand)
		if err != nil {
			return ""
		}
		ip := addr.Unmap().String()
		if IsPrivateOrReservedIP(ip) {
			return ""
		}
		return ip
	}
	return ""
}

// Cached returns the last verified public egress IPv4 if still fresh.
func (r *PublicIPResolver) Cached() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cachedIP == "" || r.updatedAt.IsZero() {
		return ""
	}
	ttl := r.cacheTTL
	if ttl < config.DefaultPublicIPCacheMinutes*time.Minute {
		ttl = config.DefaultPublicIPCacheMinutes * time.Minute
	}
	if time.Since(r.updatedAt) > 2*ttl {
		return ""
	}
	return r.cachedIP
}

// Resolve returns a cached or freshly probed public unicast IPv4 using cfg.CommandPath.
func (r *PublicIPResolver) Resolve(parent context.Context, cfg config.PublicIPConfig) string {
	if r == nil {
		return ""
	}
	cmdPath := strings.TrimSpace(cfg.CommandPath)
	if cmdPath == "" || !isRegularExecutable(cmdPath) {
		return ""
	}
	ttl := time.Duration(max(cfg.CacheMinutes, config.DefaultPublicIPCacheMinutes)) * time.Minute
	timeout := time.Duration(cfg.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = config.DefaultPublicIPTimeoutSec * time.Second
	}

	now := time.Now()
	r.mu.Lock()
	r.cacheTTL = ttl
	if r.cachedIP != "" && !r.updatedAt.IsZero() && now.Sub(r.updatedAt) < ttl {
		ip := r.cachedIP
		r.mu.Unlock()
		return ip
	}
	if !r.lastAttempt.IsZero() && now.Sub(r.lastAttempt) < publicIPFailBackoff {
		ip := r.cachedIP
		r.mu.Unlock()
		return ip
	}
	r.lastAttempt = now
	runner := r.runCmd
	r.mu.Unlock()

	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	out, err := runner(ctx, cmdPath)
	if err != nil {
		return r.Cached()
	}
	ip := extractValidPublicIP(string(out))
	if ip == "" {
		return r.Cached()
	}
	r.mu.Lock()
	r.cachedIP = ip
	r.updatedAt = time.Now()
	r.mu.Unlock()
	return ip
}
