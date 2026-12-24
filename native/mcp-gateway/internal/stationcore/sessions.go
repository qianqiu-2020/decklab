//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"time"

	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
)

type terminalRead struct {
	shell                *shell
	viewer               stationlease.Controller
	off, revision        int64
	mode                 string
	limit                int
	wait                 time.Duration
	screen, includeOwner bool
}

func (r request) terminalRead(last string) (terminalRead, error) {
	q := r.q.Get
	if sid := q("sid"); r.path != "serial" && sid != "" && sid != "serial" && !remoteSID(sid) {
		return terminalRead{}, problem(404, "no such session")
	}
	if last == "" {
		last = q("off")
	}
	off, e1 := number(last, 0, 0, math.MaxInt64)
	rev, e2 := number(q("terminal_rev"), 0, 0, math.MaxInt64)
	t := terminalRead{off: off, revision: rev, screen: q("screen") == "1", mode: q("window")}
	t.viewer = stationlease.Controller{Actor: r.actor, Client: r.client}
	t.includeOwner = t.screen || q("include_owner") == "1" || r.path == "session-events"
	bad := problem(400, "invalid terminal window or offset")
	if e1 != nil || e2 != nil {
		return t, bad
	}
	if t.mode != "" && (r.path != "session" || t.mode != "tail" && t.mode != "page") {
		return t, bad
	}
	if t.mode != "" || r.path == "serial" && r.q.Has("max_bytes") {
		n, e := number(q("max_bytes"), 0, 1, 65536)
		if e != nil || n == 0 || t.screen {
			return t, bad
		}
		t.limit = int(n)
	}
	if r.q.Has("wait_seconds") {
		n, e := number(q("wait_seconds"), -1, 0, 5)
		if e != nil || n < 0 || t.mode == "" || n > 0 && q("connection_id") == "" {
			return t, bad
		}
		t.wait = time.Second * time.Duration(n)
	} else if t.mode == "" && q("wait") != "0" {
		t.wait = time.Second
		if !t.screen {
			t.wait *= 2
		}
	}
	return t, nil
}

// Ownership is independent of the serial byte stream. A failed status query
// must never be interpreted as a confirmed release.
func (s *Station) terminalPage(ctx context.Context, v view, t terminalRead) object {
	if t.shell != nil {
		m := t.shell.page(ctx, t)
		state, _ := m["terminal_state"].(object)
		controller, _ := state["controller"].(*stationlease.Controller)
		m["terminal_writable"] = controller != nil && *controller == t.viewer && m["registry_degraded"] != true
		return m
	}
	var p page
	dev := ""
	if v.a != nil {
		mode := t.mode
		if t.limit > 0 && mode == "" {
			mode = "page"
		}
		dev = v.a.port.Device
		p = v.a.stream.read(ctx, t.off, mode, t.limit, t.wait)
	}
	m := p.fields(t.mode)
	if t.limit > 0 {
		m["more"] = p.More
	}
	m["dev"], m["alive"], m["key"], m["sid"], m["data"] = dev, v.live(), v.key(), "serial", string(p.Data)
	m["terminal_geometry"], m["terminal_initial_geometry"] = nil, nil
	if v.a != nil {
		v.a.presentSerial(m, t, p.Start)
		if v.live() {
			v.a.addSerialConflict(m, false)
		}
	}
	if since := v.a.noRXSince(); since > 0 {
		m["serial_health"] = object{"no_rx_since": since}
	}
	if t.includeOwner {
		if owner, e := s.readOwner(ctx, v); e == nil {
			m["input_owner"] = owner
		} else {
			m["registry_degraded"] = true
		}
	}
	return m
}

func (s *Station) readOwner(ctx context.Context, v view) (any, error) {
	if s.degrading() {
		return nil, problem(503, "registry unavailable")
	}
	if v.b == nil {
		return visibleOwner(stationtask.LeaseReply{}, v, true), nil
	}
	read, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	owners, err := s.registry.DisplayLeases(read, v.serial())
	if err != nil {
		return nil, err
	}
	return visibleOwner(owners[v.serial()], v, true), nil
}

func (s *Station) readTerminal(r request, v view) (object, error) {
	switch r.path {
	case "activity":
		return s.history(r, v)
	case "commands", "logs", "log", "boot-log", "boot-search":
		if r.path == "commands" && r.q.Get("view") == "" {
			return s.commands(r, v)
		}
		return s.archives(r, v)
	case "operation":
		owner, e := s.ownership(r.ctx, v, true)
		return object{"operation": v.a.status(), "input_owner": owner}, e
	case "input-owner":
		if r.q.Get("scope") != "channel" && (r.q.Has("channel") || r.q.Has("session_name") || r.q.Has("generation")) {
			return nil, problem(400, "channel selectors require channel scope")
		}
		if r.q.Get("scope") == "serial" {
			// Only a serial input owner may be named in an expected_owner handoff.
			var owner object
			if v.a != nil {
				owner = v.a.input.owner()
			}
			return object{"input_owner": owner}, nil
		}
		reply := object{"execution_scope": "collector", "cross_platform_exclusive": false}
		if r.q.Get("scope") == "channel" {
			channel := r.q.Get("channel")
			if v.b == nil || !stationlease.ValidChannel(channel) {
				return nil, problem(400, "choose serial, adb or ssh on an identified board")
			}
			name := r.q.Get("session_name")
			generation, err := number(r.q.Get("generation"), 0, 1, math.MaxInt64)
			if err != nil || r.q.Has("generation") && (generation == 0 || r.q.Has("session_name")) ||
				r.q.Has("session_name") && !stationlease.ValidSessionName(channel, name) {
				return nil, problem(400, "select one valid session_name or generation")
			}
			status, err := s.registry.Lease(r.ctx, stationtask.LeaseRequest{
				Action: "status", Serial: v.serial(), Actor: r.actor, ClientID: r.client, Channel: channel,
				SessionName: name, ExpectedGeneration: generation, CheckRelease: r.q.Get("check_release") == "1",
			})
			if err != nil {
				return nil, err
			}
			reply["input_owner"], reply["channel"] = status.InputOwner, channel
			if len(status.ChannelOwners) > 0 {
				reply["channel_owners"] = status.ChannelOwners
			}
			if status.BoardOwner != nil {
				reply["board_owner"] = status.BoardOwner
			}
			if status.ReleasedLease != nil {
				reply["released_lease"] = status.ReleasedLease
			}
			return reply, nil
		}
		if v.b != nil && r.q.Get("scope") == "board" && r.q.Get("check_release") == "1" {
			status, err := s.registry.Lease(r.ctx, stationtask.LeaseRequest{
				Action: "status", Serial: v.serial(), Actor: r.actor, ClientID: r.client,
				CheckRelease: true,
			})
			if err != nil {
				return nil, err
			}
			reply["input_owner"] = status.InputOwner
			if len(status.ChannelOwners) > 0 {
				reply["channel_owners"] = status.ChannelOwners
			}
			if status.ReleasedLease != nil {
				reply["released_lease"] = status.ReleasedLease
			}
		} else {
			status, err := s.owners(r.ctx, v)
			if err != nil {
				return nil, err
			}
			reply["input_owner"] = status.InputOwner
			if len(status.ChannelOwners) > 0 {
				reply["channel_owners"] = status.ChannelOwners
			}
		}
		return reply, nil
	case "sessions":
		dev := ""
		if v.a != nil {
			dev = v.a.port.Device
		}
		items := []object{{"sid": "serial", "kind": "serial", "dev": dev, "alive": v.live()}}
		if v.a != nil && v.b != nil {
			for _, h := range v.a.shells.all() {
				if h.v.serial() == v.serial() && h.alive() {
					items = append(items, h.snapshot())
				}
			}
		}
		return object{"sessions": items, "label": v.key()}, nil
	}
	t, e := r.terminalRead("")
	if e != nil {
		return nil, e
	}
	if r.path != "serial" && remoteSID(r.q.Get("sid")) {
		t.shell = v.shell(r.q.Get("sid"))
		if t.shell == nil {
			return nil, problem(404, "no such session")
		}
	}
	// Legacy session reads return the first snapshot immediately. SSE readers
	// wait after that snapshot even when the terminal hasn't printed a byte.
	if t.shell != nil && t.off == 0 && t.mode == "" {
		t.wait = 0
	}
	return s.terminalPage(r.ctx, v, t), nil
}

func (s *Station) events(w http.ResponseWriter, raw *http.Request, r request) error {
	v, e := r.target(s)
	if e != nil {
		return e
	}
	t, e := r.terminalRead(raw.Header.Get("Last-Event-ID"))
	if e != nil {
		return e
	}
	if remoteSID(r.q.Get("sid")) {
		t.shell = v.shell(r.q.Get("sid"))
		if t.shell == nil {
			return problem(404, "no such session")
		}
	}
	select {
	case s.streams <- struct{}{}:
		defer func() { <-s.streams }()
	default:
		return problem(503, "terminal stream limit reached")
	}
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	if rc.Flush() != nil {
		return nil
	}
	var previous []byte
	last := time.Now()
	t.wait = 0
	for r.ctx.Err() == nil && s.ctx.Err() == nil && s.current(v) {
		m := s.terminalPage(r.ctx, v, t)
		if !s.current(v) || r.ctx.Err() != nil || s.ctx.Err() != nil || s.grants.CheckActor(r.ctx, r.actor, r.generation) != nil {
			return nil
		}
		t.wait = time.Second
		end, _ := m["off"].(int64)
		metadata, _ := json.Marshal([]any{m["input_owner"], m["registry_degraded"], m["terminal_state"], m["serial_health"], m["serial_conflict"]})
		if end == t.off && m["alive"] == true && bytes.Equal(previous, metadata) {
			if time.Since(last) < 10*time.Second {
				continue
			}
			if _, e = fmt.Fprint(w, ": keepalive\n\n"); e != nil {
				return nil
			}
		} else {
			delete(m, "data")
			data, e := json.Marshal(m)
			if e != nil {
				return nil
			}
			if _, e = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", end, data); e != nil {
				return nil
			}
			t.off, previous = end, metadata
			if state, ok := m["terminal_state"].(object); ok {
				if rev, e := number(fmt.Sprint(state["revision"]), 0, 0, math.MaxInt64); e == nil {
					t.revision = rev
				}
			}
		}
		if rc.Flush() != nil || !v.live() || m["alive"] != true {
			return nil
		}
		last = time.Now()
	}
	return nil
}
