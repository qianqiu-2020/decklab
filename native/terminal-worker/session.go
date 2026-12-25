package main

import (
	"bytes"
	"encoding/base64"
	"errors"
	"math/rand/v2"
	"runtime"
	"strings"

	xterm "github.com/gitpod-io/xterm-go"
)

const maxPendingControl = 1024 * 1024
const writeQuantum = 4 * 1024

type adapter struct {
	Phase        string    `json:"phase"`
	Linux        bool      `json:"linux,omitempty"`
	BootStage    string    `json:"boot_stage,omitempty"`
	GrubMenu     string    `json:"grub_menu,omitempty"`
	Scan         string    `json:"scan"`
	TextGeometry *geometry `json:"text_geometry"`
	Progress     *progress `json:"progress"`
}

type heldScreen struct {
	info    map[string]any
	layout  geometry
	data    []byte
	pending []byte
}

type session struct {
	term      *xterm.Terminal
	kind      string
	revision  uint64
	offset    int64
	pending   []byte
	replies   []string
	internal  *heldScreen
	live      bool
	restoring bool
	adapter
}

func newSession(r request) (*session, error) {
	if !r.geometry.valid() {
		return nil, errors.New("invalid terminal geometry")
	}
	s := &session{kind: r.Kind, revision: 1 + uint64(rand.Uint32()), offset: r.Off}
	s.Phase = initialPhase(s.kind)
	if s.kind == "serial" {
		s.Progress = newProgress()
	}
	s.replace(r.geometry)
	return s, nil
}

func initialPhase(kind string) string {
	if kind == "serial" {
		return "text"
	}
	return "shell"
}

func (s *session) replace(layout geometry) {
	if s.term != nil {
		s.term.Dispose()
	}
	s.term = xterm.New(xterm.WithCols(layout.Cols), xterm.WithRows(layout.Rows), xterm.WithScrollback(8000),
		xterm.WithWindowOptions(xterm.WindowOptions{SetWinSizeChars: true, GetWinSizeChars: true}))
	s.term.OnData(s.reply)
	s.registerHandlers()
}

func (s *session) layout() geometry {
	return geometry{Cols: s.term.Cols(), Rows: s.term.Rows()}
}

func (s *session) resize(layout geometry) {
	if layout.valid() && layout != s.layout() {
		s.term.Resize(layout.Cols, layout.Rows)
		s.revision++
	}
}

func (s *session) reply(data string) {
	if s.live && len(data) <= 8192 {
		s.replies = append(s.replies, data)
	}
}

func (s *session) push(data []byte, live bool) {
	s.live = live
	// Another terminal may have a short request pending while this lane
	// parses a burst. The lane itself does not accept the next command until
	// the complete VT stream and its replies have been processed.
	for len(data) > writeQuantum {
		s.term.Write(data[:writeQuantum])
		data = data[writeQuantum:]
		runtime.Gosched()
	}
	s.term.Write(data)
	s.live = false
}

func terminalModes(term *xterm.Terminal) map[string]any {
	modes := term.DecPrivateModes()
	mouse := strings.ToLower(modes.MouseTrackingMode)
	if mouse == "" {
		mouse = "none"
	}
	return map[string]any{
		"applicationCursorKeysMode": modes.ApplicationCursorKeys, "applicationKeypadMode": modes.ApplicationKeypad,
		"bracketedPasteMode": modes.BracketedPasteMode, "insertMode": term.Modes().InsertMode,
		"mouseTrackingMode": mouse, "originMode": modes.Origin, "reverseWraparoundMode": modes.ReverseWraparound,
		"sendFocusMode": modes.SendFocus, "wraparoundMode": modes.Wraparound,
	}
}

func (s *session) info() map[string]any {
	if s.internal != nil {
		info := make(map[string]any, len(s.internal.info))
		for key, value := range s.internal.info {
			info[key] = value
		}
		info["off"] = s.offset
		info["internal_output"] = true
		return info
	}
	buffer, phase := "normal", s.Phase
	if s.term.IsAltBufferActive() {
		buffer = "alternate"
	}
	if phase != "firmware" && (buffer == "alternate" || s.Progress != nil && s.Progress.SourceRows != 0) {
		phase = "application"
	}
	return map[string]any{
		"geometry": s.layout(), "phase": phase, "revision": s.revision, "off": s.offset,
		"modes": terminalModes(s.term), "internal_output": false,
		"cursor":              map[string]any{"x": s.term.CursorX(), "y": s.term.CursorY(), "buffer": buffer},
		"needs_boot_viewport": s.kind == "serial" && s.Linux && s.TextGeometry == nil && phase == "text" && buffer == "normal",
	}
}

func (s *session) restore(saved snapshot) error {
	if !saved.Geometry.valid() || saved.Off < 0 || len(saved.Pending) > maxPendingControl {
		return errors.New("invalid terminal snapshot")
	}
	s.restoring = true
	s.internal = nil
	s.replace(saved.Geometry)
	s.push(saved.Data, false)
	s.push(saved.Pending, false)
	s.restoring = false
	s.offset, s.pending, s.adapter = saved.Off, saved.Pending, saved.Adapter
	if s.kind != "serial" || s.Phase != "firmware" || s.Linux || !validGrubMenu(s.GrubMenu) {
		s.GrubMenu = ""
	}
	if s.Phase == "" {
		s.Phase = initialPhase(s.kind)
	}
	if s.TextGeometry != nil && !s.TextGeometry.valid() {
		s.TextGeometry = nil
	}
	if s.kind == "serial" && s.Progress == nil {
		s.Progress = newProgress()
	}
	return nil
}

func (s *session) beginInternal() {
	if s.internal != nil || s.term.IsAltBufferActive() {
		return
	}
	s.internal = &heldScreen{info: s.info(), layout: s.layout(), data: observerSnapshot(s.term),
		pending: bytes.Clone(s.pending)}
}

func (s *session) endInternal(r request) string {
	held := s.internal
	s.internal = nil
	s.revision++
	if r.Discard {
		return ""
	}
	current, phase := s.layout(), s.Phase
	currentModes := s.term.DecPrivateModes()
	var prompt string
	var pending []byte
	if r.RestorePrompt == nil || *r.RestorePrompt {
		buf := s.term.Buffer()
		if line := buf.Lines.Get(buf.YBase + buf.Y); line != nil {
			prompt = line.TranslateToString(false, 0, min(buf.X, current.Cols))
		}
		pending = s.pending
	}
	settings := resettableModes(currentModes, s.term.Modes().InsertMode)
	s.restoring = true
	s.replace(held.layout)
	s.push(held.data, false)
	s.resize(current)
	output := strings.ReplaceAll(strings.ReplaceAll(r.Output, "\r\n", "\n"), "\n", "\r\n")
	if output != "" {
		output += "\r\n"
	}
	s.push([]byte(settings+"\r\x1b[2K"+output+prompt), false)
	s.push(pending, false)
	s.pending, s.restoring, s.Phase = pending, false, phase
	return prompt
}

func (s *session) feed(data []byte, live bool) []byte {
	if s.kind == "serial" {
		data = s.Progress.rewrite(data, s.term.Rows())
	}
	s.pending = carryAfter(s.pending, data)
	if len(s.pending) > maxPendingControl {
		data = append(bytes.Clone(data), 0x18)
		s.pending = nil
	}
	s.push(data, live)
	return data
}

func (s *session) handle(r request) (map[string]any, error) {
	switch r.Action {
	case "feed":
		s.replies = []string{}
		var data []byte
		if s.kind == "serial" {
			data = s.serialInput(r.Data, r.Live)
		} else {
			data = s.feed(r.Data, r.Live)
		}
		s.offset = r.Off
		info := s.info()
		info["replies"] = s.replies
		switch {
		case s.internal != nil:
			info["render_data"] = ""
		case r.ReuseInput && bytes.Equal(r.Data, data):
			info["render_original"] = true
		default:
			info["render_data"] = base64.StdEncoding.EncodeToString(data)
		}
		return info, nil
	case "snapshot":
		data, pending := []byte(nil), s.pending
		if s.internal != nil {
			data, pending = s.internal.data, s.internal.pending
		} else {
			data = observerSnapshot(s.term)
		}
		info := s.info()
		info["data"] = base64.StdEncoding.EncodeToString(data)
		info["pending"] = base64.StdEncoding.EncodeToString(pending)
		state := s.adapter
		if state.Progress != nil {
			state.Progress = state.Progress.snapshot()
		}
		info["adapter_state"] = state
		return info, nil
	case "restore":
		if err := s.restore(r.Snapshot); err != nil {
			return nil, err
		}
	case "resize":
		s.resize(r.geometry)
		if s.kind == "serial" && r.Presentation && r.geometry.valid() {
			s.TextGeometry = &r.geometry
		}
	case "begin_internal":
		s.beginInternal()
	case "end_internal":
		if s.internal != nil {
			prompt := s.endInternal(r)
			info := s.info()
			if !r.Discard {
				info["log_prompt"] = prompt
			}
			return info, nil
		}
	case "dispose":
	default:
		return nil, errors.New("unknown terminal action")
	}
	return s.info(), nil
}
