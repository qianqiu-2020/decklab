//go:build decklab_registry_slice

package stationwindows

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(t *testing.T) Bootstrap {
	t.Helper()
	b, e := NewRun("127.0.0.1", 8898, 37001, 37002)
	if e != nil {
		t.Fatal(e)
	}
	return b
}

func TestWindowsServicePipe(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_STATION_PIPE") == "1" {
		r := bufio.NewReader(os.Stdin)
		if _, e := ReadBootstrap(r, "web"); e != nil {
			os.Exit(2)
		}
		if json.NewEncoder(os.Stdout).Encode(Ready{PID: os.Getpid()}) != nil {
			os.Exit(3)
		}
		if _, e := r.ReadByte(); e != io.EOF {
			os.Exit(4)
		}
		os.Exit(0)
	}
	b := fixture(t)
	for _, role := range []string{"web", "agent", "backend"} {
		raw, e := json.Marshal(b.For(role))
		if e != nil {
			t.Fatal(e)
		}
		if _, e = ReadBootstrap(bufio.NewReader(bytes.NewReader(append(raw, '\n'))), role); e != nil {
			t.Fatal(role, e)
		}
		if role != "backend" && bytes.Contains(raw, []byte(b.Lease)) {
			t.Fatal("leaked lease")
		}
		if role == "web" && (len(b.For(role).Backend.Key) != 0 || len(b.For(role).Agent.Key) != 0) {
			t.Fatal("private keys in Web")
		}
	}
	t.Setenv("DECKLAB_TEST_STATION_PIPE", "1")
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsServicePipe$")
	p, e := b.start(t.Context(), "web", cmd)
	if e != nil {
		t.Fatal(e)
	}
	if e = p.Close(); e != nil {
		t.Fatal(e)
	}
}

type stubChild struct {
	ReadyInfo Ready
	role      string
	closed    func()
	exit      atomic.Int32
}

func (p *stubChild) Ready() Ready      { return p.ReadyInfo }
func (p *stubChild) Close() error      { p.closed(); return nil }
func (p *stubChild) Exit() (int, bool) { n := p.exit.Load(); return int(n), n != 0 }

func TestWindowsSupervisor(t *testing.T) {
	b := fixture(t)
	base := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	if e := write(base, shutdown, record{"run_id": random(16), "id": random(16)}); e != nil {
		t.Fatal(e)
	}
	// Even a matching legacy request must never replace the packaged Web process.
	if e := write(base, "station-web-reload.json", record{"run_id": b.RunID, "id": random(16), "selection": true}); e != nil {
		t.Fatal(e)
	}
	var mu sync.Mutex
	var closed []string
	var count int
	var first, firstWeb *stubChild
	var held atomic.Bool
	ready := make(chan struct{})
	config := Supervisor{Base: base, Started: func(Ready) { close(ready) },
		Lease: func(context.Context) (io.Closer, error) {
			if !held.Swap(true) {
				return nil, errors.New("busy")
			}
			return io.NopCloser(strings.NewReader("")), nil
		},
		Start: func(ctx context.Context, role string) (Child, error) {
			count++
			p := &stubChild{ReadyInfo: Ready{PID: count, Bind: b.Bind, Port: b.Port}, role: role, closed: func() {
				mu.Lock()
				defer mu.Unlock()
				closed = append(closed, role)
			}}
			if count == 1 {
				first = p
			} else if count == 3 {
				firstWeb = p
			}
			return p, nil
		},
	}
	result := make(chan error, 1)
	go func() { result <- b.Supervise(ctx, config) }()
	select {
	case <-ready:
	case e := <-result:
		t.Fatal(e)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	raw, _ := os.ReadFile(filepath.Join(base, receipt))
	for _, secret := range []string{b.Lease, b.Backend.Token, b.Agent.Token} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("secret written to process journal")
		}
	}
	if e := Stop(ctx, base); e == nil || !held.Load() {
		t.Fatal("missing denial")
	}
	// A settings restart replaces only the local Web process.
	firstWeb.exit.Store(Restart)
	for read(base, receipt)["web_pid"] != json.Number("4") {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	if m := read(base, receipt); m["backend_pid"] != json.Number("1") || m["agent_pid"] != json.Number("2") || m["reload_id"] != nil {
		t.Fatal("settings restart replaced another worker", m)
	}
	first.exit.Store(Restart)
	for read(base, receipt)["backend_pid"] != json.Number("5") {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
	if e := Stop(ctx, base); e != nil {
		t.Fatal(e)
	}
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	if e := Stop(ctx, base); e != nil {
		t.Fatal("stop not idempotent", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(closed, []string{"web", "backend", "web", "agent", "backend"}) {
		t.Fatal(closed)
	}
}

func TestWindowsChildBoundaries(t *testing.T) {
	base := t.TempDir()
	b := fixture(t)
	j, e := b.Begin(base, 42)
	if e != nil {
		t.Fatal(e)
	}
	if b.ConfirmParent(base, 43) || !b.ConfirmParent(base, 42) {
		t.Fatal("parent identity")
	}
	if e = j.Publish(record{"state": "stopping"}); e != nil {
		t.Fatal(e)
	}
	if b.ConfirmParent(base, 42) {
		t.Fatal("child accepted during stop")
	}
	if b.For("updater").RunID != "" {
		t.Fatal("unexpected station child")
	}
}

func TestWindowsRelocate(t *testing.T) {
	b := fixture(t)
	base := t.TempDir()
	var opened, closed int
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	e := b.Supervise(ctx, Supervisor{Base: base, Relocate: func() bool { return true }, Start: func(_ context.Context, role string) (Child, error) {
		opened++
		p := &stubChild{ReadyInfo: Ready{PID: opened}, closed: func() { closed++ }}
		if role == "backend" {
			p.exit.Store(Restart)
		}
		return p, nil
	}})
	if e != nil || ctx.Err() != nil || opened != 3 || closed != 3 || read(base, receipt)["state"] != "stopped" {
		t.Fatal(opened, closed, e)
	}
}
