//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"golang.org/x/sys/unix"
)

// An interactive terminal is different from sh -c. Readline wraps, emits
// bracketed-paste escapes and can leave an unfinished quote at PS2.
func inputShell(t *testing.T, width uint16, portable bool) (testPort, string) {
	t.Helper()
	return interactiveShell(t, width, portable, "xterm-256color", "/bin/bash", "--noprofile", "--norc")
}

func interactiveShell(t *testing.T, width uint16, portable bool, term, shell string, args ...string) (testPort, string) {
	t.Helper()
	dir := t.TempDir()
	peer := virtualPort(t, dir, "shell")
	tty, e := os.OpenFile(peer.port.Device, os.O_RDWR|unix.O_NOCTTY, 0)
	if e != nil {
		t.Fatal(e)
	}
	defer tty.Close()
	if err := unix.IoctlSetWinsize(int(tty.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: 24, Col: width}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), shell, append(args, "-i")...)
	cmd.Dir = dir
	path := "/usr/bin:/bin"
	if portable {
		path = dir
	}
	cmd.Env = []string{"HOME=" + dir, "TERM=" + term, "PS1=test@fixture# ", "PS2=cont> ", "HISTFILE=/dev/null", "LANG=C.UTF-8", "PATH=" + path}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	readInputPrompt(t, peer)
	return peer, dir
}

func readInputPrompt(t *testing.T, p testPort) string {
	t.Helper()
	var b strings.Builder
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		var buf [4096]byte
		n, e := unix.Read(p.fd, buf[:])
		if e == unix.EAGAIN || e == unix.EINTR {
			time.Sleep(time.Millisecond)
			continue
		}
		if e != nil || n <= 0 {
			t.Fatal("shell disconnected", e)
		}
		b.Write(buf[:n])
		if strings.HasSuffix(strings.TrimSuffix(b.String(), "\x1b[6n"), "fixture# ") || strings.HasSuffix(b.String(), "cont> ") {
			return b.String()
		}
	}
	t.Fatal("no interactive shell prompt", b.Len())
	return ""
}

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
				if len(b) > 0 {
					w.lastRX = w.tx.feed(t, string(b))
				}
				continue
			}
			received := time.Now()
			if w.toBoard != nil {
				b = w.toBoard(b)
			}
			if len(b) == 0 {
				continue
			}
			if len(w.line) > 0 || b[0] == '#' && w.lines > w.commits {
				if gap := received.Sub(w.lastRX); len(w.line) == 0 && gap < 30*time.Millisecond {
					t.Fatalf("insufficient turnaround: %s", gap)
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
