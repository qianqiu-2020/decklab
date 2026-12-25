//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationuart"
)

// Console state belongs to one attachment. The same reader that advances the
// raw byte cursor observes the remote grid, including split escape sequences.
// Callers hold dispatch. The visible parser's viewport alone is not evidence
// that a remote stty command succeeded.
type serialDisplay struct {
	tail                                        []byte
	submission                                  serialSubmission
	cols, rows                                  int
	history                                     []serialGeometry
	attempted, environmentPending, inputPending bool
	actor, client                               string
}

// Only remember the terminating key, never the submitted text. An echo or
// a cursor movement over an old prompt is not a reply to an Enter key.
// This evidence is local to the attachment and is not a probe preference.
type serialSubmission struct {
	key       byte
	lineBreak bool
	atPrompt  bool
	ending    string
}

func (s *serialSubmission) begin(data string, owner bool) {
	s.key, s.lineBreak, s.atPrompt = 0, false, false
	if !owner || len(data) == 0 || strings.ContainsAny(data[:len(data)-1], "\r\n\x03") {
		return
	}
	switch last := data[len(data)-1]; last {
	case '\r', '\n', '\x03':
		s.key = last
	}
}

func (s *serialSubmission) observe(data []byte, ready bool) {
	if s.key == 0 {
		return
	}
	s.lineBreak = s.lineBreak || bytes.IndexByte(data, '\n') >= 0
	if s.lineBreak && ready {
		if s.key != '\x03' {
			s.ending = string(s.key)
		}
		s.key, s.atPrompt = 0, true
	}
}

type serialGeometry struct {
	off        int64
	cols, rows int
}

var (
	idleShell    = regexp.MustCompile(`^(?:[^\s@]+@[^\s]+[#$]|\[[^\]\r\n]*@[^\]\r\n]+\][#$]|(?:~(?:/[^\s#$]+)?|/[^\s#$]*)[ \t]+[#$])[ \t]*$`)
	serialMarker = regexp.MustCompile(`\x1b\[8;(\d{1,3});(\d{1,3})t|(?:^|[\r\n])(?:\[[^\r\n]{1,40}\]\s*)?Linux version \d|(?:^|[\r\n])\[\s*0\.000000\] |\x00sys:\s*0x[0-9a-f]+|(?:^|[\r\n])U-Boot(?: SPL)? \d{4}\.\d{2}`)
)

func promptTail(data []byte) bool {
	line := data[bytes.LastIndexAny(data, "\r\n")+1:]
	if len(line) >= 256 {
		return false
	}
	return idleShell.MatchString(stationshell.Clean(line))
}
func (d *serialDisplay) ready() bool      { return !d.inputPending && promptTail(d.tail) }
func (d *serialDisplay) configured() bool { return d.cols != 0 && d.attempted && !d.environmentPending }
func geometry(cols, rows int) any {
	if cols == 0 {
		return nil
	}
	return object{"cols": cols, "rows": rows}
}
func (d *serialDisplay) at(off int64) any {
	for i := len(d.history) - 1; i >= 0; i-- {
		if v := d.history[i]; v.off <= off {
			return geometry(v.cols, v.rows)
		}
	}
	return nil
}
func (d *serialDisplay) observe(data []byte, end int64, capacity int) {
	prior := len(d.tail)
	joined := append(d.tail, data...)
	// Avoid a full regexp scan on large ordinary serial/transfer chunks. Include
	// the preceding tail so a marker split across reads is still detected.
	var markers [][]int
	if bytes.Contains(joined, []byte("\x1b[8;")) || bytes.Contains(joined, []byte("Linux version ")) ||
		bytes.Contains(joined, []byte("0.000000] ")) || bytes.Contains(joined, []byte("U-Boot")) ||
		bytes.Contains(joined, []byte("\x00sys:")) {
		markers = serialMarker.FindAllSubmatchIndex(joined, -1)
	}
	for _, m := range markers {
		if m[1] <= prior {
			continue
		}
		if m[2] >= 0 {
			rows, _ := strconv.Atoi(string(joined[m[2]:m[3]]))
			cols, _ := strconv.Atoi(string(joined[m[4]:m[5]]))
			if rows < 2 || rows > 200 || cols < 20 || cols > 500 {
				continue
			}
			d.rows, d.cols = rows, cols
		} else {
			d.rows, d.cols, d.actor, d.client = 0, 0, "", ""
			d.environmentPending, d.attempted = false, false
			d.submission = serialSubmission{}
		}
		d.history = append(d.history, serialGeometry{end - int64(len(joined)-m[1]), d.cols, d.rows})
	}
	for len(d.history) > 1 && d.history[1].off <= end-int64(capacity) {
		d.history = d.history[1:]
	}
	d.tail = append(joined[:0], joined[max(0, len(joined)-256):]...)
	if d.inputPending && promptTail(d.tail) {
		d.inputPending = false
	}
	if d.submission.key != 0 {
		d.submission.observe(data, d.ready())
	}
}
func (a *attachment) presentSerial(out object, t terminalRead, start int64) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	a.screen.Present(out, t.off, t.revision, t.screen)
	state, _ := out["terminal_state"].(object)
	d := &a.display
	state["serial_ready"] = !a.stopping.Load() && a.private == nil && d.ready()
	state["serial_configured"] = d.configured()
	out["terminal_geometry"] = geometry(d.cols, d.rows)
	out["terminal_initial_geometry"] = d.at(start)
}

const serialEnvironment = `if command -v infocmp >/dev/null 2>&1 && infocmp xterm-256color >/dev/null 2>&1; then export TERM=xterm-256color; fi; case ${LC_ALL:-${LC_CTYPE:-$LANG}} in *UTF-8*|*utf8*|*UTF8*) stty iutf8;; esac`

func (s *Station) resizeSerial(r request, v view) (object, error) {
	a := v.a
	cols, ec := intField(r.data, "cols", 0, 20, 500)
	rows, er := intField(r.data, "rows", 0, 2, 200)
	off, eo := intField(r.data, "observed_off", -1, 0, 1<<63-1)
	auto, ok1 := r.data["automatic"].(bool)
	presentation, ok2 := r.data["presentation"].(bool)
	if ec != nil || er != nil || eo != nil || cols < 20 || rows < 2 || off < 0 || (!ok1 && serialHasKey(r.data, "automatic")) || (!ok2 && serialHasKey(r.data, "presentation")) {
		return nil, problem(400, "invalid serial geometry")
	}
	if e := s.serialAllowed(r.ctx, r, v, true); e != nil {
		return nil, e
	}
	skip := object{"skipped": true}
	if rows < 5 && (auto || presentation) {
		return skip, nil
	}
	a.dispatch.Lock()
	d := &a.display
	state := a.screen.Metadata()
	phase := text(state, "phase")
	if presentation {
		defer a.dispatch.Unlock()
		collapsed := d.cols != 0 && d.rows < 5 && rows >= 5 && text(child(state, "cursor"), "buffer") == "normal"
		if a.private != nil || !collapsed && (d.cols != 0 || phase != "text" || d.inputPending && state["needs_boot_viewport"] != true) {
			return skip, nil
		}
		if collapsed {
			cols = int64(d.cols)
		}
		if !a.screen.Resize(int(cols), int(rows), true) {
			return nil, problem(409, "managed screen unavailable")
		}
		if collapsed {
			d.attempted, d.environmentPending = false, false
			d.cols, d.rows = 0, 0
			d.history = append(d.history, serialGeometry{off, 0, 0})
		}
		return object{"terminal_state": a.screen.Metadata()}, nil
	}
	if profile := a.profile.Load(); profile == nil || profile.probe != "linux" {
		a.dispatch.Unlock()
		return object{"code": "terminal-mode-disabled"}, problem(409, "当前探测模式未启用 Linux 终端尺寸同步")
	}
	if off != a.stream.cursor() || !d.ready() || a.private != nil || phase == "firmware" || phase == "application" {
		a.dispatch.Unlock()
		return object{"code": "not-idle"}, problem(409, "等待新的空闲 Linux shell 提示符")
	}
	if r.owns(a.input.owner()) {
		d.actor, d.client = r.actor, r.client
	}
	same := d.cols == int(cols) && d.rows == int(rows)
	if auto && (d.actor != "" && (d.actor != r.actor || d.client != r.client) || d.attempted && d.cols == 0 || same && d.configured()) {
		skip["geometry"] = geometry(d.cols, d.rows)
		a.dispatch.Unlock()
		return skip, nil
	}
	environment := auto && same && d.attempted && d.environmentPending
	a.dispatch.Unlock()
	flow := " -ixon -ixoff"
	if a.settings.Flow == "xonxoff" {
		flow = ""
	}
	command := fmt.Sprintf(`stty echoctl%s rows %d cols %d && printf '\033[8;%d;%dt'`, flow, rows, cols, rows, cols)
	if environment {
		command = serialEnvironment
	}
	ending := a.newline
	if ending == "" {
		ending = "\r"
	}
	ctx, stop := context.WithTimeout(r.ctx, 3*time.Second)
	defer stop()
	defer a.begin(ctx, stop, "terminal-setup", r.actor, 3*time.Second)()
	capture := a.captureFrame(randomID())
	defer a.finishSetup(capture)
	guard := func(ctx context.Context) error { return s.serialAllowed(ctx, r, v, true) }
	prepared := false
	before := func(ctx context.Context, n int) error {
		if e := guard(ctx); e != nil || n > 0 {
			return e
		}
		a.dispatch.Lock()
		defer a.dispatch.Unlock()
		if off != a.stream.cursor() || a.private != capture || !prepared && !d.ready() {
			return problem(409, "serial output changed")
		}
		if prepared {
			return nil
		}
		prepared = true
		if !d.attempted || !auto {
			d.environmentPending = true
		}
		if environment {
			d.environmentPending = false
		}
		d.attempted, d.inputPending = true, true
		d.actor, d.client = r.actor, r.client
		if d.cols == 0 {
			d.history = append(d.history, serialGeometry{off, 80, 24})
		}
		return nil
	}
	c := console{ctx: ctx, a: a, capture: capture.w}
	var start int64
	if !s.config.simulated && serialTurns(v) {
		c.guard = guard
		c.beforeFirst = func(ctx context.Context) error { return before(ctx, 0) }
		var err error
		start, err = c.typeSetup(command, ending)
		if err != nil {
			if !prepared {
				return nil, err
			}
			return object{"outcome": "unknown"}, problem(502, "serial setup unconfirmed")
		}
	} else {
		line := []byte(command + ending)
		n, e := a.device.Write(ctx, line, stationuart.WriteGuards{BeforeOpen: guard, BeforeWrite: before})
		if e != nil && n == 0 {
			return nil, e
		}
		if e != nil || n != len(line) {
			return object{"outcome": "unknown"}, problem(502, "serial setup unconfirmed")
		}
	}
	// Complete the hidden exchange on the one reader's fresh prompt. In
	// particular a matching geometry marker cannot release queued keys early.
	reply, err := c.wait(start, 3*time.Second, promptTail)
	// Reuse the owner's already verified stty exchange, without sending
	// an extra Enter. Do not teach background jobs an unprobed newline
	// or discard unfinished input tracked for another terminal.
	if err == nil && !environment && a.newline == "" && r.owner && r.actor == "web" && r.share == "" && r.member == nil {
		marker := []byte(fmt.Sprintf("\x1b[8;%d;%dt", rows, cols))
		if _, tail, found := bytes.Cut(reply, marker); found && promptTail(tail) {
			a.dispatch.Lock()
			if a.private == capture && d.attempted && d.cols == int(cols) && d.rows == int(rows) &&
				d.ready() && capture.w.cursor() == start+int64(len(reply)) {
				d.submission.ending = ending
			}
			a.dispatch.Unlock()
		}
	}
	return object{"pending": true, "error": ""}, nil
}
func (a *attachment) finishSetup(capture *internalCapture) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if a.private != capture {
		return
	}
	a.private = nil
	capture.w.close()
	if capture.held {
		output := strings.TrimRight(capture.display.String(), "\n")
		if a.display.ready() {
			a.screen.EndSerialSetup(output)
		} else {
			a.screen.EndInternal(output)
		}
	}
}
func serialHasKey(o object, key string) bool { _, ok := o[key]; return ok }
