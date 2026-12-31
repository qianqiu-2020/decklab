//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationterm"
)

// A set belongs to one serial attachment, never to a device label. Reusing a
// physical socket therefore cannot revive a terminal opened for another board.
type shellSet struct {
	// A transient probe, tunnel or PTY handover can share a transport.
	// Admission of an incompatible link takes its write lock.
	adbUse, sshUse sync.RWMutex
	mu             sync.Mutex
	active         map[string]*shell
	pending        int
}

func (set *shellSet) reserve(limit int) bool {
	set.mu.Lock()
	defer set.mu.Unlock()
	if len(set.active)+set.pending >= limit {
		return false
	}
	set.pending++
	return true
}
func (set *shellSet) release() { set.mu.Lock(); set.pending--; set.mu.Unlock() }
func (set *shellSet) transport(channel string) *sync.RWMutex {
	if channel == "adb" {
		return &set.adbUse
	}
	return &set.sshUse
}
func (set *shellSet) add(h *shell) {
	use := set.transport(h.kind)
	use.RLock()
	defer use.RUnlock()
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.active == nil {
		set.active = map[string]*shell{}
	}
	set.active[h.sid] = h
}
func (set *shellSet) remove(h *shell) {
	set.mu.Lock()
	defer set.mu.Unlock()
	if set.active[h.sid] == h {
		delete(set.active, h.sid)
	}
}
func (set *shellSet) all() []*shell {
	set.mu.Lock()
	defer set.mu.Unlock()
	list := make([]*shell, 0, len(set.active))
	for _, h := range set.active {
		list = append(list, h)
	}
	slices.SortFunc(list, func(a, b *shell) int { return a.created.Compare(b.created) })
	return list
}
func (v view) shell(sid string) *shell {
	if v.a == nil || v.b == nil {
		return nil
	}
	set := &v.a.shells
	set.mu.Lock()
	defer set.mu.Unlock()
	h := set.active[sid]
	if h == nil || h.v.serial() != v.serial() {
		return nil
	}
	return h
}

type shell struct {
	s                                *Station
	v                                view
	kind, sid, title, address, actor string
	generation                       int64
	persistent                       bool
	dedicated                        bool // explicitly opened SSH terminal, never the implicit default
	share                            string
	collaborator                     object
	created                          time.Time
	done                             chan struct{}
	wire                             stationadb.Terminal
	stream                           *window
	parser                           *stationterm.Screen
	log                              serialLog

	// The command lock orders changes of control, writes, resize, and close.
	// No registry waits occur under the output lock.
	control              sync.Mutex
	controller, previous *stationlease.Controller
	revision             int64
	inputs               terminalInputHistory
	commands             commandLines
	output               sync.Mutex
	cols, rows           int
	touched              time.Time
	closed               bool
	status               string
	closeErr             error
}

func (h *shell) record(ctx context.Context, action string) error {
	_, e := h.s.registry.Terminal(ctx, stationtask.TerminalRequest{Action: action, Serial: h.v.serial(), SID: h.sid, Actor: h.actor, Title: h.title, Address: h.address})
	return e
}
func (h *shell) attach(ctx context.Context, client string) error {
	if !h.s.current(h.v) || !h.v.live() || h.s.ctx.Err() != nil {
		return problem(409, "device connection changed")
	}
	if err := h.s.grants.CheckActor(ctx, h.actor, h.generation); err != nil {
		return err
	}
	h.sid = h.kind + randomID()
	h.created = time.Now()
	h.touched = h.created
	h.done = make(chan struct{})
	h.controller = &stationlease.Controller{Actor: h.actor, Client: client}
	h.revision = 1
	h.cols, h.rows = 120, 32
	h.stream = newWindow(h.s.config.Scrollback)
	h.log.directory = h.v.b.archive
	h.log.prefix = h.kind + "-" + h.sid
	h.log.root = h.s.logs
	if e := h.record(ctx, "open"); e != nil {
		return e
	}
	h.parser = h.s.terminal.Screen(h.kind, h.cols, h.rows, h.s.config.Scrollback)
	h.v.a.shells.add(h)
	h.s.workers.Add(1)
	go h.consume()
	if !h.s.current(h.v) || !h.v.live() {
		h.stop()
		return problem(409, "device connection changed")
	}
	if e := h.s.grants.CheckActor(ctx, h.actor, h.generation); e != nil {
		h.stop()
		return e
	}
	return nil
}
func (h *shell) stop() {
	h.output.Lock()
	closeNow := !h.closed
	h.closed = true
	h.output.Unlock()
	if closeNow {
		h.wire.Close()
	}
}
func (h *shell) alive() bool { h.output.Lock(); defer h.output.Unlock(); return !h.closed }
func (h *shell) guard() {
	idle := h.s.config.TerminalIdle
	var check <-chan time.Time
	if !h.persistent {
		timer := time.NewTicker(min(idle, 10*time.Second))
		defer timer.Stop()
		check = timer.C
	}
	for {
		select {
		case <-h.done:
			return
		case <-h.s.ctx.Done():
			h.stop()
			return
		case <-h.v.a.stop:
			h.stop()
			return
		case <-check:
			h.output.Lock()
			expired := !h.closed && time.Since(h.touched) >= idle
			if expired {
				h.closed = true
			}
			h.output.Unlock()
			if expired {
				h.wire.Close()
				return
			}
		}
	}
}
func (h *shell) consume() {
	defer h.s.workers.Done()
	defer close(h.done)
	go h.guard()
	defer func() {
		h.stop()
		h.log.close()
		h.parser.Close()
		h.closeErr = h.record(context.Background(), "close")
		h.v.a.shells.remove(h)
		h.stream.close()
	}()
	for {
		data, e := h.wire.Receive()
		if len(data) > 0 {
			h.output.Lock()
			if h.closed {
				h.output.Unlock()
				return
			}
			feedback := h.parser.Feed(data, h.stream.cursor()+int64(len(data)), true)
			h.stream.append(data)
			h.output.Unlock()
			h.log.append(data)
			if len(feedback) > 0 {
				h.control.Lock()
				for _, line := range feedback {
					if err := h.sendFeedback(line); err != nil {
						e = err
						break
					}
				}
				h.control.Unlock()
			}
		}
		if e != nil {
			h.output.Lock()
			if !h.closed && !errors.Is(e, io.EOF) {
				h.status = "terminal connection ended"
			}
			h.output.Unlock()
			return
		}
	}
}

func (h *shell) describe(meta object) object {
	if meta == nil {
		meta = object{}
	}
	meta["controller"], meta["return_controller"], meta["control_revision"] = h.controller, h.previous, h.revision
	return meta
}
func (h *shell) snapshot() object {
	h.control.Lock()
	defer h.control.Unlock()
	h.output.Lock()
	defer h.output.Unlock()
	row := object{"sid": h.sid, "kind": h.kind, "actor": h.actor, "title": h.title, "ip": h.address, "persistent": h.persistent, "started": float64(h.created.UnixNano()) / 1e9, "alive": !h.closed, "bytes": min(h.stream.cursor(), int64(h.s.config.Scrollback)), "log_error": h.log.snapshot().Error, "transport_error": h.status, "terminal_state": h.describe(h.parser.Metadata())}
	if h.dedicated {
		row["dedicated"] = true
	}
	if h.share != "" {
		row["share_creator"] = h.share
	}
	if h.collaborator != nil {
		row["collaborator"] = h.collaborator
	}
	return row
}
func (h *shell) page(ctx context.Context, t terminalRead) object {
	h.output.Lock()
	h.touched = time.Now()
	h.output.Unlock()
	p := h.stream.read(ctx, t.off, t.mode, t.limit, t.wait)
	h.control.Lock()
	defer h.control.Unlock()
	h.output.Lock()
	defer h.output.Unlock()
	m := p.fields(t.mode)
	m["sid"], m["key"], m["ip"], m["alive"], m["data"] = h.sid, h.v.key(), h.address, !h.closed, string(p.Data)
	m["terminal_geometry"] = object{"cols": h.cols, "rows": h.rows}
	m["terminal_initial_geometry"] = object{"cols": 120, "rows": 32}
	h.parser.Present(m, t.off, t.revision, t.screen)
	for _, key := range []string{"terminal_state", "terminal_snapshot"} {
		if state, ok := m[key].(object); ok {
			h.describe(state)
		}
	}
	if h.s.degrading() {
		m["registry_degraded"] = true
	}
	return m
}

func (h *shell) revoke(ctx context.Context, actor string) bool {
	if h.actor == actor {
		h.stop()
		select {
		case <-h.done:
			return h.closeErr == nil
		case <-ctx.Done():
			return false
		}
	}
	h.control.Lock()
	defer h.control.Unlock()
	if h.previous != nil && h.previous.Actor == actor {
		h.previous = nil
		h.revision++
	}
	if h.controller != nil && h.controller.Actor == actor {
		h.controller, h.previous = h.previous, nil
		h.revision++
	}
	return true
}
func (h *shell) conflict(status int) (object, error) {
	code := "session-controlled"
	if status == 403 {
		code = "forbidden"
	}
	return object{"code": code, "terminal_state": h.describe(h.parser.Metadata())}, problem(status, strings.ToUpper(h.kind)+" 会话的输入控制权已变化")
}

// Refreshing metadata for this same board does not replace its connection.
func (h *shell) current() bool {
	s, a := h.s, h.v.a
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.ports[a.port.Key] == a && a.board != nil && a.board.record.Serial == h.v.serial() && h.v.live()
}
