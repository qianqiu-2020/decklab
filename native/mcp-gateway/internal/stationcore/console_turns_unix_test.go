//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

func (f *apiFixture) postConsole(t *testing.T, path string, args object) <-chan *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/api/"+path, bytes.NewReader(raw))
	req.Header.Set("X-DeckLab-Owner", "1")
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		f.s.ServeHTTP(w, req)
		done <- w
	}()
	return done
}

func awaitConsoleWaiter(t *testing.T, a *attachment) {
	t.Helper()
	g := &a.consoleTurns
	for end := time.Now().Add(time.Second); time.Now().Before(end); {
		g.mu.Lock()
		n := g.foreground
		g.mu.Unlock()
		if n > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no waiting foreground request")
}

func TestConsolePriorityBeforeBoardClaim(t *testing.T) {
	for _, first := range []string{"resize", "health", "identify"} {
		t.Run(first, func(t *testing.T) {
			f := apiStation(t, false)
			a := f.a
			const prompt = "\r\nroot@fixture:~# "
			f.v.feed(t, prompt)
			awaitBytes(t, a, prompt)
			size := object{"key": a.key(), "connection_id": a.id, "client_id": "viewer", "sid": "serial",
				"automatic": true, "cols": 121, "rows": 33, "observed_off": a.stream.cursor()}
			var finish func()
			switch first {
			case "resize":
				done := f.postConsole(t, "session-resize", size)
				if wire := f.readWire(t, "", "\r"); !strings.Contains(wire, "rows 33 cols 121") {
					t.Fatal("missing geometry request")
				}
				finish = func() {
					f.v.feed(t, "\r\n\x1b[8;33;121troot@fixture:~# ")
					if w := <-done; w.Code != 200 {
						t.Fatal("setup failed", w.Code)
					}
				}
			case "health":
				a.newline = "\r"
				done := make(chan struct{})
				go func() { defer close(done); f.s.checkSerialHealth(view{a, a.board}) }()
				match := regexp.MustCompile("'__SD_B_' '([a-f0-9]{24})__'; :").FindStringSubmatch(f.readWire(t, "", "}\r"))
				if match == nil {
					t.Fatal("missing framed health check")
				}
				finish = func() {
					f.v.feed(t, "\r\n__SD_B_"+match[1]+"__\r\n\r\n__SD_E_"+match[1]+"__"+prompt)
					<-done
				}
			case "identify":
				id := text(child(f.call(t, "task-start", f.identifyParams(), 202), "task"), "id")
				if wire := f.readWire(t, id, "\r"); wire != "\r" {
					t.Fatal("expected a prompt check")
				}
				// Allow the full stageProbe budget for the paced writes and
				// their registry checks under -race. The foreground deadline
				// starts below, while only the identity reply is outstanding.
				f.v.feed(t, prompt)
				wire := f.stagedProbeTimeout(t, id, false, 30*time.Second)
				finish = func() {
					f.returnIdentity(t, wire, "BOARD-1")
					if f.waitJob(t, id)["state"] != "completed" {
						t.Fatal("identification was interrupted")
					}
				}
			}
			claim := object{"scope": "board", "client_id": "runner", "serial": a.serial(), "connection_id": a.id}
			result := f.postConsole(t, "input-claim", claim)
			awaitConsoleWaiter(t, a)
			f.expect(t, "")
			finish()
			w := <-result
			var row object
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &row) != nil || child(row, "execution_lease") == nil {
				t.Fatal("did not obtain the original board after idle work", w.Code)
			}
			size["observed_off"] = a.stream.cursor()
			f.call(t, "session-resize", size, 423)
			size["automatic"] = false
			f.call(t, "session-resize", size, 423)
			f.call(t, "task-start", f.identifyParams(), 423)
			f.s.checkSerialHealth(view{a, a.board})
			f.expect(t, "")
		})
	}
}

func TestConsolePriorityTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := &attachment{stop: make(chan struct{})}
		finish := a.consoleTurns.tryMaintenance()
		start := time.Now()
		leave, err := a.prioritizeConsole(t.Context())
		var busy *stationtask.QueueFailure
		if leave != nil || !errors.As(err, &busy) || busy.Status != 423 || busy.Detail != stationtask.SerialInputBusy ||
			time.Since(start) != 3500*time.Millisecond {
			t.Fatal("unbounded or missing busy response", time.Since(start), err)
		}
		finish()
		if next := a.consoleTurns.tryMaintenance(); next == nil {
			t.Fatal("timeout blocked subsequent maintenance")
		} else {
			next()
		}
	})
}

func TestConsoleMaintenanceAllowsIndependentChannels(t *testing.T) {
	f := apiStation(t, false)
	finish := f.a.consoleTurns.tryMaintenance()
	defer finish()
	for _, kind := range []string{"adb", "ssh"} {
		first := f.namedClaim(t, kind, "first")
		second := f.namedClaim(t, kind, "second")
		f.call(t, "input-release", first, 200)
		f.call(t, "input-release", second, 200)
	}
	f.expect(t, "")
}

func TestConsolePriorityCancellationAndDisconnect(t *testing.T) {
	for _, action := range []string{"cancel", "disconnect", "finish"} {
		t.Run(action, func(t *testing.T) {
			a := &attachment{stop: make(chan struct{})}
			finish := a.consoleTurns.tryMaintenance()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				leave, err := a.prioritizeConsole(ctx)
				if leave != nil {
					if a.consoleTurns.tryMaintenance() != nil {
						t.Error("background overtook waiting command")
					}
					leave()
				}
				done <- err
			}()
			awaitConsoleWaiter(t, a)
			switch action {
			case "cancel":
				cancel()
			case "disconnect":
				a.halt()
			case "finish":
				finish()
			}
			select {
			case err := <-done:
				if (action == "finish") != (err == nil) || action == "cancel" && !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("wait did not stop")
			}
			if action != "finish" {
				finish()
			}
			next := a.consoleTurns.tryMaintenance()
			if next == nil {
				t.Fatal("leaked admission")
			}
			next()
		})
	}
}
