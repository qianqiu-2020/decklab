//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

// Some consoles lose incoming bytes when the board is transmitting, even
// with very short writes. Select by hardware, never by a case's project.
func serialTurns(v view) bool {
	var model string
	if v.b != nil {
		model = text(v.b.info, "model")
	} else if v.a != nil {
		if m := v.a.metadata.Load(); m != nil {
			model = text(*m, "model")
		}
	}
	return stationcases.BoardChip(model) == "K1"
}

const (
	turnQuiet     = 35 * time.Millisecond
	turnEchoQuiet = 2 * time.Millisecond
)

func (c console) turnMismatch() error {
	if c.staging {
		return problem(409, stationtask.SerialInputMismatch)
	}
	return problem(409, stationtask.SerialCommandMismatch)
}

// Check the receive cursor again after opening the writer and checking
// the lease. Unrelated output is not permission to send the next packet.
func (c console) writeTurn(line string, offset int, at int64) error {
	guard := c.guard
	c.guard = func(ctx context.Context) error {
		if err := guard(ctx); err != nil {
			return err
		}
		if c.a.stopping.Load() || c.raw().cursor() != at {
			return c.turnMismatch()
		}
		return ctx.Err()
	}
	return c.writeBurst(line, offset)
}

// A failed setup (including a private resize or idle check) can leave
// a partial command in the editor without an associated durable task.
// Never use an automatic newline to find out. A fresh line and prompt
// on this connection allow normal work again, subject to the usual
// reservation and recovery checks. Callers hold the attachment writer.
func (c console) checkPendingTurn(login bool) error {
	a := c.a
	if a.turnPending == nil {
		return nil
	}
	b := a.stream.read(c.ctx, *a.turnPending, "tail", 2048, 0).Data
	i := bytes.LastIndexByte(b, '\n')
	line := stationshell.Clean(b[i+1:])
	if i < 0 || !(shellPrompt.MatchString(line) || loginPrompt.MatchString(line) || login && secretPrompt.MatchString(line)) {
		return problem(409, "finish the existing serial shell line first")
	}
	a.turnPending = nil
	return nil
}

func (c console) quietPrompt(prompt *regexp.Regexp) (int64, error) {
	ctx, cancel := context.WithTimeout(c.ctx, inputPartTimeout)
	defer cancel()
	for {
		at := c.raw().cursor()
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(turnQuiet):
		}
		if at != c.raw().cursor() {
			continue
		}
		if err := c.checkPendingTurn(prompt == secretPrompt); err != nil {
			return 0, err
		}
		tail := stationshell.Clean(c.a.stream.read(ctx, 0, "tail", 2048, 0).Data)
		if strings.TrimSpace(tail[strings.LastIndexByte(tail, '\n')+1:]) == ">" {
			return 0, problem(409, "finish the existing serial shell line first")
		}
		if prompt != secretPrompt && secretPrompt.MatchString(tail) {
			return 0, problem(409, "finish the existing serial login first")
		}
		if prompt == nil || prompt.MatchString(tail) {
			return at, nil
		}
	}
}

func (c console) writeLogin(value, ending string, prompt *regexp.Regexp) (int64, error) {
	if !c.turns {
		return c.a.stream.cursor(), c.write(value + ending)
	}
	ctx, cancel := context.WithTimeout(c.ctx, 10*time.Second)
	defer cancel()
	c.ctx = ctx
	at, err := c.quietPrompt(prompt)
	if err != nil {
		return 0, err
	}
	// A login name can echo. Password entry must already be silent.
	// Never echo-check a password or send another copy on a timeout.
	if prompt == loginPrompt {
		at, err = c.typeTurn(value, at)
		if err != nil {
			return 0, err
		}
		return at, c.writeTurn(ending, len(value), at)
	}
	return at, c.writeTurn(value+ending, 0, at)
}

// Readline in a dumb terminal scrolls by repainting a suffix, padding
// with spaces and moving back over exactly that padding. Check the
// entire painted suffix, not just the last character.
func turnEcho(typed string, got []byte) bool {
	if len(got) == 0 || typed == "" {
		return false
	}
	if got[0] == typed[len(typed)-1] {
		switch string(got[1:]) {
		case "", " \r", "\r\n", "\r\r\n":
			return true
		}
	}
	s, ok := strings.CutPrefix(string(got), "\r<")
	if !ok {
		s, ok = strings.CutPrefix(string(got), "\r\r<")
	}
	if !ok {
		return false
	}
	drawn := strings.TrimRight(s, "\b")
	pad := len(s) - len(drawn)
	visible, ok := strings.CutSuffix(drawn, strings.Repeat(" ", pad))
	return ok && pad > 0 && len(visible) > 1 && strings.HasSuffix(typed, visible)
}

// A damaged character stops the sender before Enter. Never match
// secret input against an echo.
func (c console) typeTurn(line string, at int64) (int64, error) {
	// Horizontal scrolling can leave the end of the prompt visible
	// on the first repaint. Use only this attachment's current line.
	tail := stationshell.Clean(c.a.stream.read(c.ctx, 0, "tail", 2048, 0).Data)
	prompt := tail[strings.LastIndexByte(tail, '\n')+1:]
	painted := prompt + line
	// The driver may call BeforeWrite again at the same offset on
	// backpressure. Consume each echoed byte only once.
	checked := 0
	before := func(ctx context.Context, n int) error {
		if n > checked {
			var err error
			at, err = c.echoAt(painted[:len(prompt)+n], at)
			if err != nil {
				return err
			}
			checked = n
		}
		if err := c.checkWrite(ctx, n); err != nil {
			return err
		}
		if c.a.stopping.Load() || c.raw().cursor() != at {
			return c.turnMismatch()
		}
		return ctx.Err()
	}
	c.a.preventProbe()
	n, err := c.a.device.Write(c.ctx, []byte(line), stationuart.WriteGuards{BeforeOpen: c.guard, BeforeWrite: before, Bytewise: true})
	if n > 0 {
		off := c.a.stream.cursor()
		c.a.turnPending = &off
	}
	if err != nil {
		return 0, err
	}
	if n != len(line) || n == 0 {
		return 0, c.turnMismatch()
	}
	return c.echoAt(painted, at)
}

func (c console) echoAt(typed string, at int64) (int64, error) {
	got, err := c.wait(at, time.Second, func(b []byte) bool { return len(b) != 0 })
	if err != nil {
		return 0, err
	}
	// Allow a split wrap sequence to drain on the single reader.
	for len(got) <= 1024 {
		wait := turnEchoQuiet
		if got[0] == '\r' {
			wait = turnQuiet
		}
		next := c.raw().read(c.ctx, at+int64(len(got)), "", 0, wait)
		if next.Gap {
			return 0, c.turnMismatch()
		}
		if len(next.Data) == 0 {
			break
		}
		got = append(got, next.Data...)
	}
	if !turnEcho(typed, got) {
		return 0, c.turnMismatch()
	}
	return at + int64(len(got)), nil
}

// A fresh nonce plus the cumulative digest acknowledge the actual
// receiver buffer. Waiting for the whole line also keeps the reverse
// direction idle before the following write.
func (c console) turnAck(start int64, tag string, timeout time.Duration) (int64, string, error) {
	var value string
	raw, err := c.wait(start, timeout, func(b []byte) bool {
		prefix, rest, found := bytes.Cut(b, []byte("\n"+tag))
		if !found {
			return false
		}
		line, tail, complete := bytes.Cut(rest, []byte("\n"))
		if complete && len(tail) == 0 && len(bytes.TrimSpace([]byte(stationshell.Clean(prefix)))) == 0 {
			value = string(bytes.TrimSuffix(line, []byte("\r")))
		}
		return complete
	})
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && c.staging && c.ctx.Err() == nil {
			return 0, "", problem(504, stationtask.SerialInputCheckTimeout)
		}
		return 0, "", err
	}
	select {
	case <-c.ctx.Done():
		return 0, "", c.ctx.Err()
	case <-time.After(turnQuiet):
	}
	return start + int64(len(raw)), value, nil
}

// Only fixed, single-line setup commands can be entered directly.
// User commands and files always go through the verified receiver.
func (c console) typeSetup(line, ending string) (int64, error) {
	// This is a whole exchange of up to 512 guarded writes and reads.
	// Keep any shorter operation, transfer or case deadline.
	ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
	defer cancel()
	c.ctx = ctx
	at, err := c.quietPrompt(shellPrompt)
	if err != nil {
		return 0, err
	}
	at, err = c.typeTurn(line, at)
	if err != nil {
		return 0, err
	}
	// At the exact right margin Readline echoes " \r" and, on Enter,
	// reprints the last character among cursor-movement sequences.
	// Move one column into the next row with a checked, inert space.
	// Do this only for fixed shell lines, never for login input.
	if at >= 2 && string(c.raw().read(c.ctx, at-2, "page", 2, 0).Data) == " \r" {
		if err := c.writeTurn(" ", len(line), at); err != nil {
			return 0, err
		}
		at, err = c.echoAt(" ", at)
		if err != nil {
			return 0, err
		}
	}
	return at, c.writeTurn(ending, len(line), at)
}

// Without a digest tool the last answer contains the whole encoded
// message. Allow for the wire time even on a slow console. VTIME is
// limited to 255 tenths of a second. Leave two seconds for the write
// and two for the receiver to expire after our writer stops.
func turnReadbackSeconds(size, baud int) int {
	baud = max(1, baud)
	seconds := ((size+2*stationshell.TurnData)*12 + baud - 1) / baud
	return min(21, max(int(inputPartTimeout/time.Second), seconds+1))
}

// No CR/LF, probe, verify or abort follows a failed exchange. The
// foreground receiver times out locally even if the collector disappears.
func (c console) sendTurns(command, nonce string, before func() error) (int64, error) {
	// Keep the control traffic off the interactive screen and task log.
	// For normal commands switch back to public output at the commit.
	var private *internalCapture
	if c.capture == nil {
		private = c.a.captureFrame(nonce)
		defer c.a.finishFrame(private)
		c.capture = private.w
	}
	payload := stationshell.TurnPayload(command, nonce)
	seconds := turnReadbackSeconds(len(payload), c.a.settings.Baud)
	at, err := c.typeSetup(stationshell.TurnReceiver(nonce, len(payload), seconds+4), c.frameEnding())
	if err != nil {
		return 0, err
	}
	tag := stationshell.TurnTag(nonce)
	h := sha256.New()
	var portable bool
	for off := 0; ; off += stationshell.TurnData {
		// The reader's idle timer runs during acknowledgement delivery,
		// permission checks and the durable intent write too.
		wait := inputPartTimeout
		if portable && off == len(payload) {
			wait = time.Duration(seconds) * time.Second
		}
		deadline := time.Now().Add(wait + 2*time.Second)
		digest := hex.EncodeToString(h.Sum(nil))
		var value string
		at, value, err = c.turnAck(at, tag, wait)
		if err != nil {
			return 0, err
		}
		// Select the mode only on the empty acknowledgement. Do not
		// downgrade on a bad digest half way through a frame.
		if off == 0 {
			portable = value == tag+tag+" 0:"
		}
		want := digest + "  -"
		if portable {
			digest = tag + tag
			part := payload[:off]
			if off != 0 && off < len(payload) {
				part = "#." + payload[off-stationshell.TurnData:off]
			}
			want = digest + " " + strconv.Itoa(off) + ":" + part
		}
		if value != want {
			return 0, c.turnMismatch()
		}
		ctx, cancel := context.WithDeadline(c.ctx, deadline)
		cc := c
		cc.ctx = ctx
		if off == len(payload) {
			defer cancel()
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			if private != nil {
				c.a.finishFrame(private)
				at += private.start
				cc.capture = nil
			}
			if before != nil {
				if e := before(); e != nil {
					return 0, e
				}
			}
			return at, cc.writeTurn(stationshell.TurnCommit(digest), 1, at)
		}
		part := payload[off : off+stationshell.TurnData]
		err = cc.writeTurn("#."+part, 1, at)
		cancel()
		if err != nil {
			return 0, err
		}
		_, _ = h.Write([]byte(part))
	}
}
