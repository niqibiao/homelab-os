package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/httpx"
	"homelab-agent/internal/registry"
)

const (
	MaxRequestBytes       = 256 << 10
	MaxResponseBytes      = 128 << 10
	ModernProtocolVersion = "2026-07-28"

	errCodeParse       = -32700
	errCodeInvalidReq  = -32600
	errCodeMethodNF    = -32601
	errCodeInvalidArg  = -32602
	errCodeInternal    = -32603
	errCodeHeaderMatch = -32020
	errCodeBadVersion  = -32022
)

var SupportedVersions = []string{
	ModernProtocolVersion,
	"2025-11-25",
	"2025-06-18",
	"2025-03-26",
}

func isModernVersion(v string) bool {
	return v == ModernProtocolVersion
}

type AuditEvent struct {
	Category  string
	Level     string
	Summary   string
	TokenID   string
	Source    string
	Tool      string
	Host      string
	ServiceID string
	Result    string
	ErrorKind string
}

type OverviewSummary struct {
	Host            string   `json:"host"`
	OSVersion       string   `json:"osVersion,omitempty"`
	UptimeSec       int64    `json:"uptimeSec"`
	CPUPct          *float64 `json:"cpuPct,omitempty"`
	TempC           *float64 `json:"tempC,omitempty"`
	MemUsedGB       *float64 `json:"memUsedGb,omitempty"`
	MemTotalGB      *float64 `json:"memTotalGb,omitempty"`
	FanRPM          *int     `json:"fanRpm,omitempty"`
	WANOnline       bool     `json:"wanOnline"`
	WANLatencyMs    *float64 `json:"wanLatencyMs,omitempty"`
	WANUpMbps       *float64 `json:"wanUpMbps,omitempty"`
	WANDownMbps     *float64 `json:"wanDownMbps,omitempty"`
	Traffic24hTotal *uint64  `json:"traffic24hTotalBytes,omitempty"`
	Traffic24hProxy *uint64  `json:"traffic24hProxyBytes,omitempty"`
	OnlineDevices   int      `json:"onlineDevices"`
	TotalDevices    int      `json:"totalDevices"`
	ActiveControls  int      `json:"activeControls"`
	ServiceCount    int      `json:"registeredServices"`
	DockerRunning   *int     `json:"dockerRunning,omitempty"`
	DockerTotal     *int     `json:"dockerTotal,omitempty"`
	TailscaleOnline bool     `json:"tailscaleOnline"`
	TailscalePeers  int      `json:"tailscalePeers"`
	MihomoOnline    bool     `json:"mihomoOnline"`
	MihomoMode      string   `json:"mihomoMode,omitempty"`
	PortsUp         int      `json:"portsUp"`
	PortsTotal      int      `json:"portsTotal"`
	DiskCount       int      `json:"diskCount"`
}

type DeviceListRequest struct {
	OnlineOnly bool   `json:"onlineOnly,omitempty"`
	Band       string `json:"band,omitempty"`
	Query      string `json:"query,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

type DeviceSummary struct {
	MAC          string  `json:"mac"`
	IP           string  `json:"ip"`
	Name         string  `json:"name"`
	Alias        string  `json:"alias,omitempty"`
	Model        string  `json:"model,omitempty"`
	Online       bool    `json:"online"`
	FixedIP      bool    `json:"fixedIp"`
	Band         string  `json:"band"`
	Uplink       string  `json:"uplink,omitempty"`
	SignalDbm    int     `json:"signalDbm,omitempty"`
	RxMbps       float64 `json:"rxMbps,omitempty"`
	TxMbps       float64 `json:"txMbps,omitempty"`
	ServiceCount int     `json:"serviceCount,omitempty"`
}

type DeviceListResult struct {
	Total   int             `json:"total"`
	Offset  int             `json:"offset"`
	Limit   int             `json:"limit"`
	Devices []DeviceSummary `json:"devices"`
}

type DeviceGetRequest struct {
	Gateway bool   `json:"gateway,omitempty"`
	MAC     string `json:"mac,omitempty"`
	IP      string `json:"ip,omitempty"`
}

type DeviceDetailResult struct {
	Kind              string                     `json:"kind"`
	Device            *DeviceSummary             `json:"device,omitempty"`
	Gateway           *GatewaySummary            `json:"gateway,omitempty"`
	ServicesTotal     int                        `json:"servicesTotal"`
	ServicesTruncated bool                       `json:"servicesTruncated,omitempty"`
	Services          []registry.ResolvedService `json:"services"`
}

type GatewaySummary struct {
	Name      string `json:"name"`
	LanIP     string `json:"lanIp,omitempty"`
	OSVersion string `json:"osVersion,omitempty"`
	UptimeSec int64  `json:"uptimeSec"`
	WANOnline bool   `json:"wanOnline"`
}

type Backend interface {
	MCPEnabled(now time.Time) bool
	Overview(ctx context.Context) OverviewSummary
	ListDevices(ctx context.Context, req DeviceListRequest, actor registry.Actor) DeviceListResult
	GetDevice(ctx context.Context, req DeviceGetRequest, actor registry.Actor) (DeviceDetailResult, error)
	ListServices(ctx context.Context, filter registry.ListFilter, actor registry.Actor) ([]registry.ResolvedService, error)
	UpsertService(ctx context.Context, in registry.UpsertInput, actor registry.Actor) (registry.ResolvedService, string, error)
}

type Server struct {
	Version string
	Backend Backend
	Audit   func(AuditEvent)
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func acceptsJSON(accept string) bool {
	s := strings.TrimSpace(accept)
	if s == "" {
		return true
	}
	for _, part := range strings.Split(s, ",") {
		media := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(media, "application/json") || media == "*/*" || strings.EqualFold(media, "application/*") {
			return true
		}
	}
	return false
}

func extractMetaObject(rawParams json.RawMessage) map[string]any {
	if len(rawParams) == 0 {
		return nil
	}
	var env struct {
		Meta map[string]any `json:"_meta"`
	}
	if err := json.Unmarshal(rawParams, &env); err != nil {
		return nil
	}
	return env.Meta
}

func extractToolName(rawParams json.RawMessage) string {
	if len(rawParams) == 0 {
		return ""
	}
	var p struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(rawParams, &p); err != nil {
		return ""
	}
	return strings.TrimSpace(p.Name)
}

func writeRPC(w http.ResponseWriter, status int, version string, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if version != "" {
		w.Header().Set("MCP-Protocol-Version", version)
	}
	payload, err := json.Marshal(resp)
	if err != nil || len(payload) > MaxResponseBytes {
		fallback := rpcResponse{
			JSONRPC: "2.0",
			ID:      resp.ID,
			Error:   &rpcError{Code: errCodeInternal, Message: "response exceeds size budget"},
		}
		payload, _ = json.Marshal(fallback)
		status = http.StatusInternalServerError
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

func isNotification(id json.RawMessage) bool {
	trimmed := strings.TrimSpace(string(id))
	return trimmed == "" || trimmed == "null"
}

func httpStatusForRPC(modern bool, resp rpcResponse) int {
	if resp.Error == nil {
		return http.StatusOK
	}
	if !modern {
		return http.StatusOK
	}
	switch resp.Error.Code {
	case errCodeMethodNF:
		return http.StatusNotFound
	case errCodeInvalidArg, errCodeInvalidReq, errCodeParse, errCodeHeaderMatch, errCodeBadVersion:
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	dec, ok := auth.DecisionFromContext(r.Context())
	if !ok || !dec.Authenticated || dec.Method != "token" || dec.Token == nil {
		httpx.WriteAPIError(w, http.StatusUnauthorized, httpx.CodeUnauthorized, "unauthorized")
		return
	}
	if s.Backend == nil || !s.Backend.MCPEnabled(time.Now()) {
		httpx.WriteAPIError(w, http.StatusNotFound, httpx.CodeNotFound, "MCP 服务未启用")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		httpx.WriteAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	if !acceptsJSON(r.Header.Get("Accept")) {
		httpx.WriteAPIError(w, http.StatusNotAcceptable, httpx.CodeBadRequest, "client must accept application/json")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBytes+1))
	if err != nil {
		writeRPC(w, http.StatusBadRequest, "", rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: errCodeParse, Message: "read request body failed"}})
		return
	}
	if len(raw) > MaxRequestBytes {
		httpx.WriteAPIError(w, http.StatusRequestEntityTooLarge, httpx.CodePayloadTooLarge, "请求体超出大小限制")
		return
	}
	var req rpcRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		writeRPC(w, http.StatusBadRequest, "", rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: errCodeParse, Message: "invalid json"}})
		return
	}
	if req.JSONRPC != "2.0" || strings.TrimSpace(req.Method) == "" {
		writeRPC(w, http.StatusBadRequest, "", rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: errCodeInvalidReq, Message: "invalid json-rpc request"}})
		return
	}

	effVer, hdrErr := validateHeadersAndVersion(r, req)
	if hdrErr != nil {
		id := req.ID
		if len(id) == 0 {
			id = json.RawMessage("null")
		}
		writeRPC(w, http.StatusBadRequest, "", rpcResponse{JSONRPC: "2.0", ID: id, Error: hdrErr})
		return
	}
	if isNotification(req.ID) {
		if effVer != "" {
			w.Header().Set("MCP-Protocol-Version", effVer)
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	resp, respVer := s.dispatch(ctx, req, effVer, dec.Token)
	status := httpStatusForRPC(isModernVersion(effVer) || isModernVersion(respVer), resp)
	writeRPC(w, status, respVer, resp)
}

func decodeMcpNameHeader(raw string) (string, error) {
	const prefix = "=?base64?"
	const suffix = "?="
	if strings.HasPrefix(raw, prefix) {
		if !strings.HasSuffix(raw, suffix) || len(raw) < len(prefix)+len(suffix) {
			return "", errors.New("malformed base64 sentinel in Mcp-Name header")
		}
		payload := raw[len(prefix) : len(raw)-len(suffix)]
		decoded, err := base64.StdEncoding.DecodeString(payload)
		if err != nil {
			return "", errors.New("invalid base64 in Mcp-Name header")
		}
		if !utf8.Valid(decoded) {
			return "", errors.New("invalid utf-8 in base64 Mcp-Name header")
		}
		return string(decoded), nil
	}
	decoded, err := url.PathUnescape(raw)
	if err != nil {
		return "", errors.New("invalid percent-encoding in Mcp-Name header")
	}
	return decoded, nil
}

func validateHeadersAndVersion(r *http.Request, req rpcRequest) (string, *rpcError) {
	hdrVer := strings.TrimSpace(r.Header.Get("MCP-Protocol-Version"))
	meta := extractMetaObject(req.Params)
	metaVerRaw, _ := meta["io.modelcontextprotocol/protocolVersion"].(string)
	metaVer := strings.TrimSpace(metaVerRaw)
	_, hasClientCaps := meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
	hdrMethod := strings.TrimSpace(r.Header.Get("Mcp-Method"))
	rawHdrName := strings.TrimSpace(r.Header.Get("Mcp-Name"))

	if hdrVer != "" && metaVer != "" && hdrVer != metaVer {
		return "", &rpcError{Code: errCodeHeaderMatch, Message: "MCP-Protocol-Version header does not match _meta protocolVersion"}
	}
	if hdrMethod != "" && hdrMethod != req.Method {
		return "", &rpcError{Code: errCodeHeaderMatch, Message: "Mcp-Method header does not match JSON-RPC method"}
	}
	if rawHdrName != "" {
		decodedName, err := decodeMcpNameHeader(rawHdrName)
		if err != nil {
			return "", &rpcError{Code: errCodeHeaderMatch, Message: err.Error()}
		}
		if req.Method == "tools/call" {
			if toolName := extractToolName(req.Params); decodedName != toolName {
				return "", &rpcError{Code: errCodeHeaderMatch, Message: "Mcp-Name header does not match tool name"}
			}
		}
	}

	effVer := hdrVer
	if effVer == "" {
		effVer = metaVer
	}
	if effVer != "" && !slices.Contains(SupportedVersions, effVer) {
		return "", &rpcError{
			Code:    errCodeBadVersion,
			Message: "unsupported protocol version",
			Data: map[string]any{
				"supported": SupportedVersions,
				"requested": effVer,
			},
		}
	}

	// MCP 2026-07-28 Streamable HTTP requires mirrored routing headers and per-request _meta fields.
	if isModernVersion(effVer) || (effVer == "" && req.Method == "server/discover") {
		if hdrVer != ModernProtocolVersion {
			return "", &rpcError{Code: errCodeHeaderMatch, Message: "MCP-Protocol-Version header is required for 2026-07-28 requests"}
		}
		if hdrMethod == "" {
			return "", &rpcError{Code: errCodeHeaderMatch, Message: "Mcp-Method header is required for 2026-07-28 requests"}
		}
		if req.Method == "tools/call" && rawHdrName == "" {
			return "", &rpcError{Code: errCodeHeaderMatch, Message: "Mcp-Name header is required for 2026-07-28 tools/call requests"}
		}
		if !isNotification(req.ID) {
			if metaVer == "" {
				return "", &rpcError{Code: errCodeInvalidArg, Message: "params._meta['io.modelcontextprotocol/protocolVersion'] is required"}
			}
			if !hasClientCaps {
				return "", &rpcError{Code: errCodeInvalidArg, Message: "params._meta['io.modelcontextprotocol/clientCapabilities'] object is required"}
			}
		}
	}
	return effVer, nil
}

func (s *Server) dispatch(ctx context.Context, req rpcRequest, effVer string, tok *auth.TokenInfo) (rpcResponse, string) {
	ver := effVer
	modern := isModernVersion(effVer)

	switch req.Method {
	case "server/discover":
		if ver == "" {
			ver = ModernProtocolVersion
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"resultType":        "complete",
				"supportedVersions": SupportedVersions,
				"capabilities":      map[string]any{"tools": map[string]any{}},
				"_meta": map[string]any{
					"io.modelcontextprotocol/serverInfo": map[string]any{
						"name":    "homelab-os",
						"version": s.Version,
					},
				},
				"cacheScope": "private",
			},
		}, ver

	case "initialize":
		if modern {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: errCodeMethodNF, Message: "initialize was removed in 2026-07-28; use server/discover"},
			}, ver
		}
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 {
			if err := json.Unmarshal(req.Params, &p); err != nil {
				return rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: errCodeInvalidArg, Message: "invalid initialize params"}}, ver
			}
		}
		negVer := "2025-11-25"
		if p.ProtocolVersion != "" && !isModernVersion(p.ProtocolVersion) && slices.Contains(SupportedVersions, p.ProtocolVersion) {
			negVer = p.ProtocolVersion
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result: map[string]any{
				"protocolVersion": negVer,
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo": map[string]any{
					"name":    "homelab-os",
					"version": s.Version,
				},
			},
		}, negVer

	case "ping":
		if modern {
			return rpcResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &rpcError{Code: errCodeMethodNF, Message: "ping was removed in 2026-07-28"},
			}, ver
		}
		return rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}}, ver

	case "tools/list":
		res := map[string]any{"tools": listToolsForToken(tok)}
		if modern {
			res["resultType"] = "complete"
			res["cacheScope"] = "private"
		}
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Result:  res,
		}, ver

	case "tools/call":
		return s.handleToolCall(ctx, req, tok, modern), ver

	default:
		return rpcResponse{
			JSONRPC: "2.0",
			ID:      req.ID,
			Error:   &rpcError{Code: errCodeMethodNF, Message: "method not found"},
		}, ver
	}
}
