package auth

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"homelab-agent/internal/httpx"
)

func (m *Manager) RegisterTokenRoutes(mux *http.ServeMux, deps Deps) {
	mux.HandleFunc("/api/v1/tokens", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			m.HandleTokensList(w, r)
		case http.MethodPost:
			m.HandleTokenCreate(w, r, deps)
		default:
			httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		}
	})
	mux.HandleFunc("/api/v1/tokens/revoke", func(w http.ResponseWriter, r *http.Request) {
		m.HandleTokenRevoke(w, r, deps)
	})
	mux.HandleFunc("/api/v1/mcp/config", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			m.HandleMCPConfigGet(w, r)
		case http.MethodPost:
			m.HandleMCPConfigPost(w, r, deps)
		default:
			httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		}
	})
}

func (m *Manager) verifyAdminPassword(w http.ResponseWriter, r *http.Request, password string) (*ParsedConfig, bool) {
	return m.VerifyAdminPassword(w, r, password, false)
}

// VerifyAdminPassword validates the current admin password with rate limiting and
// concurrency bounds. When allowWhenDisabled is true, an explicitly disabled auth
// config (or nil manager) returns ok without prompting for a password.
func (m *Manager) VerifyAdminPassword(w http.ResponseWriter, r *http.Request, password string, allowWhenDisabled bool) (*ParsedConfig, bool) {
	if m == nil {
		if allowWhenDisabled {
			return nil, true
		}
		httpx.WriteAPIError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "鉴权模块未就绪")
		return nil, false
	}
	now := time.Now()
	cfg := m.CurrentConfig(now)
	if cfg == nil || !cfg.enabled {
		if allowWhenDisabled {
			return cfg, true
		}
		httpx.WriteAPIError(w, http.StatusPreconditionRequired, httpx.CodePreconditionRequired, "请先启用管理密码后再配置接口令牌")
		return nil, false
	}
	if cfg.failClosed {
		httpx.WriteAPIError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, "鉴权配置不可用")
		return nil, false
	}
	clientIP := m.RateLimitClientKey(cfg, r)
	if blocked, retryAfter := m.CheckRateLimit(clientIP, now); blocked {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		httpx.WriteJSONStatus(w, http.StatusTooManyRequests, map[string]any{
			"ok":            false,
			"code":          httpx.CodeRateLimited,
			"error":         fmt.Sprintf("尝试次数过多，请 %d 秒后再试", retryAfter),
			"retryAfterSec": retryAfter,
		})
		return nil, false
	}
	if strings.TrimSpace(password) == "" {
		httpx.WriteAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "请输入当前管理密码以确认操作")
		return nil, false
	}
	select {
	case m.loginSem <- struct{}{}:
		defer func() { <-m.loginSem }()
	default:
		w.Header().Set("Retry-After", "2")
		httpx.WriteAPIError(w, http.StatusTooManyRequests, httpx.CodeBusy, "密码校验繁忙，请稍后再试")
		return nil, false
	}
	if !m.VerifyPassword(cfg, password) {
		m.RecordLoginFailure(clientIP, now)
		time.Sleep(150 * time.Millisecond)
		httpx.WriteAPIError(w, http.StatusForbidden, httpx.CodePasswordChangeFailed, "当前密码错误")
		return nil, false
	}
	m.ClearLoginFailures(clientIP)
	return cfg, true
}

func (m *Manager) HandleTokensList(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	snap := m.TokenSnapshot(time.Now())
	httpx.WriteJSON(w, map[string]any{
		"ok":          true,
		"authEnabled": snap.AuthEnabled,
		"authLocked":  snap.AuthLocked,
		"mcpEnabled":  snap.MCPEnabled,
		"corrupt":     snap.Corrupt,
		"epochReset":  snap.EpochReset,
		"tokens":      snap.Tokens,
	})
}

func (m *Manager) HandleTokenCreate(w http.ResponseWriter, r *http.Request, deps Deps) {
	if r.Method != http.MethodPost {
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		CurrentPassword string   `json:"currentPassword"`
		Name            string   `json:"name"`
		Scopes          []string `json:"scopes"`
		AllowedHosts    []string `json:"allowedHosts,omitempty"`
		TTLDays         int      `json:"ttlDays,omitempty"`
	}
	if err := httpx.DecodeJSONBody(w, r, &body, 8192); err != nil {
		httpx.WriteAPIError(w, http.StatusBadRequest, httpx.CodeInvalidJSON, "请求格式错误")
		return
	}
	cfg, ok := m.verifyAdminPassword(w, r, body.CurrentPassword)
	if !ok {
		return
	}
	masked, secret, err := m.CreateToken(cfg, body.Name, body.Scopes, body.AllowedHosts, body.TTLDays, time.Now())
	if err != nil {
		writeTokenError(w, err)
		return
	}
	deps.audit("security", "notice", fmt.Sprintf("创建接口令牌 %s", masked.Name), map[string]string{
		"tokenId": masked.ID,
		"scopes":  strings.Join(masked.Scopes, ","),
		"client":  httpx.ClientIP(r),
	})
	w.Header().Set("Cache-Control", "no-store")
	httpx.WriteJSON(w, map[string]any{
		"ok":     true,
		"token":  masked,
		"secret": secret,
	})
}

func (m *Manager) HandleTokenRevoke(w http.ResponseWriter, r *http.Request, deps Deps) {
	if r.Method != http.MethodPost {
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		ID              string `json:"id"`
	}
	if err := httpx.DecodeJSONBody(w, r, &body, 4096); err != nil {
		httpx.WriteAPIError(w, http.StatusBadRequest, httpx.CodeInvalidJSON, "请求格式错误")
		return
	}
	cfg, ok := m.verifyAdminPassword(w, r, body.CurrentPassword)
	if !ok {
		return
	}
	name, err := m.RevokeToken(cfg, body.ID, time.Now())
	if err != nil {
		writeTokenError(w, err)
		return
	}
	deps.audit("security", "notice", fmt.Sprintf("撤销接口令牌 %s", name), map[string]string{
		"tokenId": strings.TrimSpace(body.ID),
		"client":  httpx.ClientIP(r),
	})
	httpx.WriteJSON(w, map[string]any{"ok": true})
}

func (m *Manager) HandleMCPConfigGet(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	snap := m.TokenSnapshot(time.Now())
	httpx.WriteJSON(w, map[string]any{
		"ok":          true,
		"authEnabled": snap.AuthEnabled,
		"authLocked":  snap.AuthLocked,
		"mcpEnabled":  snap.MCPEnabled,
		"corrupt":     snap.Corrupt,
	})
}

func (m *Manager) HandleMCPConfigPost(w http.ResponseWriter, r *http.Request, deps Deps) {
	if r.Method != http.MethodPost {
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		CurrentPassword string `json:"currentPassword"`
		Enabled         bool   `json:"enabled"`
	}
	if err := httpx.DecodeJSONBody(w, r, &body, 4096); err != nil {
		httpx.WriteAPIError(w, http.StatusBadRequest, httpx.CodeInvalidJSON, "请求格式错误")
		return
	}
	cfg, ok := m.verifyAdminPassword(w, r, body.CurrentPassword)
	if !ok {
		return
	}
	if err := m.SetMCPEnabled(cfg, body.Enabled, time.Now()); err != nil {
		writeTokenError(w, err)
		return
	}
	summary := "关闭 MCP 服务"
	if body.Enabled {
		summary = "开启 MCP 服务"
	}
	deps.audit("security", "notice", summary, map[string]string{
		"enabled": strconv.FormatBool(body.Enabled),
		"client":  httpx.ClientIP(r),
	})
	httpx.WriteJSON(w, map[string]any{"ok": true, "mcpEnabled": body.Enabled})
}

func writeTokenError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrDisabled):
		httpx.WriteAPIError(w, http.StatusPreconditionRequired, httpx.CodePreconditionRequired, "请先启用管理密码后再配置接口令牌")
	case errors.Is(err, ErrTokenStoreCorrupt):
		httpx.WriteAPIError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, err.Error())
	case errors.Is(err, ErrTokenLimitReached):
		httpx.WriteAPIError(w, http.StatusConflict, httpx.CodeLimitReached, err.Error())
	case errors.Is(err, ErrTokenNotFound):
		httpx.WriteAPIError(w, http.StatusNotFound, httpx.CodeNotFound, err.Error())
	case errors.Is(err, ErrInvalidTokenName), errors.Is(err, ErrInvalidTokenScope), errors.Is(err, ErrInvalidHostScope), errors.Is(err, ErrInvalidTokenTTL):
		httpx.WriteAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, err.Error())
	default:
		httpx.WriteAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "保存接口令牌失败")
	}
}
