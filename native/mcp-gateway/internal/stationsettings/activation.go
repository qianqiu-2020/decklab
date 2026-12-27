package stationsettings

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

var (
	revisionID = regexp.MustCompile(`^[a-f0-9]{64}$`)
	restarts   = set("restarting-web restarting-backend restarting-windows")
	phases     = set("restarting-web restarting-backend restarting-windows validating-settings checking-web-listener checking-service-paths checking-backend-config checking-collector-idle waiting-collector-ready requesting-collector-restart waiting-collector-revision collector-revision-active revision-active")
	modes      = set("web web-and-collector backend windows")
	states     = set("applying applied failed unknown interrupted")
	blockers   = set("active-api active-tasks board-holds serial-occupied file-transfer session-starting terminal-session desktop-session")
)

// Only known phases and status codes may enter diagnostics. Saved records
// from earlier releases are untrusted, even on a private filesystem.
func validReceipt(m Object) bool {
	if !only(m, "revision", "phase", "mode", "state", "steps", "http_status", "blocker") || !states[str(m, "state")] || !modes[str(m, "mode")] || !revisionID.MatchString(str(m, "revision")) {
		return false
	}
	if has(m, "blocker") && !blockers[str(m, "blocker")] || has(m, "http_status") && !integer(m["http_status"], 400, 599) {
		return false
	}
	steps, _ := m["steps"].([]any)
	if len(steps) == 0 || len(steps) > 16 {
		return false
	}
	for _, raw := range steps {
		step, _ := raw.(Object)
		if !only(step, "phase", "at_ms") || !phases[str(step, "phase")] || !integer(step["at_ms"], 1, 1<<63-1) {
			return false
		}
	}
	return steps[len(steps)-1].(Object)["phase"] == m["phase"]
}
func (s *Service) receiptPath() string { return s.path + ".activation-" + s.node + ".json" }
func (s *Service) loadReceipt() {
	s.receipt = Object{"state": "idle"}
	b, e := stationowner.ReadPrivate(s.receiptPath(), 8192)
	if e != nil {
		return
	}
	value, e := strictjson.Decode(b)
	m, _ := value.(Object)
	if e != nil || !validReceipt(m) {
		return
	}
	s.receipt = m
	if m["state"] == "applying" {
		if restarts[str(m, "phase")] && m["revision"] == s.active.Revision {
			m["state"] = "applied"
			s.phase("revision-active")
		} else {
			m["state"] = "interrupted"
			s.persist()
		}
	}
}
func (s *Service) persist() {
	b, e := json.Marshal(s.receipt)
	if e == nil {
		_ = stationowner.ReplacePrivate(s.receiptPath(), b, nil)
	}
}
func (s *Service) phase(name string) {
	steps, _ := s.receipt["steps"].([]any)
	steps = append(steps, Object{"phase": name, "at_ms": time.Now().UnixMilli()})
	if len(steps) > 16 {
		steps = steps[len(steps)-16:]
	}
	s.receipt["steps"], s.receipt["phase"] = steps, name
	s.persist()
}
func (s *Service) failed(e error) {
	s.applying = false
	s.receipt["state"] = "failed"
	if f, ok := e.(*Failure); ok {
		if f.Unknown {
			s.receipt["state"] = "unknown"
		}
		if blockers[f.Blocker] {
			s.receipt["blocker"] = f.Blocker
		}
		if f.Status >= 400 && f.Status <= 599 {
			s.receipt["http_status"] = f.Status
		}
	}
	s.persist()
}

// Prepare must finish every rejectable check before returning success. Wait
// is optional and can only poll for readiness, never resend a restart.
type Plan struct {
	Revision            string
	Environment, Active map[string]string
	Collector           bool
	Phase               func(string)
	Wait                func() error
}

func (p *Plan) ServicePathsChanged() bool {
	return p.Environment["BASE"] != p.Active["BASE"] || p.Environment["SOCKET"] != p.Active["SOCKET"]
}

func (s *Service) activate(ctx context.Context, next *stationconfig.Snapshot, p Policy) (Object, func(), error) {
	if s.Restart == nil || p.Prepare == nil {
		return nil, nil, &Failure{Status: 409, Message: "当前运行方式需要重启服务后生效"}
	}
	plan := &Plan{Revision: next.Revision, Environment: s.effective(next), Active: s.effective(s.active), Phase: s.phase}
	mode := s.node
	if s.node == "web" {
		for _, name := range s.changes(s.active, next) {
			if !control[name] && name != "document:agent_tokens" && !live[name] {
				plan.Collector = true
				mode = "web-and-collector"
				break
			}
		}
		if s.Combined {
			plan.Collector = true
			mode = "windows"
		}
	}
	s.receipt = Object{"revision": next.Revision, "state": "applying", "mode": mode}
	s.phase("validating-settings")
	var e error
	if s.writers != 0 {
		e = &Failure{Status: 423, Blocker: "active-api", Message: "还有 API 操作未完成，请稍后重试"}
	} else if e = s.validate(next); e == nil {
		s.applying = true
		e = p.Prepare(ctx, plan)
	}
	if e != nil {
		s.failed(e)
		return nil, nil, e
	}
	state := "applying"
	if s.node == "backend" {
		state = "restarting"
	}
	// Call only after the HTTP acceptance reply has been flushed.
	after := func() {
		if plan.Wait != nil {
			go func() {
				s.mu.Lock()
				s.phase("waiting-collector-revision")
				s.mu.Unlock()
				err := plan.Wait()
				s.mu.Lock()
				if err != nil {
					s.failed(err)
					s.mu.Unlock()
					return
				}
				s.phase("collector-revision-active")
				s.mu.Unlock()
				s.finishRestart()
			}()
		} else {
			s.finishRestart()
		}
	}
	return Object{"ok": true, "state": state, "revision": next.Revision}, after, nil
}
func (s *Service) finishRestart() {
	s.mu.Lock()
	s.phase("restarting-" + s.node)
	s.mu.Unlock()
	if s.node != "backend" || !s.Combined {
		s.Restart()
	}
}
