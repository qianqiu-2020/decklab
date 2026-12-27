//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationweb"
	"golang.org/x/sys/unix"
)

// The test owns the master returned by virtualPort. Use a separate pollable
// descriptor for the relay so closing it unblocks both directions on teardown.
func browserMaster(t *testing.T, port testPort) *os.File {
	t.Helper()
	fd, err := unix.FcntlInt(uintptr(port.fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), port.port.Device)
	t.Cleanup(func() { f.Close() })
	return f
}

type browserPTY struct {
	master, input *os.File
	fd            int
}

func (p *browserPTY) Receive() ([]byte, error) {
	b := make([]byte, 65536)
	n, err := p.master.Read(b)
	return b[:n], err
}

func (p *browserPTY) Send(data []byte) error {
	_, err := io.MultiWriter(p.master, p.input).Write(data)
	return err
}

func (p *browserPTY) Resize(rows, cols int) error {
	return unix.IoctlSetWinsize(p.fd, unix.TIOCSWINSZ, &unix.Winsize{Row: uint16(rows), Col: uint16(cols)})
}

func (p *browserPTY) Close() error { return p.master.Close() }

func browserShell(t *testing.T, dir, name string, rows, cols int) *browserPTY {
	t.Helper()
	v := virtualPort(t, t.TempDir(), name)
	input, err := os.OpenFile(filepath.Join(dir, "input-"+name+".bin"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { input.Close() })
	p := &browserPTY{browserMaster(t, v), input, v.fd}
	if err = p.Resize(rows, cols); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(v.port.Device, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	cmd := exec.Command("/bin/bash", "--noprofile", "--norc", "-i")
	cmd.Dir = dir
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir, "TERM=xterm-256color", "LANG=C.UTF-8", "PATH=/usr/bin:/bin", "PS1=root@fixture:~# ", "HISTFILE=/dev/null"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return p
}

// TestSharedTerminalBrowser is started only by tools/shared_terminal_smoke.js.
// Attach exactly one synthetic UART. No device scan, SSH client or network
// connection to an external host is needed to run the two real Vim sessions.
func TestSharedTerminalBrowser(t *testing.T) {
	if os.Getenv("DECKLAB_SHARED_TERMINAL_BROWSER") != "1" || flag.Lookup("test.run").Value.String() != "^TestSharedTerminalBrowser$" {
		t.Skip("requires the Chromium driver")
	}
	base, dir := t.TempDir(), t.TempDir()
	opts := Options{
		simulated: true, Base: base, Directory: t.TempDir(),
		Settings:       stationsettings.NewDemo(base),
		TerminalWorker: os.Getenv("DECKLAB_TEST_TERMINAL_WORKER"),
	}
	if err := opts.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(opts.TerminalWorker) {
		t.Fatal("missing native terminal worker")
	}
	var sample strings.Builder
	for n := range 80 {
		fmt.Fprintf(&sample, "sample line %03d 中文\n", n)
	}
	if err := os.WriteFile(filepath.Join(dir, "sample.txt"), []byte(sample.String()), 0600); err != nil {
		t.Fatal(err)
	}

	port := virtualPort(t, opts.Directory, "fixture-port")
	prepareStation(t, opts, port)
	s := newTestStation(t, opts)
	if err := s.attach(t.Context(), port.port, nil, observedCallout{}, portArrival{}); err != nil {
		t.Fatal(err)
	}
	a := s.ports[port.port.Key]
	if a == nil || a.board == nil {
		t.Fatal("missing fixture attachment")
	}

	// Keep the raw UART separate from the shell's controlling tty. Input
	// receipts are written only after bytes reached the corresponding PTY.
	uart := browserMaster(t, port)
	serial := browserShell(t, dir, "serial", 24, 80)
	var bridge sync.WaitGroup
	bridge.Go(func() { _, _ = io.Copy(uart, serial.master) })
	bridge.Go(func() { _, _ = io.Copy(io.MultiWriter(serial.master, serial.input), uart) })
	t.Cleanup(func() {
		uart.Close()
		serial.Close()
		bridge.Wait()
	})

	ssh := browserShell(t, dir, "ssh", 32, 120)
	h := &shell{s: s, v: view{a, a.board}, kind: "ssh", address: "192.0.2.1", actor: "web", title: "fixture", persistent: true, wire: ssh}
	if err := h.attach(t.Context(), "fixture"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for a.screen.Metadata()["managed"] != true || h.parser.Metadata()["managed"] != true {
		if time.Now().After(deadline) {
			t.Fatal("native terminal worker did not render both shells")
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Only the disposable browser profile receives this session. Restrict
	// mutations to the terminal routes exercised by the smoke test.
	secret := randomID()
	token, err := s.grants.OpenAdmin(t.Context(), secret)
	if err != nil {
		t.Fatal(err)
	}
	link, stop := stationweb.DemoLink(t.Context(), s)
	t.Cleanup(stop)
	web, err := stationweb.New(stationweb.Config{
		Backend: link, Store: s.grants, Settings: opts.Settings,
		Password: secret, RequireLogin: true,
		StaticRoot: os.Getenv("DECKLAB_SHARED_TERMINAL_ROOT"), Version: "fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			switch r.URL.Path {
			case "/api/input-claim", "/api/input-release", "/api/input-renew", "/api/send",
				"/api/session-takeover", "/api/session-release", "/api/session-send", "/api/session-resize":
			default:
				http.NotFound(w, r)
				return
			}
		}
		web.ServeDemo(w, r)
	}))
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	if err = json.NewEncoder(os.Stdout).Encode(object{"url": server.URL, "session": token, "geometry_file": filepath.Join(dir, "vim-geometry.txt")}); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}
