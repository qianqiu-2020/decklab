package stationsettings

import (
	"context"
	"encoding/json"
	"maps"
	"path/filepath"
	"sync"

	"decklab/mcp-gateway/internal/stationconfig"
)

// Service keeps startup values separate from the saved proposal. The
// supervisor owns process shutdown and provides Restart before serving.
type Service struct {
	Restart          func()
	Combined         bool
	MacPaths         *MacServicePaths
	ValidateProfiles func(map[string]string, Object) error

	demo       bool
	path, node string
	defaults   map[string]string
	active     *stationconfig.Snapshot
	bootError  error
	mu         sync.Mutex
	receipt    Object
	applying   bool
	writers    int
}

type Policy struct {
	RequireLogin, Private bool
	Prepare               func(context.Context, *Plan) error
}

type Failure struct {
	Status                   int
	Message, Blocker, TaskID string
	Unknown                  bool
}

func (e *Failure) Error() string  { return e.Message }
func invalid(msg string) *Failure { return &Failure{Status: 400, Message: msg} }
func conflict() *Failure {
	return &Failure{Status: 409, Message: "配置已被修改，请重新加载后再保存"}
}

func New(base, node string) *Service {
	return newService(base, node, nil)
}

func newService(base, node string, activeOverrides map[string]string) *Service {
	s := &Service{path: stationconfig.Path(base), node: node, defaults: startup(base)}
	s.active, s.bootError = stationconfig.Load(s.path)
	if s.bootError == nil {
		s.bootError = shape(s.active.Saved, false)
	}
	// A supervised Web restart may follow Save without Apply (or a
	// rejected Apply). Do not move grants, tasks or the collector link
	// to a proposed path. Keep the proposal on disk for the user.
	if s.bootError == nil && activeOverrides != nil {
		env := s.effective(s.active)
		var updated Object
		for key, value := range activeOverrides {
			current := env[key]
			if key != "BASE" && key != "SOCKET" {
				// The listener may be supplied by a command-line flag.
				// Compare explicit overrides, not resolved defaults.
				current = str(child(s.active.Saved, "environment"), key)
			}
			if current == value {
				continue
			}
			if updated == nil {
				updated = stationconfig.Clone(s.active.Saved)
			}
			saved := child(updated, "environment")
			if value == "" {
				delete(saved, key)
			} else {
				saved[key] = value
			}
		}
		if updated != nil {
			s.active, s.bootError = stationconfig.Proposed(updated)
		}
	}
	if s.bootError == nil {
		s.loadReceipt()
	}
	return s
}

// NewDemo keeps the simulated backend independent of the station environment,
// including any external hardware, profile or credential documents. Supplying
// every document explicitly prevents Proposed from resolving external files.
func NewDemo(base string) *Service {
	documents := Object{}
	for _, name := range docs {
		documents[name] = Object{}
	}
	current, err := stationconfig.Proposed(Object{"version": json.Number("1"), "environment": Object{}, "documents": documents})
	return &Service{demo: true, path: stationconfig.Path(base), node: "backend", active: current, bootError: err,
		defaults: map[string]string{"BASE": base, "STATIC": base, "BY_PATH": filepath.Join(base, "simulated"),
			"RESCUE_BIN": "", "AUTO_CONFIGURE_SSH": "0", "SSH_PASSWORD": ""}}
}

func (s *Service) Err() error { return s.bootError }
func (s *Service) Environment() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootError != nil {
		return nil
	}
	return s.effective(s.active)
}
func (s *Service) Documents() Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootError != nil {
		return nil
	}
	return stationconfig.Clone(s.active.Documents)
}
func (s *Service) Saved(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bootError == nil && has(child(s.active.Saved, "environment"), key)
}

// OverrideDefaults must be called during startup, before serving requests.
func (s *Service) OverrideDefaults(values map[string]string) { maps.Copy(s.defaults, values) }
func (s *Service) Revision() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootError != nil {
		return ""
	}
	return s.active.Revision
}

// RefreshPassword tracks the one live authentication change made by first
// setup. Do not mark a concurrent change to any other field as active.
func (s *Service) RefreshPassword(password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bootError != nil {
		return
	}
	updated := stationconfig.Clone(s.active.Saved)
	child(updated, "environment")["AUTH_TOKEN"] = password
	next, e := stationconfig.Proposed(updated)
	if e == nil && stationconfig.Digest(next.External) == stationconfig.Digest(s.active.External) {
		s.active = next
	}
}

func (s *Service) BeginWrite() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.applying {
		return false
	}
	s.writers++
	return true
}
func (s *Service) EndWrite()      { s.mu.Lock(); s.writers--; s.mu.Unlock() }
func (s *Service) Applying() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.applying }

func (s *Service) Request(ctx context.Context, body Object, p Policy) (int, Object, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result, after, e := s.request(ctx, body, p)
	if e != nil {
		f, ok := e.(*Failure)
		if !ok {
			f = invalid("配置校验或读写失败，请检查字段和配置文档")
		}
		doc := Object{"error": f.Message}
		if f.Blocker != "" {
			doc["blocker"] = f.Blocker
		}
		if f.TaskID != "" {
			doc["blocking_task_id"] = f.TaskID
		}
		return f.Status, doc, nil
	}
	if after != nil {
		return 202, result, after
	}
	return 200, result, nil
}

func (s *Service) request(ctx context.Context, body Object, p Policy) (Object, func(), error) {
	if s.bootError != nil {
		return nil, nil, diskError(s.bootError)
	}
	if s.demo {
		if body != nil {
			return nil, nil, &Failure{Status: 409, Message: "演示环境配置只读"}
		}
		result := s.snapshot(s.active, false)
		result["active_revision"], result["restart_available"], result["activation"] = s.active.Revision, false, nil
		return result, nil, nil
	}
	action := str(body, "action")
	if body != nil && !has(body, "action") {
		action = "preview"
	}
	if s.applying && body != nil && action != "export" {
		return nil, nil, &Failure{Status: 409, Message: "正在应用配置，请稍候"}
	}
	if action == "preview" || action == "save" {
		data, e := s.save(body, p, action == "preview")
		return data, nil, e
	}
	now, e := stationconfig.Load(s.path)
	if e != nil {
		return nil, nil, diskError(e)
	}
	if e = shape(now.Saved, false); e != nil {
		return nil, nil, e
	}
	if body == nil {
		result := s.snapshot(now, false)
		// Only the resolved snapshot knows whether an inline document has
		// superseded HARDWARE. This is a read-only hint, never a saved field.
		if has(now.External, "hardware") {
			result["hardware_external"] = true
		}
		active := s.active.Revision
		if restartRevision(s.active) == result["restart_revision"] {
			active = now.Revision
		}
		result["active_revision"], result["activation"] = active, stationconfig.Clone(s.receipt)
		result["restart_available"] = s.Restart != nil
		return result, nil, nil
	}
	switch action {
	case "export":
		secrets, ok := body["include_secrets"].(bool)
		if !ok && has(body, "include_secrets") {
			return nil, nil, invalid("include_secrets 必须为布尔值")
		}
		return s.snapshot(now, secrets), nil, nil
	case "activate":
		if str(body, "revision") != now.Revision {
			return nil, nil, conflict()
		}
		return s.activate(ctx, now, p)
	default:
		return nil, nil, invalid("未知配置操作")
	}
}

// Wiring changes are live only when the collector holds the exact saved
// hardware document and every other startup field is still current.
func (s *Service) WiringRevision(hardware Object) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, e := stationconfig.Load(s.path)
	if e != nil || stationconfig.Digest(child(now.Documents, "hardware")) != stationconfig.Digest(hardware) {
		return s.active.Revision
	}
	for _, name := range s.changes(s.active, now) {
		if name != "document:hardware" && !live[name] {
			return s.active.Revision
		}
	}
	return now.Revision
}

// Path stays anchored at the launch directory across changes to BASE.
func (s *Service) Path() string { return s.path }
