//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationrelease"
)

// A Web-only upgrade may still share its data and installation directory
// with an older local collector. Keep its jobs alive until Web shutdown.
type legacyBoardMarket struct {
	mu      sync.Mutex
	ctx     context.Context
	workers sync.WaitGroup
	market  stationboard.Market
}

func (m *legacyBoardMarket) serve(ctx context.Context) func() {
	m.mu.Lock()
	m.ctx = ctx
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.ctx = nil
		m.mu.Unlock()
		m.workers.Wait()
	}
}

func (m *legacyBoardMarket) request(base, version string, data object) (int, object) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx == nil || m.ctx.Err() != nil {
		return 503, object{"error": "当前工位正在重启，请稍后刷新插件目录。", "code": "backend-unavailable"}
	}
	return m.market.Request(m.ctx, &m.workers, base, version, data)
}

// Probe before a POST. A failed or ambiguous installation reply must never
// cause a second installation on this host or on the collector.
func (s *Server) boardPlugin(w http.ResponseWriter, r *http.Request, c *invocation, body []byte) {
	link := s.cfg.Backend
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	resp, e := link.send(ctx, http.MethodGet, r.URL.Path, nil, c.headers, nil)
	if e != nil {
		message := "无法读取采集器的板控插件目录"
		if errors.Is(e, backendAuthError) {
			message = backendAuthError.Error()
		}
		failure(w, 503, message, "backend-unavailable")
		return
	}
	defer resp.Body.Close()
	doc, e := readObject(resp.Body, 16384)
	if e != nil {
		failure(w, 503, "无法读取采集器的板控插件目录", "backend-unavailable")
		return
	}
	if ctx.Err() != nil {
		failure(w, 503, "读取采集器的板控插件目录超时", "backend-unavailable")
		return
	}
	if !s.current(r, c.principal) {
		s.unauthorized(w, r)
		return
	}
	if resp.StatusCode == 404 && len(doc) == 2 && doc["code"] == "not-found" && doc["error"] == "not found" {
		base, version := s.cfg.Agent.Base, s.cfg.PackageVersion
		if link.token == "" && link.origin == "http://localhost" && filepath.IsAbs(base) && stationrelease.ValidVersion(version) {
			status, payload := s.plugins.request(base, version, c.payload)
			reply(w, status, payload)
			return
		}
		const reason = "当前工位版本尚未提供板控插件在线安装，请升级工位安装包。"
		if c.post {
			failure(w, 409, reason, "conflict")
		} else {
			reply(w, 200, object{"available": false, "plugins": []object{}, "unavailable_reason": reason})
		}
		return
	}
	if resp.StatusCode == 200 {
		available, ok := doc["available"].(bool)
		if _, list := doc["plugins"].([]any); !ok || !list {
			failure(w, 503, "无法读取采集器的板控插件目录", "backend-unavailable")
			return
		}
		if !available {
			reason := str(doc, "unavailable_reason")
			if reason == "" {
				reason = "请在连接控制器的板卡后端安装插件。"
			}
			if c.post {
				failure(w, 409, reason, "conflict")
				return
			}
			doc["unavailable_reason"] = reason
		}
		if c.post {
			s.proxy(w, r, c, body)
			return
		}
	}
	reply(w, resp.StatusCode, doc)
}
