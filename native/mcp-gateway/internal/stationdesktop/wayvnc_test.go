package stationdesktop

import (
	"context"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
)

// A one-pixel RFB peer on the worker's inherited pipes. No SSH server,
// desktop session, listening socket or user credentials are involved.
type wayVNCPeer struct {
	mode          string
	started       chan context.Context
	closed        atomic.Int32
	events        [][2]byte
	cancelOpening context.CancelFunc
	eof           bool
}

func (p *wayVNCPeer) Engine() string { return "native-ssh-exec" }
func (p *wayVNCPeer) Close() error   { p.closed.Add(1); return nil }
func (p *wayVNCPeer) Run(ctx context.Context, command string, in io.Reader, out, _ io.Writer) (int, error) {
	p.started <- ctx
	if !strings.HasPrefix(command, guard(wayVNCBoard())) || !strings.Contains(command, "serve_lxqt()") {
		return -1, stationadb.ErrDispatch
	}
	if p.cancelOpening != nil {
		p.cancelOpening()
		<-ctx.Done()
		return -1, ctx.Err()
	}
	// RFB 3.8, no authentication inside the private pipe, 1 x 1.
	hello := append([]byte("RFB 003.008\n"), 1, 1, 0, 0, 0, 0)
	header := make([]byte, 24)
	header[1], header[3] = 1, 1
	if _, err := out.Write(append(hello, header...)); err != nil {
		return -1, err
	}
	if _, err := io.CopyN(io.Discard, in, 12+1+1+40); err != nil {
		return -1, err
	}
	for {
		var event [2]byte
		_, err := io.ReadFull(in, event[:])
		if err == io.EOF && ctx.Err() == nil {
			p.eof = true
			if p.mode == "lost-exit" {
				return -1, stationadb.ErrDispatch
			}
			if p.mode == "stalled-exit" {
				<-ctx.Done()
				return -1, ctx.Err()
			}
			return 0, nil
		}
		if err != nil || ctx.Err() != nil {
			return -1, stationadb.ErrDispatch
		}
		size := map[byte]int64{3: 8, 4: 6, 5: 4}[event[0]]
		if size == 0 {
			return -1, stationadb.ErrDispatch
		}
		if _, err = io.CopyN(io.Discard, in, size); err != nil {
			return -1, err
		}
		if event[0] == 3 {
			if event[1] == 0 {
				if _, err := out.Write([]byte{0, 0, 0, 1, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0}); err != nil {
					return -1, err
				}
			}
			continue
		}
		p.events = append(p.events, event)
		if p.mode == "lost" {
			return -1, stationadb.ErrDispatch
		}
	}
}

func wayVNCBoard() stationadb.Device {
	return stationadb.Device{Serial: "DEMO", BootID: "12345678-0000-0000-0000-000000000001"}
}

func TestWayVNCCancelledBeforeOpen(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := &wayVNCPeer{started: make(chan context.Context, 1)}
	w, _, err := OpenWayVNC(t.Context(), ctx, "", Object{"provider": "vnc"}, wayVNCBoard(), p)
	if err == nil || w != nil || p.closed.Load() != 1 || len(p.started) != 0 {
		t.Fatal("cancelled session opened or leaked its SSH channel")
	}
}

func TestWayVNCShutdown(t *testing.T) {
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	for _, mode := range []string{"takeover", "close", "reopen", "cancel-opening", "lost", "lost-exit", "stalled-exit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			lifetime, revoke := context.WithCancel(t.Context())
			defer revoke()
			p := &wayVNCPeer{mode: mode, started: make(chan context.Context, 1)}
			if mode == "cancel-opening" {
				p.cancelOpening = revoke
			}
			w, _, err := OpenWayVNC(ctx, lifetime, path, Object{"provider": "vnc"}, wayVNCBoard(), p)
			if mode == "cancel-opening" {
				if err == nil || w != nil || ctx.Err() != nil || p.closed.Load() != 1 || len(p.started) != 1 {
					t.Fatal("opening not interrupted or SSH not closed")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer w.Close()
			run := <-p.started
			call := func(command Object) Object {
				t.Helper()
				result, err := w.Call(ctx, command)
				if err != nil {
					t.Fatal(command["action"], err)
				}
				return result
			}
			call(Object{"action": "start_live"})
			if mode == "reopen" {
				if call(Object{"action": "stop_live"})["release_confirmed"] != true || p.closed.Load() != 0 {
					t.Fatal("hiding the live view discarded the active session")
				}
				call(Object{"action": "start_live"})
			}
			down := Object{"action": "live_input", "input": Object{"type": "key", "keysym": 0xffe1, "down": true}}
			if mode == "lost" {
				_, _ = w.Call(ctx, down)
				select {
				case <-w.Done():
				case <-ctx.Done():
					t.Fatal("worker retained a failed SSH connection")
				}
				if result, err := w.Call(ctx, Object{"action": "release_all"}); !errors.Is(err, ErrWorker) || result["release_confirmed"] == true || p.closed.Load() != 1 || !slices.Equal(p.events, [][2]byte{{4, 1}}) {
					t.Fatal("unconfirmed input replayed or release incorrectly acknowledged")
				}
				return
			}
			call(down)
			call(Object{"action": "live_input", "input": Object{"type": "pointer", "x": 0, "y": 0, "buttons": 1}})
			// Session.close and takeover signal cancellation before live.finish.
			revoke()
			if run.Err() != nil {
				t.Fatal("SSH was cancelled before key and pointer cleanup")
			}
			if _, err := w.Call(ctx, down); !errors.Is(err, ErrWorker) {
				t.Fatal("new input accepted after cancellation")
			}
			if mode != "close" {
				if call(Object{"action": "release_all"})["release_confirmed"] != true {
					t.Fatal("worker failed to release")
				}
				result, err := w.Call(ctx, Object{"action": "stop_live"})
				if mode == "lost-exit" || mode == "stalled-exit" {
					if !errors.Is(err, ErrWorker) || result["release_confirmed"] == true {
						t.Fatal("unconfirmed SSH exit reported as clean")
					}
				} else if err != nil || result["release_confirmed"] != true {
					t.Fatal("cleanup unconfirmed", err)
				}
			}
			w.Close()
			if ctx.Err() != nil || p.closed.Load() != 1 || !p.eof || !slices.Equal(p.events, [][2]byte{{4, 1}, {5, 1}, {4, 0}, {5, 0}}) {
				t.Fatalf("wanted one release per key/button and EOF before SSH shutdown, got %v EOF %v closes %d", p.events, p.eof, p.closed.Load())
			}
		})
	}
}
