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
	case "settings", "backend-settings", "image-workspace", "artifact-append":
		return 2 << 20
	case "update-install", "update-web-rollback", "components/desktop/install", "components/titanx/install":
		return 128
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
		if c.flashList {
			link, _ := item["console_link"].(object)
			if item["serial"] == g.Serial && !one(str(link, "state"), "mismatch", "ambiguous") {
				keep = append(keep, item)
			}
		} else if g.Scope == "device" {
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

// Existing processes can outlive a Web update. Paginate over visible tasks
// when the collector has not applied the scope before LIMIT and OFFSET.
func (s *Server) legacyTasks(r *http.Request, c *invocation, m object) (object, error) {
	if c.name == "task" {
		task, ok := m["task"].(object)
		if !ok {
			return nil, unavailable
		}
		if stationaccess.IdentificationBatch(task) {
			return nil, nil
		}
		return object{"task": task}, nil
	}
	first, e := bodyRows(m, "tasks")
	if e != nil {
		return nil, e
	}
	if len(first) == 0 {
		return object{"tasks": []any{}}, nil
	}
	number := func(k string, d int) int {
		for _, v := range c.q[k] {
			if v != "" {
				n, e := strconv.Atoi(v)
				if e != nil {
					return -1
				}
				return n
			}
		}
		return d
	}
	limit, skip := number("limit", 20), number("offset", 0)
	if limit < 1 || limit > 100 || skip < 0 {
		return nil, unavailable
	}
	selected := []any{}
	start, original := 0, skip
	for len(selected) < limit {
		rows := first
		if start != original {
			if !s.current(r, c.principal) {
				return nil, stationaccess.ErrDenied
			}
			c.q.Set("offset", strconv.Itoa(start))
			page, status, e := s.cfg.Backend.query(r.Context(), "/api/tasks", c.q, c.headers)
			if status != 200 || e != nil {
				return nil, unavailable
			}
			rows, e = bodyRows(page, "tasks")
			if e != nil {
				return nil, e
			}
		}
		for _, row := range rows {
			if stationaccess.IdentificationBatch(row.(object)) {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			selected = append(selected, row)
			if len(selected) == limit {
				break
			}
		}
		if len(rows) < limit {
			break
		}
		start += len(rows)
	}
	return object{"tasks": selected}, nil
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
		if c.actor != "" || c.member != nil {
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
		transform := c.flashList || c.name == "devices" && c.grant != nil && c.grant.Scope != "all"
		legacy := c.task && !c.owner && resp.Header.Get("X-DeckLab-Task-Scope") != "2"
		if legacy && c.name == "flash-events" && c.actor == "" && hidden(c.q.Get("id")) {
			return
		}
		if transform || legacy && one(c.name, "tasks", "task") {
			limit := int64(32 << 20)
			if transform {
				limit = 4 << 20
			}
			payload, e := readObject(resp.Body, limit)
			if e == nil {
				if transform {
					payload, e = c.directory(payload)
				} else {
					payload, e = s.legacyTasks(r, c, payload)
				}
			}
			switch {
			case !current() || errors.Is(e, stationaccess.ErrDenied):
				s.unauthorized(w, r)
			case e != nil:
				backendError(w)
			case payload == nil:
				failure(w, 404, "task not found", "")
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
	check := c.member != nil || c.grant != nil && (streaming || c.name == "artifact-download")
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
