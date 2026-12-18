//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationdesktop"
	"decklab/mcp-gateway/internal/strictjson"
	"github.com/gorilla/websocket"
)

const desktopView = "decklab-desktop-view-v1"
const desktopControl = "decklab-desktop-v1"
const desktopMaxSeq = 1<<53 - 1

type desktopLive struct {
	d                                   *desktopSession
	v                                   view
	r                                   request
	ws                                  *websocket.Conn
	viewOnly, started, running, unknown bool
	inputs                              int
	floor, first, last, sequence        int64
	frameID                             string
	retired                             []string
	mode                                stationdesktop.Mode
	observed                            time.Time
}

func (s *Station) desktopStream(w http.ResponseWriter, raw *http.Request, r request) {
	reject := func(e error) { respond(w, 400, object{"code": "desktop-stream-rejected"}, e) }
	origin := raw.Header.Get("X-DeckLab-Desktop-Origin")
	u, e := url.Parse(origin)
	if e != nil || u.Host == "" || u.Host != raw.Host || origin != raw.Header.Get("Origin") || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		reject(problem(403, "validated desktop stream origin is required"))
		return
	}
	offered := websocket.Subprotocols(raw)
	protocol := desktopControl
	if slices.Contains(offered, desktopView) {
		protocol = desktopView
	}
	if !slices.Contains(offered, protocol) || !websocket.IsWebSocketUpgrade(raw) || raw.ContentLength != 0 {
		reject(problem(400, "invalid desktop stream upgrade"))
		return
	}
	for k := range r.q {
		if k != "key" && k != "serial" && k != "sid" && k != "client_id" {
			reject(problem(400, "invalid desktop stream selector"))
			return
		}
	}
	v, e := s.desktopTarget(r)
	if e != nil {
		reject(e)
		return
	}
	c, _, e := s.desktopConfig(v.serial())
	if e != nil {
		reject(e)
		return
	}
	d := s.desktops.get(v.serial())
	if d == nil || reservedDesktop.MatchString(d.id) || d.id != r.q.Get("sid") || r.actor != "web" && !stationdesktop.AgentAllowed(c) {
		reject(problem(404, "desktop session not found"))
		return
	}
	if !d.controls(r) {
		reject(problem(403, "desktop stream belongs to another controller"))
		return
	}
	d.mu.Lock()
	if e = d.check(r, v); e != nil {
		d.mu.Unlock()
		reject(e)
		return
	}
	if d.streamDone != nil {
		d.mu.Unlock()
		reject(problem(423, "desktop already has a live controller"))
		return
	}
	if d.worker.Capabilities()["live"] != true {
		d.mu.Unlock()
		reject(problem(404, "continuous desktop unavailable"))
		return
	}
	d.streamDone = make(chan struct{})
	d.mu.Unlock()
	defer func() { d.mu.Lock(); close(d.streamDone); d.streamDone = nil; d.mu.Unlock() }()
	up := websocket.Upgrader{HandshakeTimeout: 4 * time.Second, Subprotocols: []string{protocol}}
	ws, e := up.Upgrade(w, raw, nil)
	if e != nil {
		return
	}
	defer ws.Close()
	live := desktopLive{d: d, v: v, r: r, ws: ws, viewOnly: protocol == desktopView}
	defer live.finish()
	live.run()
}
func (l *desktopLive) send(m object) error {
	l.ws.SetWriteDeadline(time.Now().Add(4 * time.Second))
	return l.ws.WriteJSON(m)
}
func (l *desktopLive) call(m object) (object, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	return l.d.worker.Call(ctx, m)
}
func (l *desktopLive) watch() error {
	if e := l.d.check(l.r, l.v); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(l.r.ctx, 750*time.Millisecond)
	defer cancel()
	expected := []string{"idle", "running"}
	if l.running {
		expected = []string{"running"}
	}
	if e := stationdesktop.CheckReservation(ctx, l.d.config, expected...); e != nil {
		return e
	}
	if l.d.owner != nil {
		if owner := l.v.a.input.owner(); owner == nil || owner["id"] != l.d.owner["id"] {
			return stationdesktop.ErrWorker
		}
		return l.d.s.serialAllowed(ctx, l.r, l.v, true)
	}
	return nil
}
func (l *desktopLive) retire() {
	if l.frameID != "" {
		l.retired = append(l.retired, l.frameID)
		if len(l.retired) > 32 {
			l.retired = l.retired[1:]
		}
	}
	l.frameID = ""
	l.observed = time.Time{}
	l.d.frame = desktopFrame{}
}
func (l *desktopLive) start() (object, error) {
	l.retire()
	result, e := l.call(object{"action": "start_live"})
	floor, err := intField(result, "sequence_floor", -1, 0, desktopMaxSeq)
	if e != nil || err != nil || floor < max(l.floor, l.last) {
		l.unknown = true
		return nil, stationdesktop.ErrWorker
	}
	l.started = true
	l.floor = floor
	return result, nil
}
func (l *desktopLive) release(reset bool) error {
	if !l.viewOnly {
		reply, e := l.call(object{"action": "release_all"})
		if e != nil || reply["release_confirmed"] != true {
			l.unknown = true
			return stationdesktop.ErrWorker
		}
		l.d.release()
	}
	l.retire()
	if reset {
		_, e := l.start()
		return e
	}
	return nil
}
func (l *desktopLive) resync() error {
	if e := l.release(true); e != nil {
		return e
	}
	return l.send(object{"type": "reset", "needs_observation": true, "reason": "frame-gap"})
}

func (l *desktopLive) frame(event object) error {
	if event["type"] == "resync" {
		return l.resync()
	}
	if event["type"] != "frame" {
		return stationdesktop.ErrWorker
	}
	seq, e := intField(event, "sequence", -1, 1, desktopMaxSeq)
	if e != nil || seq < 1 {
		return stationdesktop.ErrWorker
	}
	if seq <= l.floor {
		return nil
	}
	reset := event["reset"] == true
	if l.frameID == "" && !reset {
		return nil
	}
	if l.frameID != "" && !reset && seq != l.last+1 {
		return l.resync()
	}
	w, ew := intField(event, "width", -1, 1, 8192)
	h, eh := intField(event, "height", -1, 1, 8192)
	x, ex := intField(event, "x", -1, 0, w-1)
	y, ey := intField(event, "y", -1, 0, h-1)
	region, e := stationdesktop.CheckPNG(event, true)
	if e != nil || ew != nil || eh != nil || ex != nil || ey != nil || w*h > 32<<20 || x < 0 || y < 0 || int64(region.Width) > w-x || int64(region.Height) > h-y || event["rect_width"] == nil || event["rect_height"] == nil {
		return stationdesktop.ErrWorker
	}
	mode := stationdesktop.Mode{Width: int(w), Height: int(h), Generation: region.Generation}
	if reset {
		if x != 0 || y != 0 || region != mode || seq <= l.last {
			return stationdesktop.ErrWorker
		}
		if l.frameID != "" {
			if e = l.release(false); e != nil {
				return e
			}
		}
		l.frameID, l.mode, l.first = randomID(), mode, seq
	} else if mode != l.mode {
		return stationdesktop.ErrWorker
	}
	l.last = seq
	packet := object{"type": "frame", "frame_id": l.frameID, "mime": "image/png", "reset": reset}
	for _, k := range []string{"sequence", "generation", "x", "y", "width", "height", "rect_width", "rect_height", "source_updated_at", "png_base64"} {
		packet[k] = event[k]
	}
	return l.send(packet)
}

var liveKey = regexp.MustCompile("^[a-zA-Z0-9_]{1,40}$")

func (l *desktopLive) validEvent(m object) bool {
	switch m["type"] {
	case "key":
		_, ok := m["down"].(bool)
		sym, e := intField(m, "keysym", 0, 1, 1<<32-1)
		return len(m) == 4 && ok && e == nil && sym > 0 && liveKey.MatchString(text(m, "code"))
	case "pointer", "wheel":
		x, ex := intField(m, "x", -1, 0, int64(l.mode.Width-1))
		y, ey := intField(m, "y", -1, 0, int64(l.mode.Height-1))
		if len(m) != 4 || ex != nil || ey != nil || x < 0 || y < 0 {
			return false
		}
		if m["type"] == "pointer" {
			n, e := intField(m, "buttons", -1, 0, 7)
			return e == nil && n >= 0
		}
		n, e := intField(m, "steps", 0, -20, 20)
		return e == nil && n != 0
	case "clipboard":
		return len(m) == 2 && l.d.clipboard()["write"] == true && validClipboard(m["text"], text(l.d.clipboard(), "encoding"))
	case "clipboard-read":
		return len(m) == 1 && l.d.clipboard()["read"] == true
	case "text":
		t, ok := m["text"].(string)
		return len(m) == 2 && ok && utf8.RuneCountInString(t) <= 1024 && !strings.ContainsRune(t, 0)
	}
	return false
}

var errDesktopPacket = errors.New("invalid desktop packet")

func (l *desktopLive) activity(state string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return stationdesktop.Activity(ctx, l.d.config, state)
}
func (l *desktopLive) input(event object) (object, error) {
	if !l.validEvent(event) || !l.v.live() || !l.v.a.write.TryLock() {
		return nil, errDesktopPacket
	}
	defer l.v.a.write.Unlock()
	if e := l.d.authorize(l.r, l.v, true); e != nil {
		return nil, e
	}
	if !l.running && l.d.config["reservation"] != nil {
		check, cancel := context.WithTimeout(l.r.ctx, 750*time.Millisecond)
		defer cancel()
		if e := stationdesktop.CheckReservation(check, l.d.config, "idle"); e != nil {
			return nil, e
		}
		if e := l.activity("running"); e != nil {
			l.unknown = true
			return nil, e
		}
		l.running = true
	}
	if e := l.d.authorize(l.r, l.v, false); e != nil {
		return nil, e
	}
	command := object{"action": "live_input", "input": event}
	if event["type"] == "clipboard-read" {
		command = object{"action": "clipboard_read"}
	} else {
		l.inputs++
	}
	result, e := l.call(command)
	if e == nil {
		e = l.d.authorize(l.r, l.v, false)
	}
	if e != nil {
		l.unknown = true
		return nil, e
	}
	if event["type"] == "clipboard-read" {
		return desktopClipboard(result)
	}
	l.d.preview = ""
	return nil, nil
}

func (l *desktopLive) packet(m object) error {
	switch m["type"] {
	case "heartbeat":
		return l.send(object{"type": "heartbeat", "ok": true})
	case "observed":
		id := text(m, "frame_id")
		n, e := intField(m, "sequence", -1, 1, desktopMaxSeq)
		if e == nil && n > 0 && slices.Contains(l.retired, id) {
			return nil
		}
		if e != nil || id == "" || id != l.frameID || n < max(l.first, l.last-127) || n > l.last {
			return errDesktopPacket
		}
		l.observed = time.Now()
		return l.send(object{"type": "observed", "ok": true, "frame_id": id, "sequence": n})
	}
	if l.viewOnly {
		return errDesktopPacket
	}
	if m["type"] == "bind" || m["execution_lease"] != nil {
		l.r.data = object{"execution_lease": m["execution_lease"]}
		if _, e := l.r.proof(); e != nil {
			return e
		}
	}
	if m["type"] == "bind" {
		if e := l.d.s.serialAllowed(l.r.ctx, l.r, l.v, false); e != nil {
			return e
		}
		return l.send(object{"type": "bound", "ok": true})
	}
	n, e := intField(m, "seq", -1, 1, desktopMaxSeq)
	if e != nil || n <= l.sequence {
		return errDesktopPacket
	}
	l.sequence = n
	ack := object{"type": "ack", "seq": n, "ok": true}
	switch m["type"] {
	case "release_all":
		if e = l.release(true); e != nil {
			return e
		}
		ack["release_confirmed"] = true
	case "input":
		if l.frameID == "" || text(m, "frame_id") != l.frameID || time.Since(l.observed) > 30*time.Second {
			return errDesktopPacket
		}
		event, _ := m["event"].(object)
		result, e := l.input(event)
		if e != nil {
			return e
		}
		if result != nil {
			result["type"] = "clipboard"
			if e = l.send(result); e != nil {
				return e
			}
		}
	default:
		return errDesktopPacket
	}
	return l.send(ack)
}

// One dispatch loop orders native updates, acknowledgments and input. In
// particular, a release acknowledgment precedes the newly queued reset.
func (l *desktopLive) run() {
	l.d.mu.Lock()
	e := l.watch()
	if e == nil {
		var result object
		result, e = l.start()
		if e == nil {
			caps := result["capabilities"]
			if l.viewOnly {
				caps = object{"live": true}
			}
			e = l.send(object{"type": "ready", "session": l.d.public(l.r), "view_only": l.viewOnly, "heartbeat_seconds": 10, "capabilities": caps, "needs_observation": true})
		}
	}
	l.d.mu.Unlock()
	if e != nil {
		return
	}
	ctx, cancel := context.WithTimeout(l.r.ctx, 24*time.Hour)
	defer cancel()
	messages := make(chan object)
	l.ws.SetReadLimit(65536)
	go func() {
		defer close(messages)
		for {
			l.ws.SetReadDeadline(time.Now().Add(30 * time.Second))
			kind, b, e := l.ws.ReadMessage()
			if e != nil {
				return
			}
			data, e := strictjson.Decode(b)
			m, ok := data.(object)
			if e != nil || kind != websocket.TextMessage || !ok {
				m = nil
			}
			select {
			case messages <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	ticker := time.NewTicker(750 * time.Millisecond)
	defer ticker.Stop()
	for {
		var event, packet object
		var ok bool
		select {
		case <-ctx.Done():
			return
		case <-l.d.ctx.Done():
			return
		case <-ticker.C:
		case event = <-l.d.worker.Events():
		case packet, ok = <-messages:
			if !ok {
				return
			}
			if packet == nil {
				packet = object{}
			}
		}
		l.d.mu.Lock()
		if l.d.ctx.Err() != nil || !l.d.s.current(l.v) {
			e = errDesktopPacket
		} else if event != nil {
			e = l.frame(event)
		} else if packet != nil {
			e = l.packet(packet)
		} else {
			e = l.watch()
		}
		l.d.mu.Unlock()
		if e != nil {
			code, message := "desktop-input-rejected", "桌面输入被拒绝，请核对当前画面与输入占用"
			if l.unknown {
				code, message = "desktop-input-unknown", "输入结果未知，请先重新观察，不要重放"
			}
			_ = l.send(object{"type": "error", "code": code, "error": message, "needs_observation": true})
			return
		}
	}
}
func (l *desktopLive) finish() {
	l.d.mu.Lock()
	defer l.d.mu.Unlock()
	cleanup := false
	if l.started {
		if e := l.release(false); e == nil {
			result, err := l.call(object{"action": "stop_live"})
			cleanup = err == nil && result["release_confirmed"] == true
		}
		if !cleanup {
			l.unknown = true
		}
	}
	if l.running {
		state := "idle"
		if l.unknown {
			state = "unknown"
		}
		if e := l.activity(state); e != nil {
			l.unknown = true
		}
	}
	outcome := "not-issued"
	if l.unknown {
		outcome = "unknown"
		l.d.cancel()
	} else if l.inputs > 0 {
		outcome = "acknowledged"
	}
	if l.started {
		b, _ := json.Marshal(object{"session_id": l.d.id, "view_only": l.viewOnly, "inputs_issued": l.inputs, "outcome": outcome, "cleanup_confirmed": cleanup})
		l.d.log("desktop-live-ended", string(b))
	}
}
