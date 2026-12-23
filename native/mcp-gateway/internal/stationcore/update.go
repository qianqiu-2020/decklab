//go:build decklab_registry_slice

package stationcore

import (
	"net/http"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
)

type updatePeerKey struct{}

func updateDenied(w http.ResponseWriter, err error) {
	status := http.StatusLocked
	data := object{}
	if f, ok := err.(*stationsettings.Failure); ok {
		status = f.Status
		data["blocker"] = f.Blocker
		if f.TaskID != "" {
			data["blocking_task_id"] = f.TaskID
		}
	}
	respond(w, status, data, problem(status, err.Error()))
}

func (s *Station) updatePreflight(w http.ResponseWriter, r request) {
	s.jobs.mu.Lock()
	err := s.checkRestartIdle(r.ctx, true)
	s.jobs.mu.Unlock()
	if err != nil {
		updateDenied(w, err)
		return
	}
	respond(w, 200, object{"update_ready": true}, nil)
}

func (s *Station) serveUpdateLease(w http.ResponseWriter, raw *http.Request, r request) bool {
	if r.path != "local-update-lease" {
		return false
	}
	ctx := raw.Context()
	if ctx.Value(updatePeerKey{}) != true || r.data != nil || s.config.Settings == nil {
		respond(w, 403, nil, problem(403, "local system updater required"))
		return true
	}
	if !s.config.Settings.BeginUpdate() {
		respond(w, 423, nil, problem(423, "配置正在应用或工位仍有写入"))
		return true
	}
	defer s.config.Settings.EndUpdate()
	if e := s.prepareRestart(ctx, true); e != nil {
		updateDenied(w, e)
		return true
	}
	defer func() {
		s.jobs.mu.Lock()
		defer s.jobs.mu.Unlock()
		if s.ctx.Err() == nil {
			s.jobs.closing = false
		}
	}()
	// The installer holds the admission gate by keeping this socket open.
	c, b, e := http.NewResponseController(w).Hijack()
	if e != nil {
		return true
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(25 * time.Minute))
	if _, e = b.WriteString("HTTP/1.0 200 OK\r\nContent-Type: application/json\r\nContent-Length: 11\r\n\r\n{\"ok\":true}"); e == nil && b.Flush() == nil {
		_, _ = b.ReadByte()
	}
	return true
}
