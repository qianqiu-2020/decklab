package stationdesktop

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image/png"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationshell"
)

// This program runs on the selected Debian target. Its only channel to the
// station is one non-tty USB shell. No program, endpoint or command is supplied
// by the caller. The password is never part of the shell command.
//
//go:embed desktop_initial_user.py
var initialProgram string

var ErrInitialUser = errors.New("initial setup not confirmed")
var initialName = regexp.MustCompile("^[a-z_][a-z0-9_-]{0,31}$")
var bindingFormat = regexp.MustCompile("^[a-f0-9]{64}$")

// InitialWizard is private to one reserved desktop. The caller serializes
// its use, and destroys it when that desktop closes.
type InitialWizard struct {
	username, binding, uid                   string
	prepared, submitted, finished, confirmed bool
}

type InitialReply struct {
	Status  string `json:"status"`
	UID     string `json:"uid"`
	Account bool   `json:"account_confirmed"`
	Admin   bool   `json:"administrator_confirmed"`
	Closed  bool   `json:"wizard_closed"`
	Session string `json:"session_state"`
}

type InitialScreen struct {
	Check   func() error
	Leaving func() error
	// The only permitted RDP input is selecting the current time zone.
	// No RDP input is allowed on the username and password pages.
	Picture func() (Mode, error)
	Click   func(int, int) error
}

// CheckInitialWindow complements the greeter's active-window and monitor
// checks. In the supported layout the centered 1024x768 wizard must have
// two visible edges and a rendered title, not just a background image.
// Never store, forward or use a frame from a password page here.
func CheckInitialWindow(frame Object) (Mode, error) {
	mode, err := CheckPNG(frame, false)
	if err != nil || mode.Width != 1280 || mode.Height != 800 {
		return Mode{}, ErrInitialUser
	}
	decoded, err := png.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(str(frame, "png_base64"))))
	if err != nil {
		return Mode{}, ErrInitialUser
	}
	light := func(x, y int) int {
		r, g, b, _ := decoded.At(x, y).RGBA()
		return int((r + 2*g + b) >> 10)
	}
	edge := func(x int) bool {
		hits := 0
		for y := 100; y < 750; y += 40 {
			diff := light(x-8, y) - light(x+8, y)
			if diff > 32 || diff < -32 {
				hits++
			}
		}
		return hits >= 12
	}
	low, high := 255, 0
	for y := 38; y < 72; y++ {
		for x := 540; x < 740; x++ {
			l := light(x, y)
			low, high = min(low, l), max(high, l)
		}
	}
	if !edge(128) || !edge(1152) || high-low < 64 {
		return Mode{}, ErrInitialUser
	}
	return mode, nil
}

type initialSignal struct {
	Event   string        `json:"event"`
	Binding string        `json:"binding"`
	X       int           `json:"x"`
	Y       int           `json:"y"`
	Reply   *InitialReply `json:"result"`
}

type initialDialogue struct {
	ctx                                          context.Context
	wizard                                       *InitialWizard
	preparedBinding                              string
	screen                                       InitialScreen
	phase, secret                                string
	inbox                                        chan []byte
	stopped                                      chan struct{}
	pending                                      []byte
	buf                                          []byte
	result                                       *InitialReply
	mode                                         Mode
	selected, approved, committed, ended, logout bool
}

func (d *initialDialogue) StopInput() { close(d.stopped) }

// The ADB client reads stdin concurrently. Supply a line only when the
// corresponding verified receiver announces readiness. End on any deviation.
func (d *initialDialogue) Read(p []byte) (int, error) {
	if d.ctx.Err() != nil {
		return 0, d.ctx.Err()
	}
	if len(d.pending) == 0 {
		select {
		case <-d.stopped:
			return 0, io.EOF
		case <-d.ctx.Done():
			return 0, d.ctx.Err()
		case line := <-d.inbox:
			if line == nil {
				return 0, io.EOF
			}
			d.pending = line
		}
	}
	select {
	case <-d.stopped:
		return 0, io.EOF
	case <-d.ctx.Done():
		return 0, d.ctx.Err()
	default:
	}
	n := copy(p, d.pending)
	clear(d.pending[:n])
	d.pending = d.pending[n:]
	return n, nil
}
func (d *initialDialogue) Write(p []byte) (int, error) {
	n := len(p)
	if d.result != nil || len(d.buf)+n > 1024 {
		return 0, ErrInitialUser
	}
	d.buf = append(d.buf, p...)
	if i := bytes.IndexByte(d.buf, '\n'); i >= 0 {
		var signal initialSignal
		dec := json.NewDecoder(bytes.NewReader(d.buf))
		dec.DisallowUnknownFields()
		if i != len(d.buf)-1 || dec.Decode(&signal) != nil || dec.Decode(new(any)) != io.EOF || d.ctx.Err() != nil {
			return 0, ErrInitialUser
		}
		d.buf = nil
		answer, err := d.respond(signal)
		if err != nil {
			return 0, ErrInitialUser
		}
		if answer != nil {
			answer = append(answer, '\n')
		}
		select {
		case d.inbox <- answer:
		default:
			return 0, ErrInitialUser
		}
	}
	return n, nil
}

func (d *initialDialogue) respond(m initialSignal) ([]byte, error) {
	w := d.wizard
	if m.Event == "stop" && m.Reply == nil {
		d.result = &InitialReply{Status: "stopped", Session: "unknown"}
		return nil, nil
	}
	if d.screen.Check() != nil {
		return nil, ErrInitialUser
	}
	if m.Event == "done" && m.Reply != nil {
		r := m.Reply
		switch d.phase {
		case "prepare":
			if r.Status != "ready" || !bindingFormat.MatchString(m.Binding) || d.mode.Width == 0 ||
				r.UID != "" || r.Account {
				return nil, ErrInitialUser
			}
			d.preparedBinding = m.Binding
		case "submit":
			if !d.committed || r.Status != "created" || m.Binding != w.binding || !r.Account || r.UID == "" {
				return nil, ErrInitialUser
			}

		case "finish":
			if r.Status != "finished" || m.Binding != w.binding || !d.ended || r.UID != w.uid || !r.Account {
				return nil, ErrInitialUser
			}
		case "observe":
			if r.Status != "observed" || m.Binding != w.binding || w.uid != "" && r.UID != w.uid {
				return nil, ErrInitialUser
			}
		default:
			return nil, ErrInitialUser
		}
		d.result = r
		return nil, nil
	}
	if m.Reply != nil {
		return nil, ErrInitialUser
	}
	switch {
	case d.phase == "prepare" && m.Event == "visible" && d.mode.Width == 0:
		mode, err := d.screen.Picture()
		if err != nil || mode.Width != 1280 || mode.Height != 800 {
			return nil, ErrInitialUser
		}
		d.mode = mode
		return json.Marshal(struct{ Width, Height int }{mode.Width, mode.Height})
	case d.phase == "prepare" && m.Event == "timezone" && !d.selected && d.mode.Width > 0:
		if m.X != 884 || m.Y < 500 || m.Y > 580 {
			return nil, ErrInitialUser
		}
		d.selected = true
		if err := d.screen.Click(m.X, m.Y); err != nil {
			return nil, err
		}
	case d.phase == "submit" && m.Event == "password" && !d.approved && m.Binding == w.binding && w.binding != "":
		d.approved = true
		raw, err := json.Marshal(d.secret)
		d.secret = ""
		return raw, err
	case d.phase == "submit" && m.Event == "commit" && d.approved && !d.committed && m.Binding == w.binding:
		d.committed = true
	case d.phase == "finish" && m.Event == "start" && !d.ended && m.Binding == w.binding && w.confirmed:
		if d.screen.Leaving == nil || d.screen.Leaving() != nil {
			return nil, ErrInitialUser
		}
		d.ended = true
	case d.phase == "finish" && m.Event == "logout" && d.ended && !d.logout && w.confirmed && m.Binding == w.binding:
		d.logout = true
	default:
		return nil, ErrInitialUser
	}
	return []byte("true"), nil
}

func (w *InitialWizard) Step(ctx context.Context, ch stationadb.Channel, device stationadb.Device, screen InitialScreen, phase, username, secret string) (InitialReply, error) {
	var empty InitialReply
	if ctx.Err() != nil || ch == nil || ch.Engine() != "native-adb-shell-v2" || device.Serial == "" || !stationadb.ValidBoot(device.BootID) ||
		screen.Check == nil || screen.Check() != nil || phase != "submit" && secret != "" || phase != "prepare" && username != "" {
		return empty, ErrInitialUser
	}
	switch phase {
	case "prepare":
		if w.prepared || !initialName.MatchString(username) || screen.Picture == nil || screen.Click == nil {
			return empty, ErrInitialUser
		}
		w.prepared = true
		w.username = username
	case "submit":
		if !w.prepared || w.binding == "" || w.submitted || secret == "" || !utf8.ValidString(secret) ||
			utf8.RuneCountInString(secret) > 256 || strings.IndexFunc(secret, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return empty, ErrInitialUser
		}
		w.submitted = true
	case "finish":
		if !w.submitted || !w.confirmed || w.finished {
			return empty, ErrInitialUser
		}
		w.finished = true
	case "observe":
		if !w.submitted {
			return empty, ErrInitialUser
		}
	default:
		return empty, ErrInitialUser
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	d := &initialDialogue{ctx: ctx, screen: screen, phase: phase, wizard: w, secret: secret, inbox: make(chan []byte, 1), stopped: make(chan struct{})}
	req, _ := json.Marshal([]string{phase, w.username, w.binding, w.uid, device.BootID})
	d.inbox <- append(req, '\n')
	script := guard(device) + "[ \"$(id -u)\" = 0 ] || exit 1\nulimit -c 0 || exit 1\nexec /usr/bin/python3 -I -c " + stationshell.Quote(setupFacts+"\n"+initialProgram)
	code, err := ch.Run(ctx, script, d, d, io.Discard)
	if err != nil || code != 0 || d.result == nil || len(d.buf) != 0 || ctx.Err() != nil || screen.Check() != nil {
		return empty, ErrInitialUser
	}
	// A valid final line alone does not prove the channel completed or
	// that authorisation survived the last check. Never advance early.
	if phase == "prepare" && d.result.Status == "ready" {
		w.binding = d.preparedBinding
	}
	if phase == "submit" && d.result.Status == "created" {
		w.uid = d.result.UID
		w.confirmed = d.result.Admin && !d.result.Closed
	}
	return *d.result, nil
}
