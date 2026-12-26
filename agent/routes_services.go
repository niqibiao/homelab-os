package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"homelab-agent/internal/auth"
	"homelab-agent/internal/httpx"
	"homelab-agent/internal/mcp"
	"homelab-agent/internal/registry"
)

const wanRateFreshnessMs = 15_000

type servicesRoutes struct{ a *Agent }

func (h servicesRoutes) register(mux *http.ServeMux) {
	mux.HandleFunc("/api/v1/services", h.handleServices)
	mux.HandleFunc("/api/v1/services/bind", h.handleServiceBind)
	mux.HandleFunc("/api/v1/services/delete", h.handleServiceDelete)
	mux.HandleFunc("/api/v1/ai/overview", h.handleAIOverview)
	mux.HandleFunc("/api/v1/ai/devices", h.handleAIDevices)
}

func (h servicesRoutes) store() *registry.Store {
	if h.a != nil && h.a.sub.services != nil {
		return h.a.sub.services
	}
	return registry.NewStore("")
}

func actorFromRequest(r *http.Request) registry.Actor {
	dec, ok := auth.DecisionFromContext(r.Context())
	if ok && dec.Method == "token" && dec.Token != nil {
		return registry.Actor{
			IsAdmin:      false,
			TokenID:      dec.Token.ID,
			Label:        dec.Token.Name,
			AllowedHosts: dec.Token.AllowedHosts,
		}
	}
	label := "console"
	if ok && dec.Label != "" {
		label = dec.Label
	}
	return registry.Actor{IsAdmin: true, Label: label}
}

func auditServiceOp(a *Agent, category, source, action, tokenID, clientAddr, hostKey, serviceID, result, errKind, summary, level string) {
	if a == nil {
		return
	}
	if category == "" {
		category = "operation"
	}
	if level == "" {
		level = "info"
	}
	fields := map[string]string{
		"source": source,
		"action": action,
		"result": result,
		"client": clientAddr,
	}
	if source == "mcp" && action != "" {
		fields["tool"] = action
	}
	if tokenID != "" {
		fields["tokenId"] = tokenID
	}
	if hostKey != "" {
		fields["host"] = hostKey
	}
	if serviceID != "" {
		fields["serviceId"] = serviceID
	}
	if errKind != "" {
		fields["errorKind"] = errKind
	}
	a.recordAudit(category, level, summary, fields)
}

func isPortUpStatus(status string) bool {
	s := strings.ToLower(strings.TrimSpace(status))
	return s == "up" || strings.HasPrefix(s, "up-")
}

func (h servicesRoutes) hostContext() registry.HostContext {
	a := h.a
	site := a.siteConfig()
	gwIP := ""
	if site != nil {
		gwIP = strings.TrimSpace(site.GatewayIP)
	}
	if gwIP == "" {
		if _, gwAddr, ok := detectGatewayLANv4(); ok && gwAddr.IsValid() {
			gwIP = gwAddr.String()
		}
	}
	gwName := "HomeLab Gateway"
	if site != nil {
		gwName = site.RouterDisplayName()
	}
	return registry.HostContext{
		GatewayIP:   gwIP,
		GatewayName: gwName,
		IsLANHostIP: site.IsLANHostIP,
		LookupMACByIP: func(ip string) (string, bool) {
			a.clients.mu.Lock()
			defer a.clients.mu.Unlock()
			if a.clients.ipConflicts[ip] {
				return "", true
			}
			var matched []string
			for mac, mappedIP := range a.clients.macToIPv4 {
				if mappedIP == ip {
					matched = append(matched, mac)
				}
			}
			if len(matched) > 1 {
				return "", true
			}
			if len(matched) == 1 {
				return matched[0], false
			}
			if mac := a.clients.ipToMac[ip]; mac != "" {
				return mac, false
			}
			return "", false
		},
		LookupIPByMAC: func(mac string) string {
			a.clients.mu.Lock()
			defer a.clients.mu.Unlock()
			return a.clients.macToIPv4[strings.ToUpper(mac)]
		},
		LookupNameByMAC: func(mac string) string {
			u := strings.ToUpper(mac)
			a.clients.mu.Lock()
			alias := a.clients.aliases[u]
			ip := a.clients.macToIPv4[u]
			ipName := a.clients.ipToName[ip]
			a.clients.mu.Unlock()
			if alias != "" {
				return alias
			}
			if ipName != "" {
				return ipName
			}
			a.cache.mu.RLock()
			defer a.cache.mu.RUnlock()
			for _, c := range a.cache.cachedClients {
				if strings.EqualFold(c.MAC, u) {
					if c.Alias != "" {
						return c.Alias
					}
					return c.Hostname
				}
			}
			if site != nil {
				if tl := site.TopologyLayout; tl != nil && tl.OpticalModem != nil && strings.EqualFold(tl.OpticalModem.MAC, u) && tl.OpticalModem.Name != "" {
					return tl.OpticalModem.Name
				}
				if kh, ok := site.LookupKnownHost(u, ""); ok && kh.Name != "" {
					return kh.Name
				}
			}
			return ""
		},
	}
}

func writeRegistryError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, registry.ErrStoreCorrupt):
		writeAPIError(w, http.StatusServiceUnavailable, httpx.CodeServiceUnavailable, err.Error())
	case errors.Is(err, registry.ErrNotFound):
		writeAPIError(w, http.StatusNotFound, httpx.CodeNotFound, err.Error())
	case errors.Is(err, registry.ErrAdminOnly), errors.Is(err, registry.ErrHostForbidden), errors.Is(err, registry.ErrHostIdentityLocked):
		writeAPIError(w, http.StatusForbidden, httpx.CodeForbidden, err.Error())
	case errors.Is(err, registry.ErrOwnershipConflict), errors.Is(err, registry.ErrRevisionConflict), errors.Is(err, registry.ErrHostConflict), errors.Is(err, registry.ErrServiceDuplicate):
		writeAPIError(w, http.StatusConflict, httpx.CodeConflict, err.Error())
	case errors.Is(err, registry.ErrLimitReached), errors.Is(err, registry.ErrHostLimitReached):
		writeAPIError(w, http.StatusConflict, httpx.CodeLimitReached, err.Error())
	case errors.Is(err, registry.ErrInvalidName), errors.Is(err, registry.ErrInvalidPort), errors.Is(err, registry.ErrInvalidProto),
		errors.Is(err, registry.ErrInvalidPath), errors.Is(err, registry.ErrInvalidNote), errors.Is(err, registry.ErrInvalidExternalKey),
		errors.Is(err, registry.ErrInvalidHost), errors.Is(err, registry.ErrInvalidIP):
		writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "保存宿主机服务失败")
	}
}

func (h servicesRoutes) handleServices(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		q := r.URL.Query()
		list, corrupt, err := h.store().List(registry.ListFilter{
			HostKind: q.Get("hostKind"),
			MAC:      q.Get("mac"),
			IP:       q.Get("ip"),
			Query:    q.Get("q"),
		}, actorFromRequest(r), h.hostContext())
		if err != nil {
			writeRegistryError(w, err)
			return
		}
		total := len(list)
		page := list
		resp := map[string]any{
			"ok":      true,
			"corrupt": corrupt,
			"total":   total,
		}
		if rawLimit := strings.TrimSpace(q.Get("limit")); rawLimit != "" {
			limit, _ := strconv.Atoi(rawLimit)
			offset, _ := strconv.Atoi(q.Get("offset"))
			if limit <= 0 {
				limit = 30
			}
			if limit > 100 {
				limit = 100
			}
			if offset < 0 {
				offset = 0
			}
			if offset > total {
				offset = total
			}
			end := min(offset+limit, total)
			page = list[offset:end]
			resp["offset"] = offset
			resp["limit"] = limit
			resp["hasMore"] = end < total
			if end < total {
				resp["nextOffset"] = end
			}
		}
		resp["count"] = len(page)
		resp["services"] = page
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, resp)
	case http.MethodPost:
		var in registry.UpsertInput
		if err := decodeJSONBody(w, r, &in, 8192); err != nil {
			writeDecodeJSONError(w, err, "请求格式错误")
			return
		}
		actor := actorFromRequest(r)
		src := "rest"
		if actor.IsAdmin {
			src = "console"
		}
		svc, outcome, err := h.store().Upsert(in, actor, h.hostContext(), time.Now())
		if err != nil {
			auditServiceOp(h.a, "operation", src, "upsert", actor.TokenID, clientIP(r), in.HostKind, in.ID, "rejected", mcp.ClassifyServiceErr(err), "登记宿主机服务未执行", "info")
			writeRegistryError(w, err)
			return
		}
		auditServiceOp(h.a, "operation", src, "upsert", actor.TokenID, clientIP(r), svc.Host.Key(), svc.ID, outcome, "", fmt.Sprintf("登记宿主机服务 %s (%s/%d)", svc.Name, svc.Proto, svc.Port), "info")
		writeJSON(w, map[string]any{
			"ok":        true,
			"outcome":   outcome,
			"unchanged": outcome == registry.OutcomeUnchanged,
			"service":   svc,
		})
	default:
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
	}
}

func (h servicesRoutes) handleServiceBind(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ID               string `json:"id"`
		HostKind         string `json:"hostKind"`
		MAC              string `json:"mac"`
		ExpectedRevision int64  `json:"expectedRevision"`
	}
	if err := decodeJSONBody(w, r, &body, 4096); err != nil {
		writeDecodeJSONError(w, err, "请求格式错误")
		return
	}
	actor := actorFromRequest(r)
	svc, err := h.store().Bind(body.ID, body.HostKind, body.MAC, body.ExpectedRevision, actor, h.hostContext(), time.Now())
	if err != nil {
		auditServiceOp(h.a, "operation", "console", "bind", actor.TokenID, clientIP(r), body.HostKind, body.ID, "rejected", mcp.ClassifyServiceErr(err), "绑定宿主机服务未执行", "info")
		writeRegistryError(w, err)
		return
	}
	auditServiceOp(h.a, "operation", "console", "bind", actor.TokenID, clientIP(r), svc.Host.Key(), svc.ID, "bound", "", fmt.Sprintf("绑定宿主机服务 %s 到 %s", svc.Name, svc.Host.Key()), "info")
	writeJSON(w, map[string]any{"ok": true, "service": svc})
}

func (h servicesRoutes) handleServiceDelete(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	var body struct {
		ID               string `json:"id"`
		ExpectedRevision int64  `json:"expectedRevision"`
	}
	if err := decodeJSONBody(w, r, &body, 4096); err != nil {
		writeDecodeJSONError(w, err, "请求格式错误")
		return
	}
	actor := actorFromRequest(r)
	removed, err := h.store().Delete(body.ID, body.ExpectedRevision, actor)
	if err != nil {
		auditServiceOp(h.a, "operation", "console", "delete", actor.TokenID, clientIP(r), "", body.ID, "rejected", mcp.ClassifyServiceErr(err), "删除宿主机服务未执行", "info")
		writeRegistryError(w, err)
		return
	}
	auditServiceOp(h.a, "operation", "console", "delete", actor.TokenID, clientIP(r), removed.Host.Key(), removed.ID, "deleted", "", fmt.Sprintf("删除宿主机服务 %s (%s/%d)", removed.Name, removed.Proto, removed.Port), "notice")
	writeJSON(w, map[string]any{"ok": true})
}

func (h servicesRoutes) handleAIOverview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"ok":       true,
		"overview": aiBackend(h).Overview(r.Context()),
	})
}

func (h servicesRoutes) handleAIDevices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	res := aiBackend(h).ListDevices(r.Context(), mcp.DeviceListRequest{
		OnlineOnly: q.Get("onlineOnly") == "1" || q.Get("onlineOnly") == "true",
		Band:       q.Get("band"),
		Query:      q.Get("q"),
		Limit:      limit,
		Offset:     offset,
	}, actorFromRequest(r))
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, map[string]any{
		"ok":      true,
		"total":   res.Total,
		"offset":  res.Offset,
		"limit":   res.Limit,
		"devices": res.Devices,
	})
}

// aiBackend is the single shared business adapter used by both REST /api/v1/ai/* and /mcp.
type aiBackend struct{ a *Agent }

func (b aiBackend) MCPEnabled(now time.Time) bool {
	if b.a == nil || b.a.sub.auth == nil || b.a.sub.auth.mgr() == nil {
		return false
	}
	return b.a.sub.auth.mgr().MCPEnabled(now)
}

func (b aiBackend) Overview(_ context.Context) mcp.OverviewSummary {
	a := b.a
	now := time.Now()
	a.cache.mu.RLock()
	sys := a.cache.cachedSystem
	clients := append([]ClientTelemetry(nil), a.cache.cachedClients...)
	ports := append([]PortTelemetry(nil), a.cache.cachedPorts...)
	disks := append([]DiskTelemetry(nil), a.cache.cachedDisks...)
	dockers := append([]DockerTelemetry(nil), a.cache.cachedDocker...)
	ts := a.cache.tailscale
	a.cache.mu.RUnlock()

	a.mihomo.mu.Lock()
	mihomoMode := a.mihomo.mihomoMode
	mihomoOnline := a.mihomo.mihomoVersion != "" || mihomoMode != ""
	a.mihomo.mu.Unlock()

	onlineClients := 0
	for _, c := range clients {
		if c.Online {
			onlineClients++
		}
	}
	portsUp := 0
	wanPortDown := false
	for _, p := range ports {
		if isPortUpStatus(p.Status) {
			portsUp++
		} else if p.WAN {
			wanPortDown = true
		}
	}
	var dockerRunningPtr, dockerTotalPtr *int
	if a.siteConfig().ContainersEnabled() {
		dockerRunning := 0
		for _, d := range dockers {
			if strings.HasPrefix(strings.ToLower(d.Status), "up") || strings.EqualFold(d.Status, "running") {
				dockerRunning++
			}
		}
		total := len(dockers)
		dockerRunningPtr = &dockerRunning
		dockerTotalPtr = &total
	}
	activeControls := 0
	if a.sub.ctl != nil && a.sub.ctl.run != nil {
		a.sub.ctl.mu.Lock()
		activeControls += len(a.sub.ctl.st.Entries)
		a.sub.ctl.mu.Unlock()
	}
	if a.sub.policy6 != nil {
		activeControls += int(a.sub.policy6.activeCount.Load())
	}
	svcTotal := 0
	if a.sub.services != nil {
		svcTotal, _, _ = a.sub.services.CountByHost()
	}

	out := mcp.OverviewSummary{
		Host:            sys.Host,
		OSVersion:       sys.OSVersion,
		UptimeSec:       sys.UptimeSec,
		CPUPct:          sys.CPUPct,
		TempC:           sys.TempC,
		MemUsedGB:       sys.MemUsedGB,
		MemTotalGB:      sys.MemTotalGB,
		FanRPM:          sys.FanRPM,
		WANOnline:       sys.WanOnline,
		WANLatencyMs:    sys.WanLatencyMs,
		OnlineDevices:   onlineClients,
		TotalDevices:    len(clients),
		ActiveControls:  activeControls,
		ServiceCount:    svcTotal,
		DockerRunning:   dockerRunningPtr,
		DockerTotal:     dockerTotalPtr,
		TailscaleOnline: ts.Online,
		TailscalePeers:  ts.DirectPeers + ts.RelayPeers,
		MihomoOnline:    mihomoOnline,
		MihomoMode:      mihomoMode,
		PortsUp:         portsUp,
		PortsTotal:      len(ports),
		DiskCount:       len(disks),
	}
	nowMs := now.UnixMilli()
	a.rates.mu.Lock()
	if n := len(a.rates.wanRates); n > 0 && !a.rates.wanRatePending && !wanPortDown {
		last := a.rates.wanRates[n-1]
		if last.At > 0 && nowMs-last.At <= wanRateFreshnessMs && last.At <= nowMs+2000 && last.Up >= 0 && last.Down >= 0 {
			up := round2(float64(last.Up) * 8 / 1e6)
			down := round2(float64(last.Down) * 8 / 1e6)
			out.WANUpMbps = &up
			out.WANDownMbps = &down
		}
	}
	a.rates.mu.Unlock()
	if a.sub.traffic != nil {
		if totals := a.sub.traffic.totals24h(now); totals != nil {
			tVal, pVal := totals.Total, totals.Proxy
			out.Traffic24hTotal = &tVal
			out.Traffic24hProxy = &pVal
		}
	}
	return out
}

func actorAllowsHost(actor registry.Actor, kind, mac string) bool {
	if actor.IsAdmin || len(actor.AllowedHosts) == 0 {
		return true
	}
	if kind == registry.HostKindGateway {
		return slices.Contains(actor.AllowedHosts, auth.HostScopeGateway)
	}
	norm := auth.NormalizeMAC(mac)
	return norm != "" && slices.Contains(actor.AllowedHosts, norm)
}

func (b aiBackend) ListDevices(_ context.Context, req mcp.DeviceListRequest, actor registry.Actor) mcp.DeviceListResult {
	a := b.a
	a.cache.mu.RLock()
	clients := append([]ClientTelemetry(nil), a.cache.cachedClients...)
	a.cache.mu.RUnlock()

	var byMAC map[string]int
	if a.sub.services != nil {
		_, byMAC, _ = a.sub.services.CountByHost()
	}

	bandFilter := strings.ToLower(strings.TrimSpace(req.Band))
	q := strings.ToLower(strings.TrimSpace(req.Query))
	matched := make([]mcp.DeviceSummary, 0, len(clients))
	for _, c := range clients {
		if !actorAllowsHost(actor, registry.HostKindDevice, c.MAC) {
			continue
		}
		if req.OnlineOnly && !c.Online {
			continue
		}
		if bandFilter != "" && strings.ToLower(c.Band) != bandFilter {
			continue
		}
		if q != "" {
			hay := strings.ToLower(c.Alias + " " + c.DisplayName + " " + c.DiscoveredName + " " + c.Hostname + " " + c.Model + " " + c.IP + " " + c.MAC)
			if !strings.Contains(hay, q) {
				continue
			}
		}
		name := c.Alias
		if name == "" && c.DisplayName != "" {
			name = mcp.SanitizeDeviceHostname(c.DisplayName)
		}
		if name == "" {
			name = mcp.SanitizeDeviceHostname(c.Hostname)
		}
		matched = append(matched, mcp.DeviceSummary{
			MAC:          c.MAC,
			IP:           c.IP,
			Name:         name,
			Alias:        c.Alias,
			Model:        c.Model,
			Online:       c.Online,
			FixedIP:      c.FixedIP,
			Band:         c.Band,
			Uplink:       c.UplinkNode,
			SignalDbm:    c.SignalDbm,
			RxMbps:       c.RxMbps,
			TxMbps:       c.TxMbps,
			ServiceCount: byMAC[strings.ToUpper(c.MAC)],
		})
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 30
	}
	if limit > 100 {
		limit = 100
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	total := len(matched)
	if offset > total {
		offset = total
	}
	end := min(offset+limit, total)
	return mcp.DeviceListResult{
		Total:   total,
		Offset:  offset,
		Limit:   limit,
		Devices: matched[offset:end],
	}
}

func (b aiBackend) GetDevice(_ context.Context, req mcp.DeviceGetRequest, actor registry.Actor) (mcp.DeviceDetailResult, error) {
	a := b.a
	sr := servicesRoutes(b)
	hc := sr.hostContext()
	if req.Gateway {
		if !actorAllowsHost(actor, registry.HostKindGateway, "") {
			return mcp.DeviceDetailResult{}, registry.ErrHostForbidden
		}
		a.cache.mu.RLock()
		sys := a.cache.cachedSystem
		a.cache.mu.RUnlock()
		svcs, _, err := sr.store().List(registry.ListFilter{HostKind: registry.HostKindGateway}, actor, hc)
		if err != nil {
			return mcp.DeviceDetailResult{}, err
		}
		return mcp.DeviceDetailResult{
			Kind: registry.HostKindGateway,
			Gateway: &mcp.GatewaySummary{
				Name:      hc.GatewayName,
				LanIP:     hc.GatewayIP,
				OSVersion: sys.OSVersion,
				UptimeSec: sys.UptimeSec,
				WANOnline: sys.WanOnline,
			},
			ServicesTotal: len(svcs),
			Services:      svcs,
		}, nil
	}
	wantMAC := auth.NormalizeMAC(req.MAC)
	wantIP := strings.TrimSpace(req.IP)
	if wantMAC == "" && wantIP == "" {
		return mcp.DeviceDetailResult{}, errors.New("请提供 mac、ip 或 gateway=true")
	}
	if wantMAC != "" && !actorAllowsHost(actor, registry.HostKindDevice, wantMAC) {
		return mcp.DeviceDetailResult{}, registry.ErrHostForbidden
	}
	a.cache.mu.RLock()
	clients := append([]ClientTelemetry(nil), a.cache.cachedClients...)
	a.cache.mu.RUnlock()
	for _, c := range clients {
		if (wantMAC != "" && strings.EqualFold(c.MAC, wantMAC)) || (wantIP != "" && c.IP == wantIP) {
			if !actorAllowsHost(actor, registry.HostKindDevice, c.MAC) {
				return mcp.DeviceDetailResult{}, registry.ErrHostForbidden
			}
			svcs, _, err := sr.store().List(registry.ListFilter{MAC: c.MAC}, actor, hc)
			if err != nil {
				return mcp.DeviceDetailResult{}, err
			}
			name := c.Alias
			if name == "" && c.DisplayName != "" {
				name = mcp.SanitizeDeviceHostname(c.DisplayName)
			}
			if name == "" {
				name = mcp.SanitizeDeviceHostname(c.Hostname)
			}
			dev := mcp.DeviceSummary{
				MAC:          c.MAC,
				IP:           c.IP,
				Name:         name,
				Alias:        c.Alias,
				Model:        c.Model,
				Online:       c.Online,
				FixedIP:      c.FixedIP,
				Band:         c.Band,
				Uplink:       c.UplinkNode,
				SignalDbm:    c.SignalDbm,
				RxMbps:       c.RxMbps,
				TxMbps:       c.TxMbps,
				ServiceCount: len(svcs),
			}
			return mcp.DeviceDetailResult{
				Kind:          registry.HostKindDevice,
				Device:        &dev,
				ServicesTotal: len(svcs),
				Services:      svcs,
			}, nil
		}
	}
	return mcp.DeviceDetailResult{}, errors.New("未找到匹配设备")
}

func (b aiBackend) ListServices(_ context.Context, filter registry.ListFilter, actor registry.Actor) ([]registry.ResolvedService, error) {
	sr := servicesRoutes(b)
	list, _, err := sr.store().List(filter, actor, sr.hostContext())
	return list, err
}

func (b aiBackend) UpsertService(_ context.Context, in registry.UpsertInput, actor registry.Actor) (registry.ResolvedService, string, error) {
	sr := servicesRoutes(b)
	return sr.store().Upsert(in, actor, sr.hostContext(), time.Now())
}
