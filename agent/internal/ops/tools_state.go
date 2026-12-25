package ops

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"homelab-agent/internal/config"
	"homelab-agent/internal/drive"
	"homelab-agent/internal/httpx"
	"homelab-agent/internal/sysx"
)

func DataFile(dir, name string, isSpinning func(string) bool) string {
	if dir == "" || (isSpinning != nil && isSpinning(dir)) {
		return ""
	}
	return dir + "/" + name
}

func OnSpinningDisk(path string, site *config.SiteConfig, extraMounts []string) bool {
	if site != nil {
		if sec := site.SecondaryStorageMount(); sec != "" && drive.IsSubpath(sec, path) {
			return true
		}
	}
	for _, mp := range extraMounts {
		if mp != "" && drive.IsSubpath(mp, path) {
			return true
		}
	}
	return false
}

func TrySlot(slot chan struct{}) bool {
	select {
	case slot <- struct{}{}:
		return true
	default:
		return false
	}
}

func WriteBusy(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", "3")
	httpx.WriteAPIError(w, http.StatusTooManyRequests, httpx.CodeBusy, msg)
}

var (
	ErrToolTimeout     = errors.New("执行超时，已停止")
	ErrToolBusy        = errors.New("同类任务正在运行")
	ErrToolOverflow    = errors.New("输出超出上限，已停止")
	ErrToolUnavailable = errors.New("诊断任务环境不可用")
)

type ToolCmd struct {
	Class   string // scan | capture | probe | ap-log
	Name    string
	Args    []string
	Timeout time.Duration
	MaxOut  int
	OnLine  func(string) // streamed stdout, one call per line
}

type ToolExecFn func(ctx context.Context, c ToolCmd) ([]byte, error)

type ToolRunHooks struct {
	InstalledRouter bool
	PrepareJob      func(cmd *exec.Cmd, class string, enforce bool) (func(), error)
	AllowAPLog      func(c ToolCmd) bool
}

type CappedBuffer struct {
	Buf      bytes.Buffer
	Max      int
	Overflow bool
	Stop     func()
}

func (b *CappedBuffer) Write(p []byte) (int, error) {
	if b.Buf.Len()+len(p) > b.Max {
		b.Overflow = true
		if b.Stop != nil {
			b.Stop()
		}
		return len(p), nil
	}
	return b.Buf.Write(p)
}

type lineWriter struct {
	pending []byte
	emit    func(string)
}

func (l *lineWriter) Write(p []byte) (int, error) {
	l.pending = append(l.pending, p...)
	for {
		i := bytes.IndexByte(l.pending, '\n')
		if i < 0 {
			break
		}
		l.emit(strings.TrimRight(string(l.pending[:i]), "\r"))
		l.pending = l.pending[i+1:]
	}
	if len(l.pending) > 4096 {
		l.pending = l.pending[:0]
	}
	return len(p), nil
}

// AllowAPLogCmd validates the narrow ssh ap-log diagnostic command.
func AllowAPLogCmd(installedRouter bool, expectedArgs []string, maxOut int, keyPath string) func(ToolCmd) bool {
	return func(c ToolCmd) bool {
		if !installedRouter || c.Name != "/usr/bin/ssh" || !slices.Equal(c.Args, expectedArgs) || c.MaxOut > maxOut || c.Timeout > 5*time.Second {
			return false
		}
		st, err := os.Stat(keyPath)
		return err == nil && st.Mode().IsRegular()
	}
}

func RunToolCmd(ctx context.Context, c ToolCmd, h ToolRunHooks) ([]byte, error) {
	if c.Timeout <= 0 || c.Timeout > 5*time.Minute || c.MaxOut <= 0 {
		return nil, errors.New("invalid tool limits")
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	cmd := sysx.Command(ctx, c.Name, c.Args...)
	if c.Class == "ap-log" {
		if h.AllowAPLog == nil || !h.AllowAPLog(c) {
			return nil, ErrToolUnavailable
		}
	} else {
		prep := h.PrepareJob
		if prep == nil {
			prep = sysx.PrepareToolJob
		}
		release, err := prep(cmd, c.Class, h.InstalledRouter)
		if errors.Is(err, sysx.ErrJobBusy) {
			return nil, ErrToolBusy
		}
		if err != nil {
			log.Printf("tool job %s unavailable: %v", c.Class, err)
			return nil, ErrToolUnavailable
		}
		defer release()
	}
	out := &CappedBuffer{Max: c.MaxOut, Stop: cancel}
	var stdout io.Writer = out
	if c.OnLine != nil {
		stdout = io.MultiWriter(out, &lineWriter{emit: c.OnLine})
	}
	cmd.Stdout = stdout
	cmd.Stderr = &CappedBuffer{Max: 4096}
	err := cmd.Run()
	switch {
	case out.Overflow:
		return out.Buf.Bytes(), ErrToolOverflow
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return out.Buf.Bytes(), ErrToolTimeout
	case ctx.Err() != nil:
		return nil, ctx.Err()
	}
	return out.Buf.Bytes(), err
}

const (
	ConfirmTTL      = 60 * time.Second
	ConfirmMinAge   = 400 * time.Millisecond
	ConfirmCapacity = 16
)

var ConfirmOps = map[string]bool{
	"docker.stop": true, "docker.restart": true, "capture.start": true,
	"storage.scan": true, "snapshot.restore": true, "dns.rewrite": true,
	"samba.write": true, "cron.write": true, "port-forward": true,
	"reboot": true, "service-stop": true, "wan-reconnect": true,
	"nikki-op": true, "proxy-mode": true, "drive-delete": true,
	"system.backup": true,
}

type ConfirmItem struct {
	Op     string
	Target string
	Client string
	Issued time.Time
}

type ConfirmStore struct {
	Mu    sync.Mutex
	Items map[string]ConfirmItem
}

func IsValidPortForwardTarget(target string) bool {
	digest, ok := strings.CutPrefix(target, "rules:")
	if !ok || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func CronCreateTarget(schedule, command string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(schedule) + "\n" + strings.TrimSpace(command)))
	return "create:" + hex.EncodeToString(sum[:])
}

func IsValidCronCreateTarget(target string) bool {
	digest, ok := strings.CutPrefix(target, "create:")
	if !ok || len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func DriveDeleteTarget(root, dir string, names []string) string {
	cleanDir := filepath.Clean("/" + strings.TrimSpace(dir))
	if !strings.HasPrefix(cleanDir, "/") {
		cleanDir = "/" + cleanDir
	}
	cp := append([]string(nil), names...)
	sort.Strings(cp)
	sum := sha256.Sum256([]byte(strings.TrimSpace(root) + "\n" + cleanDir + "\n" + strings.Join(cp, "\x00")))
	return strings.TrimSpace(root) + ":" + cleanDir + ":" + hex.EncodeToString(sum[:8])
}

func (c *ConfirmStore) Issue(op, target, client string, now time.Time) (string, bool) {
	if !ConfirmOps[op] || target == "" || len(target) > 300 || client == "" || len(client) > 64 {
		return "", false
	}
	if op == "port-forward" && !IsValidPortForwardTarget(target) {
		return "", false
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if c.Items == nil {
		c.Items = make(map[string]ConfirmItem, ConfirmCapacity)
	}
	var oldest string
	for k, v := range c.Items {
		if now.Sub(v.Issued) > ConfirmTTL {
			delete(c.Items, k)
		} else if oldest == "" || v.Issued.Before(c.Items[oldest].Issued) {
			oldest = k
		}
	}
	if len(c.Items) >= ConfirmCapacity {
		delete(c.Items, oldest)
	}
	token := RandomHex(16)
	if token == "" {
		return "", false
	}
	c.Items[token] = ConfirmItem{Op: op, Target: target, Client: client, Issued: now}
	return token, true
}

func (c *ConfirmStore) Consume(token, op, target, client string, now time.Time) bool {
	c.Mu.Lock()
	defer c.Mu.Unlock()
	it, ok := c.Items[token]
	if !ok || token == "" {
		return false
	}
	delete(c.Items, token)
	age := now.Sub(it.Issued)
	return it.Op == op && it.Target == target && it.Client == client && age >= ConfirmMinAge && age <= ConfirmTTL
}
