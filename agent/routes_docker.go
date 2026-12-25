package main

import (
	"encoding/json"
	"fmt"
	"homelab-agent/internal/httpx"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

var dockerContainerID = regexp.MustCompile("^[a-f0-9]{12,64}$")

type dockerRoutes struct{ a *Agent }

func (h dockerRoutes) register(mux *http.ServeMux) {
	a := h.a
	mux.HandleFunc("/api/v1/docker/", func(w http.ResponseWriter, r *http.Request) {
		if !requireContainers(w, a.siteConfig()) {
			return
		}
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/docker/"), "/")
		if len(parts) != 2 {
			writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "bad path")
			return
		}
		id, action := parts[0], parts[1]
		if !dockerContainerID.MatchString(id) {
			writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "invalid container id")
			return
		}
		if action == "logs" {
			if r.Method != http.MethodGet {
				writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
				return
			}
			tail := r.URL.Query().Get("tail")
			if tail == "" {
				tail = "80"
			}
			u := fmt.Sprintf("http://docker/containers/%s/logs?stdout=1&stderr=1&tail=%s&timestamps=1", url.PathEscape(id), url.QueryEscape(tail))
			resp, err := a.life.dockerClient.Get(u)
			if err != nil {
				log.Printf("docker logs request failed (%s): %v", id, err)
				writeAPIError(w, http.StatusBadGateway, httpx.CodeUpstreamError, "读取容器日志失败")
				return
			}
			defer resp.Body.Close()
			raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 512*1024))
			if readErr != nil {
				log.Printf("docker logs read failed (%s): %v", id, readErr)
				writeAPIError(w, http.StatusBadGateway, httpx.CodeUpstreamError, "读取容器日志失败")
				return
			}
			writeJSON(w, map[string]any{"ok": resp.StatusCode < 400, "lines": stripDockerMuxHeaders(raw)})
			return
		}
		if r.Method != http.MethodPost {
			writeAPIError(w, http.StatusMethodNotAllowed, httpx.CodeMethodNotAllowed, "method not allowed")
			return
		}
		if action != "start" && action != "stop" && action != "restart" {
			writeAPIError(w, http.StatusBadRequest, httpx.CodeBadRequest, "invalid action")
			return
		}
		info, reqErr := http.NewRequestWithContext(r.Context(), "GET", "http://docker/containers/"+id+"/json", nil)
		if reqErr != nil {
			log.Printf("docker inspect request build failed (%s): %v", id, reqErr)
			writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "无法构造容器检查请求")
			return
		}
		inspect, err := a.life.dockerClient.Do(info)
		if err != nil {
			log.Printf("docker inspect request failed (%s): %v", id, err)
			writeAPIError(w, http.StatusBadGateway, httpx.CodeUpstreamError, "无法确认容器")
			return
		}
		var item struct{ ID, Name string }
		rawInspect, readInspectErr := io.ReadAll(io.LimitReader(inspect.Body, 1<<20))
		inspect.Body.Close()
		err = readInspectErr
		if err == nil {
			err = json.Unmarshal(rawInspect, &item)
		}
		if err != nil || inspect.StatusCode != 200 || item.Name == "" || len(item.ID) != 64 || !dockerContainerID.MatchString(item.ID) || !strings.HasPrefix(item.ID, id) {
			writeAPIError(w, http.StatusBadGateway, httpx.CodeUpstreamError, "无法确认容器")
			return
		}
		name := strings.TrimPrefix(item.Name, "/")
		db := dockerBridge{a}
		if code, why := db.dockerActionGuard(r, name, action); code != 0 {
			writeAPIError(w, code, apiErrorCodeForStatus(code), why)
			return
		}
		id = item.ID
		req, reqErr := http.NewRequestWithContext(r.Context(), http.MethodPost, fmt.Sprintf("http://docker/containers/%s/%s", url.PathEscape(id), action), nil)
		if reqErr != nil {
			log.Printf("docker action request build failed (%s/%s): %v", id, action, reqErr)
			writeAPIError(w, http.StatusInternalServerError, httpx.CodeInternalError, "无法构造容器操作请求")
			return
		}
		resp, err := a.life.dockerActionClient.Do(req)
		if err != nil {
			log.Printf("docker action %s failed (%s): %v", action, id, err)
			writeAPIError(w, http.StatusBadGateway, httpx.CodeUpstreamError, "容器操作请求失败")
			return
		}
		defer resp.Body.Close()
		db.auditDockerAction(r, name, action, resp.StatusCode)
		if resp.StatusCode >= 400 {
			writeJSONStatus(w, http.StatusBadGateway, map[string]any{"ok": false, "status": resp.StatusCode})
			return
		}
		dockers := db.readDocker()
		a.cache.mu.Lock()
		a.cache.cachedDocker = dockers
		a.cache.mu.Unlock()
		a.publishTelemetryOnce()
		writeJSON(w, map[string]any{"ok": true, "status": resp.StatusCode})
	})

	// ==================== NIKKI / MIHOMO CONTROL ====================
}
