//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
)

func bodyLimit(n string) int64 {
	switch n {
	case "artifact-upload-token", "artifact-download-token":
		return 4096
	case "team-test-cases":
		return teamAuthorLimit
	case "settings", "image-workspace", "artifact-append":
		return 2 << 20
	case "update-install", "components/desktop/install", "components/titanx/install":
		return 128
	case "plugins/serial-preview":
		return 256 << 10
	case "plugins/board-control":
		return 512
	case "device-preferences":
		return 1 << 20
	case "collaborators", "access-password", "agent-share", "agent-revoke":
		return 4096
	}
	return 65536
}

var taskID = regexp.MustCompile(`^[0-9a-f]{24}$`)

func (l *Link) sharedTask(ctx context.Context, id string) (bool, error) {
	if !taskID.MatchString(id) {
		return false, nil
	}
	h := http.Header{}
	h.Set("X-DeckLab-Actor", "web")
	h.Set("X-DeckLab-Owner", "0")
	reply, status, e := l.query(ctx, "/api/task", url.Values{"id": {id}}, h)
	if status == 404 {
		return false, nil
	}
	task, ok := reply["task"].(object)
	if status != 200 || !ok || e != nil {
		return false, unavailable
	}
	return task["id"] == id && !stationaccess.IdentificationBatch(task), nil
}

func (c *invocation) deadline(r *http.Request) (context.Context, context.CancelFunc) {
	if c.name == "session-events" && !c.post {
		return context.WithCancel(r.Context())
	}
	d := 30 * time.Second
	if c.post && c.name == "channels" {
		// Opening a driver can require both target discovery and attachment.
		d = 180 * time.Second
	}
	if c.post && c.owner && c.name == "desktop/quick-open" && c.payload["auto_detect"] == true {
		// A single foreground request may check ADB, identify the serial
		// Linux session, verify SSH and then wait for the first frame.
		d = 90 * time.Second
	}
	if c.post && c.name == "team-test-cases" {
		// Includes authoring preflight and the platform's scheduler.
		d = 120 * time.Second
	}
	if c.post && (strings.HasPrefix(c.name, "file-transfer/") || one(c.name, "identify", "ssh-enable", "ssh-connect", "rescue", "artifact-seal", "flash-plan", "flash-selection", "flash-target")) {
		d = 300 * time.Second
	}
	return context.WithTimeout(r.Context(), d)
}

func bodyRows(m object, key string) ([]any, error) {
	rows, ok := m[key].([]any)
	if !ok {
		return nil, unavailable
	}
	for _, item := range rows {
		if _, ok := item.(object); !ok {
			return nil, unavailable
		}
	}
	return rows, nil
}

func (c *invocation) directory(m object) (object, error) {
	g := c.grant
	key := "devices"
	if c.flashList {
		key = "targets"
	}
	rows, e := bodyRows(m, key)
	if e != nil {
		return nil, e
	}
	keep := []any{}
	for _, v := range rows {
		item := v.(object)
		delete(item, "archive_keys")
		if c.flashList {
			link, _ := item["console_link"].(object)
			if item["serial"] == g.Serial && !one(str(link, "state"), "mismatch", "ambiguous") {
				keep = append(keep, item)
			}
		} else if g.Scope == "device" || g.DebugBinding() != nil {
			if item["serial"] == g.Serial {
				keep = append(keep, item)
			}
		} else if item["connection_id"] == g.Connection && item["alive"] == true {
			if has(item, "capture_events") {
				events, e := bodyRows(item, "capture_events")
				if e != nil {
					return nil, e
				}
				filtered := []any{}
				for _, event := range events {
					if event.(object)["connection_id"] == g.Connection {
						filtered = append(filtered, event)
					}
				}
				item["capture_events"] = filtered
			}
			keep = append(keep, item)
		}
	}
	if c.flashList {
		return object{key: keep}, nil
	}
	if g.Scope == "device" {
		delete(m, "usb_serial_warnings")
		m[key] = keep
		return m, nil
	}
	result := object{key: keep, "server_time": m["server_time"]}
	if b, ok := m["registry_degraded"].(bool); ok {
		result["registry_degraded"] = b
	}
	return result, nil
}

func (s *Server) proxy(w http.ResponseWriter, r *http.Request, c *invocation, raw []byte) {
	ctx, cancel := c.deadline(r)
	defer cancel()
	r = r.WithContext(ctx)
	l := s.cfg.Backend
	hidden := func(id string) bool {
		allowed, e := l.sharedTask(ctx, id)
		if e != nil {
			backendError(w)
		} else if !allowed {
			failure(w, 404, "task not found", "")
		}
		return e != nil || !allowed
	}
	if !c.owner && (c.window != "" || one(c.name, "task-cancel", "task-recovery", "flash-recovery")) && (c.actor == "" || one(c.name, "task-recovery", "flash-recovery")) {
		id := c.window
		if id == "" {
			id = str(c.payload, "id")
		}
		if hidden(id) {
			return
		}
	}
	if c.post {
		if c.actor != "" || c.member != nil || c.ticket != nil || c.name == "channels" {
			raw, _ = json.Marshal(c.payload)
			if int64(len(raw)) > bodyLimit(c.name) {
				failure(w, 413, "请求内容过长", "")
				return
			}
		}
		if media := r.Header.Get("Content-Type"); media != "" {
			c.headers.Set("Content-Type", media)
		}
	}
	if ctx.Err() != nil || !s.current(r, c.principal) {
		s.unauthorized(w, r)
		return
	}
	resp, e := l.send(ctx, r.Method, r.URL.Path, c.q, c.headers, raw)
	if e != nil {
		if errors.Is(e, context.Canceled) {
			return
		}
		backendError(w)
		return
	}
	defer resp.Body.Close()
	current := func() bool { return s.current(r, c.principal) }
	if !current() {
		s.unauthorized(w, r)
		return
	}
	if resp.StatusCode == 200 {
		if c.post && one(c.name, "artifact-seal", "artifact-delete") {
			s.tickets.remove(str(c.payload, "id"))
		}
		// Only the collector can filter tasks before pagination. Never expose a
		// successful shared read without confirmation that it applied the scope.
		if !c.owner && one(c.name, "tasks", "task") && resp.Header.Get("X-DeckLab-Task-Scope") != "2" {
			backendError(w)
			return
		}
		if !c.owner && c.name == "flash-events" && c.actor == "" && hidden(c.q.Get("id")) {
			return
		}
		hideDrivers := c.name == "hardware" && !c.driverAccess()
		if hideDrivers || c.flashList || c.name == "devices" && c.grant != nil && c.grant.Scope != "all" {
			payload, err := readObject(resp.Body, 4<<20)
			if hideDrivers {
				delete(payload, "serial_drivers")
			} else if err == nil {
				payload, err = c.directory(payload)
			}
			switch {
			case !current():
				s.unauthorized(w, r)
			case err != nil:
				backendError(w)
			default:
				reply(w, 200, payload)
			}
			return
		}
	}
	streaming := c.name == "session-events" && resp.StatusCode == 200
	if streaming {
		select {
		case s.streams <- struct{}{}:
			defer func() { <-s.streams }()
		default:
			failure(w, 503, "too many terminal streams", "")
			return
		}
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "Content-Disposition", "X-Checksum-SHA256", "Content-Range"} {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	if resp.ContentLength >= 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
	}
	w.WriteHeader(resp.StatusCode)
	// Sealing revokes an upload ticket before sending its success receipt.
	// Re-check transfer tickets mid-response only while streaming downloads.
	check := c.member != nil || c.grant != nil && streaming || (c.grant != nil || c.ticket != nil) && c.name == "artifact-download"
	buf := make([]byte, 65536)
	for {
		n, e := resp.Body.Read(buf)
		if n > 0 {
			if check && !current() {
				return
			}
			if _, err := w.Write(buf[:n]); err != nil {
				return
			}
			if streaming {
				if err := http.NewResponseController(w).Flush(); err != nil {
					return
				}
			}
		}
		if e != nil {
			// Do not turn a partial HTTP body into a valid chunked response.
			if e != io.EOF && r.Context().Err() == nil {
				panic(http.ErrAbortHandler)
			}
			return
		}
	}
}
