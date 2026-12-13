package stationterm

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"sync"
)

type delta struct {
	start, end int64
	data       []byte
}
type Screen struct {
	engine     *Engine
	id, kind   string
	limit      int
	mu         sync.Mutex
	cols, rows int
	state      Object
	chunks     []delta
	buffered   int
	failure    error
	closed     bool
}

func (e *Engine) Screen(kind string, cols, rows, limit int) *Screen {
	var id [12]byte
	rand.Read(id[:])
	return &Screen{engine: e, id: hex.EncodeToString(id[:]), kind: kind, cols: cols, rows: rows, limit: limit}
}
func (s *Screen) call(action string, args Object) Object {
	if s.closed || s.failure != nil || s.engine == nil || s.engine.Path == "" {
		return nil
	}
	if s.state == nil {
		s.state, s.failure = s.engine.call(s.id, "create", Object{"kind": s.kind, "cols": s.cols, "rows": s.rows})
		if s.failure != nil {
			return nil
		}
	}
	next, e := s.engine.call(s.id, action, args)
	if e != nil {
		s.failure = e
		return nil
	}
	if _, ok := next["geometry"].(Object); !ok {
		s.failure = errors.New("missing terminal geometry")
		return nil
	}
	s.state = next
	return next
}
func number(obj Object, key string) int64 {
	n, _ := obj[key].(json.Number)
	v, err := n.Int64()
	if err != nil {
		return -1
	}
	return v
}
func (s *Screen) Feed(data []byte, off int64, live bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.call("feed", Object{"data": data, "off": off, "live": live, "reuse_input": true})
	if v == nil {
		return nil
	}
	var b []byte
	if v["render_original"] == true {
		b = bytes.Clone(data)
	} else {
		raw, _ := v["render_data"].(string)
		var err error
		b, err = base64.StdEncoding.DecodeString(raw)
		if err != nil {
			s.failure = err
			return nil
		}
	}
	s.chunks = append(s.chunks, delta{off - int64(len(data)), off, b})
	s.buffered += len(b)
	for s.buffered > s.limit || len(s.chunks) > 4096 {
		s.buffered -= len(s.chunks[0].data)
		s.chunks[0] = delta{}
		s.chunks = s.chunks[1:]
	}
	replies, _ := v["replies"].([]any)
	var result []string
	for _, item := range replies {
		if text, ok := item.(string); ok {
			result = append(result, text)
		}
	}
	delete(v, "render_data")
	delete(v, "render_original")
	delete(v, "replies")
	return result
}
func (s *Screen) Resize(cols, rows int, presentation bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cols < 20 || cols > 500 || rows < 5 || rows > 200 {
		return false
	}
	if s.call("resize", Object{"cols": cols, "rows": rows, "presentation": presentation}) == nil {
		return false
	}
	s.cols, s.rows = cols, rows
	return true
}

func (s *Screen) metadata() Object {
	o := Object{"managed": s.state != nil && s.failure == nil, "controller": nil, "return_controller": nil, "control_revision": 0, "release_supported": true, "error": ""}
	for k, v := range s.state {
		switch k {
		case "data", "pending", "replies", "render_data", "adapter_state", "render_original":
			continue
		}
		o[k] = v
	}
	if s.failure != nil {
		o["error"] = s.failure.Error()
	}
	return o
}

func (s *Screen) snapshot() Object {
	if s.state == nil || s.failure != nil {
		return nil
	}
	if _, ok := s.state["data"]; !ok {
		if s.call("snapshot", nil) == nil {
			return nil
		}
	}
	result := maps.Clone(s.state)
	result["controller"], result["control_revision"] = nil, 0
	return result
}

// Present returns either complete parser output chunks since the raw cursor,
// or a single canonical screen when replay would start inside a transformed
// chunk. Never split a correction according to its rendered byte length.
func (s *Screen) Present(payload Object, off, revision int64, screen bool) Object {
	s.mu.Lock()
	defer s.mu.Unlock()
	if screen && s.state != nil && s.failure == nil {
		current := number(s.state, "off")
		chunks := s.chunks
		for len(chunks) > 0 && chunks[0].end <= off {
			chunks = chunks[1:]
		}
		complete := off == current || len(chunks) > 0 && chunks[0].start == off
		sameRevision := number(s.state, "revision") == revision
		if off <= 0 || !sameRevision || !complete {
			if snapshot := s.snapshot(); snapshot != nil {
				payload["off"], payload["data_b64"], payload["data"], payload["terminal_snapshot"] = current, "", "", snapshot
				if off > 0 && off < current && sameRevision && !complete {
					payload["terminal_gap"] = Object{"from": off, "to": current}
				}
			}
		} else {
			var b []byte
			for _, d := range chunks {
				b = append(b, d.data...)
			}
			payload["off"], payload["data_b64"], payload["data"] = current, base64.StdEncoding.EncodeToString(b), ""
		}
	}
	payload["terminal_state"] = s.metadata()
	return payload
}

func (s *Screen) Restore(raw []byte) (int64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(raw) == 0 || s.state != nil {
		return 0, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var snapshot Object
	if d.Decode(&snapshot) != nil {
		return 0, false
	}
	g, _ := snapshot["geometry"].(Object)
	cols, rows, off := number(g, "cols"), number(g, "rows"), number(snapshot, "off")
	if cols < 20 || cols > 500 || rows < 5 || rows > 200 || off < 0 || off > math.MaxInt64-1<<32 {
		return 0, false
	}
	for _, key := range []string{"data", "pending"} {
		item, exists := snapshot[key]
		if !exists {
			continue
		}
		text, ok := item.(string)
		if !ok || len(text) > 32<<20 {
			return 0, false
		}
		if _, e := base64.StdEncoding.DecodeString(text); e != nil {
			return 0, false
		}
	}
	s.cols, s.rows = int(cols), int(rows)
	r := s.call("restore", Object{"snapshot": snapshot})
	return off, r != nil && number(r, "off") == off
}
func (s *Screen) Close() json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	snapshot := s.snapshot()
	if s.state != nil {
		_, _ = s.engine.call(s.id, "dispose", nil)
	}
	s.closed = true
	if snapshot == nil {
		return nil
	}
	b, _ := json.Marshal(snapshot)
	return b
}

// Metadata does not fetch screen contents from the parser process.
func (s *Screen) Metadata() Object { s.mu.Lock(); defer s.mu.Unlock(); return s.metadata() }

// Hold the visible screen during a private protocol exchange. The terminal
// still advances its raw cursor. EndInternal forces a fresh presentation.
func (s *Screen) BeginInternal() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.call("begin_internal", nil)["internal_output"] == true
}
func (s *Screen) EndInternal(output string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.call("end_internal", Object{"output": output, "restore_prompt": false})
	delete(m, "log_prompt")
}
