//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"golang.org/x/sys/unix"
)

// Cross two PTYs. The station still has its normal single reader and
// write-only descriptors. The other end is a real interactive shell.
type turnWire struct {
	tx, rx                  testPort
	toBoard, fromBoard      func([]byte) []byte
	packet                  func([]byte) []byte
	line                    []byte
	packets, commits, lines int
	lastRX                  time.Time
}

func (w *turnWire) pump(t *testing.T, limit time.Duration, done func() bool) {
	t.Helper()
	p := []unix.PollFd{{Fd: int32(w.tx.fd), Events: unix.POLLIN}, {Fd: int32(w.rx.fd), Events: unix.POLLIN}}
	stop := time.Now().Add(limit)
	var buf [4096]byte
	for time.Now().Before(stop) {
		if done() {
			return
		}
		if _, err := unix.Poll(p, 10); err == unix.EINTR {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if p[0].Revents != 0 && p[1].Revents != 0 {
			t.Fatal("directions overlapped")
		}
		for i, want := range p {
			if want.Revents == 0 {
				continue
			}
			n, err := unix.Read(int(want.Fd), buf[:])
			if err != nil || n <= 0 {
				t.Fatal("disconnected", err)
			}
			b := buf[:n]
			if i == 1 {
				if w.fromBoard != nil {
					b = w.fromBoard(b)
				}
				w.tx.feed(t, string(b))
				w.lastRX = time.Now()
				continue
			}
			if w.toBoard != nil {
				b = w.toBoard(b)
			}
			if len(b) == 0 {
				continue
			}
			if len(w.line) > 0 || b[0] == '#' && w.lines > w.commits {
				if len(w.line) == 0 && time.Since(w.lastRX) < 30*time.Millisecond {
					t.Fatal("insufficient turnaround")
				}
				w.line = append(w.line, b...)
				if len(w.line) < stationshell.TurnData+2 {
					continue
				}
				if len(w.line) != stationshell.TurnData+2 {
					t.Fatal("multiple packets without an acknowledgement")
				}
				b, w.line = w.line, nil
				w.packets++
				if bytes.HasPrefix(b, []byte("#=")) {
					w.commits++
				}
				if w.packet != nil {
					b = w.packet(b)
				}
			} else {
				if len(b) != 1 {
					t.Fatal("overlapping bootstrap", len(b))
				}
				if b[0] == '\r' || b[0] == '\n' {
					w.lines++
				}
			}
			w.rx.feed(t, string(b))
		}
	}
	t.Fatalf("stalled after %d lines, %d packets, %d commits", w.lines, w.packets, w.commits)
}

func turnJob(t *testing.T) (*apiFixture, *turnWire, string) {
	t.Helper()
	return turnJobWithPath(t, false)
}

func turnJobWithPath(t *testing.T, isolated bool) (*apiFixture, *turnWire, string) {
	t.Helper()
	f := apiStation(t, false)
	f.s.mu.Lock()
	f.a.board.info["model"] = "spacemit k1-x MUSE-Pi-Pro board"
	f.s.mu.Unlock()
	peer, dir := inputShell(t, 40, isolated)
	wire := turnWire{tx: f.v, rx: peer}
	// A normal prompt challenge uses only Enter. It precedes the first
	// checked line and must not be counted as a receiver.
	first := true
	wire.toBoard = func(b []byte) []byte {
		if first {
			first = false
			if string(b) != "\r" {
				t.Fatal("expected initial prompt check")
			}
			wire.lines--
		}
		return b
	}
	return f, &wire, dir
}

func (wire *turnWire) task(t *testing.T, f *apiFixture, args object) object {
	t.Helper()
	return wire.taskWithin(t, f, args, 60*time.Second)
}

func (wire *turnWire) taskWithin(t *testing.T, f *apiFixture, args object, limit time.Duration) object {
	t.Helper()
	id := f.submitFile(t, args)
	start := time.Now()
	var row object
	var poll time.Time
	wire.pump(t, limit, func() bool {
		if time.Since(poll) < 100*time.Millisecond {
			return false
		}
		poll = time.Now()
		row = f.call(t, "task?id="+id, nil, 200)["task"].(object)
		switch row["state"] {
		case "completed", "failed", "interrupted", "cancelled":
			return true
		}
		return false
	})
	t.Logf("%d lines, %d packets, %d commits in %s", wire.lines, wire.packets, wire.commits, time.Since(start))
	if f.submitFile(t, args) != id {
		t.Fatal("request replayed")
	}
	f.expect(t, "")
	return row
}

func TestSerialTurnsCommandWithInput(t *testing.T) {
	for _, tc := range []struct{ size, frames int }{
		{0, 3}, {1348, 2}, {serialInputBatch, 2}, {serialInputBatch + 1, 5},
	} {
		t.Run(strconv.Itoa(tc.size), func(t *testing.T) {
			testSerialTurnsInput(t, tc.size, tc.frames)
		})
	}
}

func TestSerialTurnsMissingInputTool(t *testing.T) {
	f, wire, dir := turnJobWithPath(t, true)
	// A real shell with the receiver tools but no wc. The first frame
	// refuses before mkdir. The second may only check for absent paths.
	for _, tool := range []string{"stty", "dd", "sha256sum"} {
		bin, err := exec.LookPath(tool)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(bin, filepath.Join(dir, tool)); err != nil {
			t.Fatal(err)
		}
	}
	args := f.serialArgs(t)
	args["command"] = "printf x >> ran"
	args["stdin_artifact"] = f.stageNamed(t, "titanx-case-script", []byte("input"))["id"]
	row := wire.task(t, f, args)
	result := child(row, "result")
	rc := child(result, "serial_receipt")
	if wire.commits != 2 || row["state"] != "failed" || row["outcome"] != "not-issued" ||
		rc["state"] != "input-discarded" || result["cleanup_confirmed"] != true || rc["started_at"] != nil || rc["exit_code"] != nil {
		t.Fatal("wrong pre-write refusal", wire.commits, row["state"], row["outcome"], rc["state"])
	}
	for _, path := range []string{text(rc, "stdin_path"), filepath.Join(dir, "ran")} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("unexpected write")
		}
	}
}

func testSerialTurnsInput(t *testing.T, size, frames int) {
	f, wire, dir := turnJob(t)
	data := make([]byte, size)
	for i := range data {
		data[i] = byte(i*71 + i/23)
	}
	source := f.stageNamed(t, "titanx-case-script", data)
	args := f.serialArgs(t)
	args["timeout"], args["command"], args["stdin_artifact"] = 60, "printf x >> ran;sha256sum", source["id"]
	args["titanx"] = object{"job_id": "job", "command_id": "step", "round": 1}
	// The multi-batch case has five independent 15 s setup deadlines.
	// Allow their sum plus packet time in the PTY relay under -race.
	row := wire.taskWithin(t, f, args, max(60*time.Second, time.Duration(frames)*20*time.Second))
	result := row["result"].(object)
	receipt := result["serial_receipt"].(object)
	if row["state"] != "completed" || receipt["state"] != "exited" || result["cleanup_confirmed"] != true || receipt["exit_code"] != float64(0) {
		t.Fatal(row["state"], row["error"], receipt["state"], result["cleanup_confirmed"], row["progress"])
	}
	uploaded := receipt["stdin_transfer"].(object)
	if wire.commits != frames || wire.lines != wire.commits || receipt["stdin_size"] != float64(len(data)) || uploaded["sha256"] != source["sha256"] || receipt["stdout"] != text(source, "sha256")+"  -\n" {
		t.Fatal("missing verified serial input or receipt")
	}
	dst := child(child(uploaded, "transfer"), "destination")
	if dst["verified_bytes"] != float64(size) || dst["attempted_bytes"] != float64(size) || dst["bytes"] != float64(size) {
		t.Fatal("incomplete byte counts")
	}
	if _, err := os.Lstat(text(receipt, "stdin_path")); !os.IsNotExist(err) {
		t.Fatal("input remains")
	}
	if runs, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || string(runs) != "x" {
		t.Fatal("expected exactly one execution")
	}
}

// Keep the end marker but damage the board digest, or drop the third
// data acknowledgement entirely. Neither may start the consuming command.
func TestSerialTurnsUnverifiedStdin(t *testing.T) {
	for _, mode := range []string{"bad-hash", "lost-ack"} {
		t.Run(mode, func(t *testing.T) {
			f, w, dir := turnJob(t)
			args := f.serialArgs(t)
			args["command"] = "printf x >> ran"
			data := bytes.Repeat([]byte("x"), 1348)
			args["stdin_artifact"] = f.stageNamed(t, "titanx-case-script", data)["id"]
			var response []byte
			changed := false
			w.fromBoard = func(b []byte) []byte {
				if mode == "lost-ack" && w.packets == 3 {
					changed = true
					return nil
				}
				if mode == "bad-hash" && w.commits == 1 && !changed {
					response = append(response, b...)
					if i := bytes.Index(response, []byte("SD_SHA=")); i >= 0 && len(response) > i+7 {
						response[i+7] = 'z'
						changed = true
						return response
					}
					return nil
				}
				return b
			}
			row := w.task(t, f, args)
			result := child(row, "result")
			r := child(result, "serial_receipt")
			if !changed || w.lines != 1 || row["state"] != "failed" || row["outcome"] != "unknown" || r["state"] != "input-unconfirmed" || r["started_at"] != nil || r["exit_code"] != nil || result["cleanup_confirmed"] != false {
				t.Fatal("ambiguous input accepted", w.lines, row["state"], r["state"])
			}
			dst := child(child(child(row, "progress"), "transfer"), "destination")
			if dst["verified_bytes"] != float64(0) || dst["bytes"] != float64(0) {
				t.Fatal("unverified bytes counted")
			}
			if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
				t.Fatal("executed after bad receipt")
			}
			path := text(r, "stdin_path")
			if mode == "bad-hash" {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) || w.commits != 1 {
					t.Fatal("unconfirmed input was replayed or removed")
				}
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Lstat(path); !os.IsNotExist(err) || w.commits != 0 || w.packets != 3 {
				t.Fatal("committed unacknowledged input")
			}
		})
	}
}

func turnEndpoint(t *testing.T, peer testPort) (console, *turnWire) {
	t.Helper()
	f := apiStation(t, false)
	f.a.write.Lock()
	t.Cleanup(f.a.write.Unlock)
	f.a.newline = "\r"
	f.v.feed(t, "test@fixture# ")
	awaitBytes(t, f.a, "test@fixture# ")
	c := console{ctx: t.Context(), a: f.a, turns: true, guard: func(ctx context.Context) error { return ctx.Err() }}
	return c, &turnWire{tx: f.v, rx: peer}
}

func (w *turnWire) exchange(t *testing.T, fn func() error) error {
	t.Helper()
	out := make(chan error, 1)
	go func() { out <- fn() }()
	var err error
	w.pump(t, 20*time.Second, func() bool {
		select {
		case err = <-out:
			return true
		default:
			return false
		}
	})
	return err
}

func turnShell(t *testing.T, sh string) (testPort, string) {
	t.Helper()
	switch sh {
	case "dash":
		return interactiveShell(t, 80, false, "xterm-256color", "/bin/dash")
	case "dumb":
		return interactiveShell(t, 40, false, "dumb", "/bin/bash", "--noprofile", "--norc")
	case "busybox":
		bb, err := exec.LookPath("busybox")
		if err != nil {
			t.Skip("BusyBox unavailable")
		}
		return interactiveShell(t, 80, false, "xterm-256color", bb, "ash")
	case "nohash":
		peer, dir := inputShell(t, 80, true)
		for _, name := range []string{"dd", "stty"} {
			path, e := exec.LookPath(name)
			if e != nil {
				t.Fatal(e)
			}
			if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}
		}
		return peer, dir
	default:
		return inputShell(t, 80, false)
	}
}

func TestSerialTurnsShells(t *testing.T) {
	for _, sh := range []string{"bash", "dash", "busybox", "nohash", "dumb"} {
		t.Run(sh, func(t *testing.T) {
			t.Parallel()
			peer, _ := turnShell(t, sh)
			before, err := unix.IoctlGetTermios(peer.fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			c, w := turnEndpoint(t, peer)
			received := ""
			w.fromBoard = func(b []byte) []byte {
				received += string(b)
				return b
			}
			command := `printf %s 'input:中文 \ "data"'` + "\n# " + strings.Repeat("abc", 355)
			err = w.exchange(t, func() error {
				reply, e := c.run(command, 3*time.Second, false, nil, nil)
				if e == nil && reply != "input:中文 \\ \"data\"\n" {
					return errors.New("wrong shell output")
				}
				return e
			})
			if err != nil || w.commits != 1 || w.packets < 4 {
				t.Fatal(err, w.lines, w.packets, w.commits)
			}
			if strings.Contains(received, ":__SD_T_") != (sh == "nohash") {
				t.Fatal("unexpected digest negotiation")
			}
			for !strings.Contains(received, "fixture# ") {
				received += readInputPrompt(t, peer)
			}
			after, e := unix.IoctlGetTermios(peer.fd, unix.TCGETS)
			if e != nil || *before != *after {
				t.Fatal("terminal state leak", e)
			}
		})
	}
}

func TestSerialTurnsDeliveryStops(t *testing.T) {
	for _, mode := range []string{"bad-editor", "third-block", "ack-lost", "cancel", "stale-ack", "commit-damage", "exit-lost", "nohash-bad-part"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			shell := "bash"
			if mode == "nohash-bad-part" {
				shell = "nohash"
			}
			peer, dir := turnShell(t, shell)
			c, w := turnEndpoint(t, peer)
			ctx, cancel := context.WithCancel(c.ctx)
			defer cancel()
			input := c.inputLink(false)
			n := 0
			w.toBoard = func(b []byte) []byte {
				n += len(b)
				if mode == "bad-editor" && n == 14 {
					b[0] = '?'
				}
				return b
			}
			var old []byte
			w.packet = func(b []byte) []byte {
				switch mode {
				case "third-block", "nohash-bad-part":
					if w.packets == 3 {
						b[14] = 0xb6
					}
				case "cancel":
					if w.packets == 2 {
						cancel()
					}
				case "commit-damage":
					if w.commits == 1 {
						b[20] = '!'
					}
				}
				return b
			}
			w.fromBoard = func(b []byte) []byte {
				switch mode {
				case "ack-lost":
					if w.packets > 0 {
						return nil
					}
				case "exit-lost":
					if w.commits > 0 {
						return nil
					}
				case "stale-ack":
					if w.packets == 1 {
						old = append(old, b...)
					}
					if w.packets == 2 && len(old) > 0 {
						v := old
						old = nil
						return v
					}
				}
				return b
			}
			script := "printf x >> ran\n# " + strings.Repeat("abc", 400)
			e := w.exchange(t, func() error {
				_, e := input.Eval(ctx, script, 9*time.Second)
				return e
			})
			if e == nil {
				t.Fatal("damage accepted")
			}
			var fail *stationtask.QueueFailure
			switch mode {
			case "bad-editor":
				if n != 14 || w.lines != 0 {
					t.Fatal("typed past mismatch", n, w.lines)
				}
			case "third-block", "nohash-bad-part":
				if w.packets != 3 || !errors.As(e, &fail) || fail.Detail != stationtask.SerialInputMismatch {
					t.Fatal(w.packets, e)
				}
			case "ack-lost":
				if w.packets != 1 || !errors.As(e, &fail) || fail.Detail != stationtask.SerialInputCheckTimeout {
					t.Fatal(w.packets, e)
				}
			case "cancel", "stale-ack":
				if w.packets != 2 {
					t.Fatal(w.packets, e)
				}
			case "exit-lost", "commit-damage":
				if w.commits != 1 || !errors.As(e, &fail) || fail.Detail != stationtask.SerialInputFrameTimeout {
					t.Fatal(w.commits, e)
				}
			}
			if mode != "exit-lost" && mode != "commit-damage" && w.commits != 0 {
				t.Fatal("unverified commit")
			}
			runs, err := os.ReadFile(filepath.Join(dir, "ran"))
			if (mode == "exit-lost" && (err != nil || string(runs) != "x")) || (mode != "exit-lost" && !os.IsNotExist(err)) {
				t.Fatal("unexpected execution", err)
			}
			if _, err := input.Eval(t.Context(), "printf cleanup", time.Second); err == nil {
				t.Fatal("cleanup entered an unconfirmed receiver")
			}
			var b [1]byte
			if _, err := unix.Read(w.tx.fd, b[:]); err != unix.EAGAIN {
				t.Fatal("unexpected subsequent write", err)
			}
		})
	}
}

func TestSerialTurnsReceiverRecoversOnSilence(t *testing.T) {
	for _, sh := range []string{"bash", "dash", "busybox"} {
		t.Run(sh, func(t *testing.T) {
			t.Parallel()
			peer, dir := turnShell(t, sh)
			before, err := unix.IoctlGetTermios(peer.fd, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			c, w := turnEndpoint(t, peer)
			w.packet = func(b []byte) []byte {
				mode, e := unix.IoctlGetTermios(peer.fd, unix.TCGETS)
				if e != nil || mode.Lflag&(unix.ECHO|unix.ECHONL|unix.ICANON) != 0 || mode.Cc[unix.VMIN] != 0 || mode.Cc[unix.VTIME] != 80 {
					t.Fatal("not receiving silently with an autonomous timeout", e)
				}
				// Lose the tail in transit. No further host traffic is
				// available to restore the terminal.
				return b[:75]
			}
			var tail strings.Builder
			w.fromBoard = func(b []byte) []byte {
				if w.packets > 0 {
					tail.Write(b)
				}
				return b
			}
			link := c.transferLink()
			e := w.exchange(t, func() error {
				_, e := link.Eval(c.ctx, "printf done > ran", 10*time.Second)
				return e
			})
			if e == nil || w.packets != 1 || w.commits != 0 {
				t.Fatal(e, w.packets, w.commits)
			}
			w.pump(t, 7*time.Second, func() bool { return strings.Contains(tail.String(), "fixture# ") })
			after, e := unix.IoctlGetTermios(peer.fd, unix.TCGETS)
			if e != nil || *before != *after {
				t.Fatal("local timeout did not restore terminal", e)
			}
			if _, err := os.Lstat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
				t.Fatal("truncated input executed")
			}
			if _, err := link.Eval(c.ctx, "printf cleanup", time.Second); err == nil {
				t.Fatal("failed frame reused")
			}
			var b [1]byte
			if _, e := unix.Read(w.tx.fd, b[:]); e != unix.EAGAIN {
				t.Fatal("unrequested cleanup", e)
			}
		})
	}
}

func TestSerialTurnsFirstLineAndTag(t *testing.T) {
	nonce := randomID()
	line := stationshell.TurnReceiver(nonce, 1<<20, 25)
	if len(line)+1 > 512 || strings.ContainsAny(line, "\r\n") || len(stationshell.TurnTag(nonce)) != 32 || len(stationshell.TurnCommit(strings.Repeat("a", 64))) != stationshell.TurnData+2 {
		t.Fatal("receiver or packet exceeds terminal limit", len(line))
	}
	if turnReadbackSeconds(4096, 115200) != 4 || turnReadbackSeconds(8192, 9600) < 11 || turnReadbackSeconds(1<<20, 2400) != 21 {
		t.Fatal("readback budget does not fit the receiver timer")
	}
	for from, to := range map[byte]byte{'a': 0xb1, 'f': 0xe6, 'l': 0xb6, 'n': 0xb6} {
		if turnEcho(string(from), []byte{to}) {
			t.Fatal("damaged character accepted")
		}
	}
	for _, tc := range []struct {
		got string
		ok  bool
	}{
		{"f", true}, {"f \r", true}, {"f\r\r\n", true}, {"\r<def  \b\b", true}, {"\r\r<cdef  \b\b", true},
		{"\xb6", false}, {"ff", false}, {"f\n> ", false}, {"\r<xef  \b\b", false}, {"\r<def  \b", false}, {"\r<f  \b\b", false}, {"f\r\n\x1b[?2004h", false},
	} {
		if turnEcho("abcdef", []byte(tc.got)) != tc.ok {
			t.Fatalf("echo %q", tc.got)
		}
	}
}

func TestSerialTurnsTaskEvidence(t *testing.T) {
	for _, mode := range []string{"short", "damaged-input", "exit-lost"} {
		t.Run(mode, func(t *testing.T) {
			f, w, dir := turnJob(t)
			args := f.serialArgs(t)
			args["command"] = "printf x >> ran;printf proof"
			args["titanx"] = object{"job_id": "fixture", "command_id": "probe", "round": 1}
			if mode == "damaged-input" {
				args["stdin_artifact"] = f.stageNamed(t, "titanx-case-script", bytes.Repeat([]byte("x"), 1348))["id"]
				w.packet = func(b []byte) []byte {
					if w.packets == 3 {
						b[14] = 0xb6
					}
					return b
				}
			}
			if mode == "exit-lost" {
				w.fromBoard = func(b []byte) []byte {
					if w.commits != 0 {
						return nil
					}
					return b
				}
			}
			row := w.task(t, f, args)
			result := child(row, "result")
			r := child(result, "serial_receipt")
			if child(r, "titanx")["command_id"] != "probe" || row["request_id"] != args["request_id"] {
				t.Fatal("lost original task linkage")
			}
			ran, err := os.ReadFile(filepath.Join(dir, "ran"))
			if mode == "short" {
				if row["state"] != "completed" || result["cleanup_confirmed"] != true || r["stdout"] != "proof" || r["exit_code"] != float64(0) || w.commits != 1 || string(ran) != "x" {
					t.Fatal("short command", row["state"], row["error"], r["state"])
				}
				return
			}
			if row["state"] != "failed" || row["outcome"] != "unknown" || r["exit_code"] != nil || result["cleanup_confirmed"] != false {
				t.Fatal(row["state"], row["error"], row["outcome"], r["state"])
			}
			scope := object{"scope": "board", "client_id": args["client_id"], "serial": args["serial"], "connection_id": args["connection_id"], "execution_lease": args["execution_lease"]}
			f.call(t, "input-release", scope, 423)
			args["request_id"] = randomID()
			f.call(t, "task-start", args, 423)
			f.expect(t, "")
			if mode == "damaged-input" {
				if r["state"] != "input-unconfirmed" || r["started_at"] != nil || w.packets != 3 || w.commits != 0 || !os.IsNotExist(err) {
					t.Fatal("damaged input reached command", r["state"], row["error"], w.packets)
				}
			} else if r["state"] != "unconfirmed" || r["wait_rx_bytes"] != float64(0) || w.commits != 1 || string(ran) != "x" {
				t.Fatal("lost exit incorrectly counted", r["state"], r["wait_rx_bytes"])
			}
		})
	}
}

func TestSerialTurnsMaintenance(t *testing.T) {
	for _, mode := range []string{"geometry", "health", "usage"} {
		t.Run(mode, func(t *testing.T) {
			f, w, _ := turnJob(t)
			w.toBoard = nil
			a := f.a
			a.newline = "\r"
			v := view{a, a.board}
			f.v.feed(t, "test@fixture# ")
			awaitBytes(t, a, "test@fixture# ")
			r := request{ctx: t.Context(), actor: "web", owner: true, client: "browser", data: object{"serial": v.serial(), "connection_id": a.id, "sid": "serial", "observed_off": json.Number(strconv.FormatInt(a.stream.cursor(), 10)), "rows": json.Number("31"), "cols": json.Number("123")}}
			switch mode {
			case "health":
				e := w.exchange(t, func() error { f.s.checkSerialHealth(v); return nil })
				if e != nil || a.serialHealth()["status"] != "ok" || w.lines != 1 || w.commits != 0 {
					t.Fatal("health check", e, a.serialHealth()["status"])
				}
			case "geometry":
				r.path = "session-resize"
				e := w.exchange(t, func() error {
					m, e := f.s.control(r, v)
					if e == nil && m["pending"] != true {
						return errors.New("setup did not run")
					}
					return e
				})
				if e != nil || w.lines != 1 {
					t.Fatal("geometry", e, w.lines)
				}
				size, err := unix.IoctlGetWinsize(w.rx.fd, unix.TIOCGWINSZ)
				if err != nil || size.Row != 31 || size.Col != 123 {
					t.Fatal("wrong console geometry", err)
				}
			case "usage":
				j := &job{ctx: t.Context(), s: f.s, target: v, kind: "board-usage", r: r}
				e := w.exchange(t, func() error {
					reply, err := j.idleCommand("printf sample", nil)
					if err == nil && strings.TrimSpace(reply) != "sample" {
						return errors.New("no sample")
					}
					return err
				})
				if e != nil || w.commits != 1 {
					t.Fatal("idle sample", e)
				}
			}
			f.expect(t, "")
		})
	}
}

func TestSerialTurnsLogin(t *testing.T) {
	for _, mode := range []string{"normal", "continuation", "loss-of-grant", "wrong-echo"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			f.a.write.Lock()
			defer f.a.write.Unlock()
			f.a.newline = "\r"
			prompt := "fixture login: "
			if mode == "continuation" {
				prompt = "\r\n\x1b[?2004h> "
			}
			f.v.feed(t, prompt)
			awaitBytes(t, f.a, prompt)
			deny := errors.New("grant revoked")
			calls := 0
			c := console{a: f.a, turns: true, ctx: t.Context(), guard: func(ctx context.Context) error {
				calls++
				if mode == "loss-of-grant" && calls > 3 {
					return deny
				}
				return ctx.Err()
			}, settings: consoleSettings{login: func(context.Context) (credentials, error) {
				return credentials{user: "test", password: "demo-pass"}, nil
			}}}
			done := make(chan error, 1)
			go func() { done <- c.ensure() }()
			if mode != "continuation" {
				for i, want := range "test" {
					if mode == "loss-of-grant" && i == 2 {
						break
					}
					ch := f.readWire(t, "", string(want))
					if len(ch) != 1 {
						t.Fatal("login overlap")
					}
					if mode == "wrong-echo" {
						f.v.feed(t, "?")
						break
					}
					f.v.feed(t, ch)
				}
			}
			if mode == "normal" {
				if f.readWire(t, "", "\r") != "\r" {
					t.Fatal("login terminator")
				}
				f.v.feed(t, "\r\nPassword: ")
				if f.readWire(t, "", "\r") != "demo-pass\r" {
					t.Fatal("password delivery")
				}
				f.v.feed(t, "\r\nfixture# ")
			}
			select {
			case err := <-done:
				if (err == nil) != (mode == "normal") || mode == "loss-of-grant" && !errors.Is(err, deny) {
					t.Fatal("unexpected login outcome", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("login did not stop")
			}
			f.expect(t, "")
		})
	}
}

func TestSerialTurnsAfterTruncatedSetup(t *testing.T) {
	peer, _ := inputShell(t, 80, false)
	c, w := turnEndpoint(t, peer)
	// A private maintenance command has no task to hold the connection.
	// Damage its first echo. A second caller must not "wake" the editor
	// with Enter, even if the fragment happens to end in '$'.
	w.fromBoard = func(b []byte) []byte { return []byte("$") }
	if e := w.exchange(t, func() error {
		_, err := c.typeSetup(stationshell.HealthLine(randomID()), "\r")
		return err
	}); e == nil || w.lines != 0 {
		t.Fatal("unexpected submit", e, w.lines)
	}
	tail := "test@fixture# $"
	for _, more := range []string{"", "\r\n> "} {
		if more != "" {
			w.tx.feed(t, more)
			tail += more
			awaitBytes(t, c.a, tail)
		}
		if c.ensure() == nil {
			t.Fatal("pending line treated as a shell")
		}
		var b [1]byte
		if _, err := unix.Read(w.tx.fd, b[:]); err != unix.EAGAIN {
			t.Fatal("unexpected newline after damaged setup")
		}
	}
	// An operator's independent recovery produces a fresh prompt.
	w.tx.feed(t, "^C\r\ntest@fixture# ")
	awaitBytes(t, c.a, tail+"^C\r\ntest@fixture# ")
	if err := c.ensure(); err != nil || c.a.turnPending != nil {
		t.Fatal("fresh prompt ignored", err)
	}
}

func TestSerialTurnsSetupAtRightMargin(t *testing.T) {
	peer, _ := inputShell(t, 40, false)
	c, w := turnEndpoint(t, peer)
	line := " (" + strings.Repeat(" ", 40-len("test@fixture# ")-4) + ":)"
	var sent strings.Builder
	w.toBoard = func(b []byte) []byte {
		sent.Write(b)
		return b
	}
	err := w.exchange(t, func() error {
		at, err := c.typeSetup(line, "\r")
		if err != nil {
			return err
		}
		_, err = c.wait(at, time.Second, promptTail)
		return err
	})
	if err != nil || sent.String() != line+" \r" {
		t.Fatal("unchecked margin wrap", err, sent.Len())
	}
}

func TestSerialTurnsBoardSelection(t *testing.T) {
	for _, tc := range []struct {
		model string
		want  bool
	}{
		{"spacemit k1-x MUSE-Pi-Pro board", true}, {"Spacemit K1 board", true},
		{"SpacemiT K3 Pico-ITX", false}, {"SpacemiT K3 CoM260 IFX", false},
		{"spacemit k3 board", false}, {"other K1", false}, {"", false},
	} {
		meta := object{"model": tc.model}
		a := &attachment{}
		a.metadata.Store(&meta)
		if serialTurns(view{b: &board{info: meta}}) != tc.want || serialTurns(view{a: a}) != tc.want {
			t.Fatal("wrong transport for", tc.model)
		}
	}
}

func TestSerialTurnsUnknownIdentity(t *testing.T) {
	f := pendingStation(t)
	peer, _ := inputShell(t, 80, false)
	f.a.newline = "\r"
	f.v.feed(t, "\x1b[?2004htest@fixture# ")
	awaitBytes(t, f.a, "\x1b[?2004htest@fixture# ")
	// The prompt can select delivery on first contact, never an identity.
	// Corrupt the probe before execution, without running any real probe.
	w := turnWire{tx: f.v, rx: peer, packet: func(b []byte) []byte {
		b[14] = 0xb6
		return b
	}}
	row := w.task(t, f, f.identifyParams())
	if w.lines != 1 || w.packets != 1 || w.commits != 0 || row["state"] != "failed" || f.a.board != nil {
		t.Fatal("incorrect pending identification", row["state"], row["error"])
	}
}

func TestSerialTurnsPrematureCommit(t *testing.T) {
	for _, sh := range []string{"bash", "nohash"} {
		t.Run(sh, func(t *testing.T) {
			t.Parallel()
			peer, dir := turnShell(t, sh)
			c, w := turnEndpoint(t, peer)
			ctx, cancel := context.WithCancel(c.ctx)
			defer cancel()
			c.ctx = ctx
			nonce := randomID()
			var digest string
			w.packet = func(b []byte) []byte {
				if w.packets == 1 {
					sum := sha256.Sum256(b[2:])
					digest = hex.EncodeToString(sum[:])
					if sh == "nohash" {
						digest = strings.Repeat(stationshell.TurnTag(nonce), 2)
					}
				}
				if w.packets == 2 {
					// A valid commit for the actual prefix must still be
					// rejected until the announced size has been received.
					return []byte(stationshell.TurnCommit(digest))
				}
				return b
			}
			var tail strings.Builder
			w.fromBoard = func(b []byte) []byte {
				if w.packets == 2 {
					tail.Write(b)
					if strings.Contains(tail.String(), "fixture# ") {
						cancel()
					}
				}
				return b
			}
			script := "printf x > ran\n# " + strings.Repeat("x", 600)
			err := w.exchange(t, func() error {
				_, err := c.sendTurns(script, nonce, nil)
				return err
			})
			if !errors.Is(err, context.Canceled) || w.packets != 2 || w.commits != 0 {
				t.Fatal("receiver did not stop on a premature commit", err, w.packets)
			}
			if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
				t.Fatal("prefix executed")
			}
		})
	}
}

func TestSerialTurnsCheckBeforeCommit(t *testing.T) {
	for _, mode := range []string{"revoked", "new-output", "refused", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			peer, dir := inputShell(t, 80, false)
			c, w := turnEndpoint(t, peer)
			ctx, cancel := context.WithCancel(c.ctx)
			defer cancel()
			c.ctx = ctx
			denied := errors.New("writer no longer authorized")
			checked := false
			c.guard = func(ctx context.Context) error {
				if checked && mode == "revoked" {
					return denied
				}
				return ctx.Err()
			}
			before := func() error {
				checked = true
				switch mode {
				case "new-output":
					c.a.stream.append([]byte("unrelated input\r\n"))
				case "refused":
					return denied
				case "cancelled":
					cancel()
				}
				return nil
			}
			err := w.exchange(t, func() error {
				_, err := c.run("printf x > ran", time.Second, false, before, nil)
				return err
			})
			if !checked || err == nil || w.commits != 0 || (mode == "revoked" || mode == "refused") && !errors.Is(err, denied) {
				t.Fatal("committed on stale authorization or cursor", err, w.commits)
			}
			if _, err := os.Stat(filepath.Join(dir, "ran")); !os.IsNotExist(err) {
				t.Fatal("command executed")
			}
		})
	}
}
