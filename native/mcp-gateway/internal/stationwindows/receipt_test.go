//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStationStopReceipt(t *testing.T) {
	for _, state := range []string{"stop-failed", "stopped", "replaced"} {
		t.Run(state, func(t *testing.T) {
			base := t.TempDir()
			run := random(16)
			if err := write(base, receipt, record{"run_id": run, "backend_pid": 42, "state": "running"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- Stop(ctx, base) }()
			var id string
			for id == "" {
				select {
				case err := <-done:
					t.Fatal("stop returned before receiving a reply", err)
				case <-time.After(10 * time.Millisecond):
					id, _ = read(base, shutdown)["id"].(string)
				}
			}
			if !validID(id) || read(base, shutdown)["run_id"] != run {
				t.Fatal("invalid shutdown request")
			}
			// Neither a partial write nor an earlier failure in this run
			// confirms the current request. Keep the same request in flight.
			if err := os.WriteFile(filepath.Join(base, receipt), []byte(`{"state":"stop-failed",`), 0600); err != nil {
				t.Fatal(err)
			}
			if read(base, receipt) != nil {
				t.Fatal("accepted incomplete receipt")
			}
			reply := record{"run_id": run, "state": "stop-failed", "shutdown_result": "accepted", "shutdown_id": random(16)}
			if err := write(base, receipt, reply); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatal("accepted unrelated failure", err)
			case <-time.After(200 * time.Millisecond):
			}
			reply["shutdown_id"] = id
			if state == "replaced" {
				reply["run_id"] = random(16)
			} else {
				reply["state"] = state
			}
			if err := write(base, receipt, reply); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if ctx.Err() != nil || read(base, shutdown)["id"] != id {
				t.Fatal("timed out or resubmitted shutdown")
			}
			switch state {
			case "stop-failed":
				if !errors.Is(err, errStopFailed) {
					t.Fatal("did not report matching failure", err)
				}
			case "stopped":
				if err != nil {
					t.Fatal(err)
				}
			case "replaced":
				if err == nil || errors.Is(err, errStopFailed) {
					t.Fatal("accepted reply from another supervisor", err)
				}
			}
		})
	}
}

func TestTrayTracksCurrentWebAndRejectsReplacement(t *testing.T) {
	b := fixture(t)
	base := t.TempDir()
	j, err := b.Begin(base, os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		state, bind string
		port        int
		want        string
	}{
		{"running", "127.0.0.1", 8898, "http://127.0.0.1:8898/"},
		{"running", "0.0.0.0", 9900, "http://127.0.0.1:9900/"},
		{"running", "::", 4444, "http://[::1]:4444/"},
		{"running", "192.0.2.1", 8898, ""},
		{"web-exited", "0.0.0.0", 9900, ""},
		{"backend-restarting", "127.0.0.1", 8898, ""},
		{"stopping", "127.0.0.1", 8898, ""},
	} {
		if err := j.Publish(record{"state": tc.state, "bind": tc.bind, "web_port": tc.port, "web_pid": 13}); err != nil {
			t.Fatal(err)
		}
		state, current := b.Status(base)
		if got := current.BrowserURL(false); state != tc.state || got != tc.want {
			t.Fatalf("%+v gave %q, %q", tc, state, got)
		}
	}
	if err := j.Publish(record{"state": "running", "backend_pid": 42, "run_id": random(16)}); err != nil {
		t.Fatal(err)
	}
	if state, current := b.Status(base); state != "" || current != (Ready{}) {
		t.Fatalf("replaced station visible %q %+v", state, current)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := b.Stop(ctx, base); err == nil || ctx.Err() != nil || read(base, shutdown) != nil {
		t.Fatal("stale tray confirmation submitted", err)
	}
}

func TestTrayStopRequiresSupervisorLease(t *testing.T) {
	base := t.TempDir()
	b := fixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	s := Supervisor{Base: base, Start: func(_ context.Context, role string) (Child, error) {
		return &stubChild{ReadyInfo: Ready{PID: 42, Bind: b.Bind, Port: b.Port}, closed: func() {}}, nil
	}}
	busy := true
	s.Lease = func(context.Context) (io.Closer, error) {
		if busy {
			busy = false
			return nil, errors.New("busy")
		}
		return io.NopCloser(strings.NewReader("")), nil
	}
	ready, done := make(chan struct{}), make(chan error, 1)
	s.Started = func(Ready) { close(ready) }
	go func() { done <- b.Supervise(ctx, s) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := b.Stop(ctx, base); err == nil || err.Error() != shutdownDenied {
		t.Fatal("missing refusal", err)
	}
	if state, _ := b.Status(base); state != "running" {
		t.Fatal("busy station stopped")
	}
	if err := b.Stop(ctx, base); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if state, _ := b.Status(base); state != "stopped" {
		t.Fatal("station exit unconfirmed")
	}
}
