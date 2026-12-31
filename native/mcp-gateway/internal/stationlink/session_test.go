package stationlink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Re-exec this binary to exercise the real pipes and process-group lifecycle.
// This fixture never accesses a device, a network or a workstation directory.
func TestAdapterProcess(t *testing.T) {
	i := slices.Index(os.Args, "channel-fixture")
	if i < 0 {
		return
	}
	runAdapter(os.Args[i+1:])
	os.Exit(0)
}

var attached = Identity{Resource: "probe-1", Generation: "g1", Serial: "BOARD-ONE", USBPath: "2-3.1"}

func runAdapter(args []string) {
	mode := args[0]
	if os.Getenv("DECKLAB_TEST_PARENT_ONLY") != "" {
		return
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	id := object{"resource": attached.Resource, "generation": attached.Generation, "serial": attached.Serial, "usb_path": attached.USBPath}
	switch mode {
	case "no-serial":
		delete(id, "serial")
	case "no-usb":
		delete(id, "usb_path")
	case "bad-usb":
		id["usb_path"] = "/invalid"
	case "wrong-probe":
		id["resource"] = "probe-2"
	case "internal-serial":
		id["serial"] = "@port:internal"
	}
	var session string
	count := 0
	for step := 1; ; step++ {
		var request struct {
			Version string `json:"jsonrpc"`
			ID      int
			Method  string
			Params  object
		}
		if in.Decode(&request) != nil || request.Version != "2.0" || request.ID != step {
			return
		}
		res, p := object{}, request.Params
		switch request.Method {
		case "link.describe":
			if step != 1 && session == "" || p["version"] != float64(1) {
				return
			}
			if step > 1 && mode == "verify-change" {
				id["generation"] = "g2"
			}
			res = object{"version": 1, "type": "debug", "protocol": "rsp", "actions": []string{"sample", "status"}, "identity": id}
			switch mode {
			case "bad-frame":
				fmt.Println(`{"jsonrpc":"2.0","id":1,"id":1,"result":{}}`)
				return
			case "oversize":
				fmt.Println(strings.Repeat("x", maxFrame+1))
				return
			case "wrong-id":
				request.ID++
			case "wrong-protocol":
				res["protocol"] = "other"
			case "duplicate-action":
				res["actions"] = []string{"status", "status"}
			case "wrong-version":
				res["version"] = 2
			case "extra-field":
				res["extra"] = true
			case "bad-stderr":
				fmt.Fprintln(os.Stderr, "fixture diagnostic")
				out.Encode(object{"jsonrpc": "2.0", "id": step, "error": object{"code": -1, "message": "fixture diagnostic"}})
				return
			}
		case "link.open":
			session = text(p["session_id"])
			got, _ := p["identity"].(object)
			if step != 2 || session == "" || got["generation"] != attached.Generation || got["resource"] != attached.Resource ||
				got["usb_path"] != id["usb_path"] || mode == "port" && got["serial"] != nil {
				return
			}
			if mode == "open-change" {
				id["generation"] = "g2"
			}
			res = object{"identity": id}
		case "link.call":
			got, _ := p["identity"].(object)
			if session == "" || session != p["session_id"] || text(p["request_id"]) == "" ||
				p["params"] == nil || got["generation"] != attached.Generation || mode == "port" && got["serial"] != nil {
				return
			}
			count++
			result := object{"index": count, "ready": true, "action": p["action"]}
			switch mode {
			case "blocked":
				_ = os.WriteFile(args[1], []byte("started"), 0600)
				time.Sleep(30 * time.Second)
				return
			case "disconnect":
				return
			case "call-change":
				id["generation"] = "g2"
			case "call-usb":
				id["usb_path"] = "2-3.2"
			case "nested":
				result["data"] = object{"nested": "value"}
			case "sensitive":
				result["password"] = "not-for-receipts"
			case "oversize-output":
				result["line"] = strings.Repeat("x", 129)
			case "controls":
				result["line"] = "test\n"
			}
			res = object{"identity": id, "output": result}
		case "link.close":
			if session == "" || session != p["session_id"] {
				return
			}
			if mode == "graceful" {
				_ = os.WriteFile(args[1], []byte("closed"), 0600)
			}
			res = object{"closed": true}
		default:
			return
		}
		if out.Encode(object{"jsonrpc": "2.0", "id": request.ID, "result": res}) != nil || request.Method == "link.close" ||
			mode == "idle-exit" && request.Method == "link.open" {
			return
		}
	}
}

func openFixture(t *testing.T, s Spec, id Identity) *Session {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	w, err := s.Open(ctx, id, "test-session")
	cancel() // setup context must not govern subsequent calls
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := w.Close(); err != nil {
			t.Error(err)
		}
	})
	return w
}

func TestStatefulAdapter(t *testing.T) {
	t.Setenv("DECKLAB_TEST_PARENT_ONLY", "do-not-inherit")
	row := fixture(t, "graceful")
	marker := filepath.Join(t.TempDir(), "close")
	row["argv"] = append(row["argv"].([]string), marker)
	s := mustLoad(t, row)
	id, err := s.Discover(t.Context())
	if err != nil || id != attached {
		t.Fatalf("discover: %+v %v", id, err)
	}
	w := openFixture(t, s, id)
	if _, err := w.Call(t.Context(), "bad-input", "sample", nil); !errors.Is(err, ErrParams) {
		t.Fatal("bad params reached driver")
	}
	for _, key := range []string{"bad", "bad.id.001", strings.Repeat("x", 101)} {
		if _, err := w.Call(t.Context(), key, "status", nil); !errors.Is(err, ErrParams) {
			t.Fatal("invalid request id reached driver")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := w.Call(ctx, "cancelled", "status", nil); !errors.Is(err, context.Canceled) {
		t.Fatal("pre-canceled request reached driver")
	}
	first, err := w.Call(t.Context(), "_first-id", "status", nil)
	if err != nil || first["index"] != json.Number("1") || first["ready"] != true {
		t.Fatalf("first: %v %v", first, err)
	}
	if err := w.Verify(t.Context()); err != nil {
		t.Fatal(err)
	}
	second, err := w.Call(t.Context(), "-second-id", "sample", object{"index": 3})
	if err != nil || second["index"] != json.Number("2") {
		t.Fatalf("second: %v %v", second, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "closed" {
		t.Fatal("idle driver not asked to close")
	}
	assertStopped(t, w)
}

func assertStopped(t *testing.T, w *Session) {
	t.Helper()
	select {
	case <-w.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("driver did not exit")
	}
	if _, err := w.Call(t.Context(), "late-call", "status", nil); err == nil {
		t.Fatal("stale session still usable")
	}
}

func TestIdentityAndBindings(t *testing.T) {
	row := fixture(t, "ok")
	row["binding"] = "manual"
	s := mustLoad(t, row)
	unbound := attached
	unbound.Serial = ""
	if got, err := s.Discover(t.Context()); got != unbound || err != nil {
		t.Fatalf("unexpected implicit binding: %+v, %v", got, err)
	}
	if _, err := s.Open(t.Context(), unbound, "manual"); !errors.Is(err, ErrIdentity) {
		t.Fatal("unbound manual driver opened")
	}
	s.Serial = "OTHER-BOARD"
	if _, err := s.Discover(t.Context()); !errors.Is(err, ErrIdentity) {
		t.Fatal("mismatched manual binding accepted")
	}
	row = fixture(t, "port")
	row["binding"] = "manual"
	s = mustLoad(t, row)
	s.PortMode = true
	got, err := s.Discover(t.Context())
	if err != nil || got != unbound {
		t.Fatalf("port-only identity: %+v %v", got, err)
	}
	w := openFixture(t, s, got)
	if _, err := w.Call(t.Context(), "port-call", "status", nil); err != nil {
		t.Fatal(err)
	}
	for _, binding := range []string{"manual", "standalone"} {
		row := fixture(t, "no-serial")
		row["binding"] = binding
		want := unbound
		if binding == "manual" {
			row["serial"], want.Serial = attached.Serial, attached.Serial
		} else {
			row["board_policy"], row["display"] = "independent", "station"
		}
		s := mustLoad(t, row)
		if got, err := s.Discover(t.Context()); err != nil || got != want {
			t.Fatalf("%s: %+v %v", binding, got, err)
		}
		openFixture(t, s, want)
	}
}

func TestRejectUnexpectedDriver(t *testing.T) {
	w := openFixture(t, mustLoad(t, fixture(t, "verify-change")), attached)
	if err := w.Verify(t.Context()); !errors.Is(err, ErrIdentity) {
		t.Fatalf("connection change during verification: %v", err)
	}
	assertStopped(t, w)
	for _, mode := range []string{"bad-frame", "oversize", "wrong-protocol", "wrong-id", "wrong-version", "duplicate-action", "extra-field", "bad-stderr", "no-serial", "wrong-probe", "internal-serial", "bad-usb"} {
		s := mustLoad(t, fixture(t, mode))
		if _, err := s.Discover(t.Context()); err == nil || strings.Contains(err.Error(), "fixture diagnostic") {
			t.Errorf("unexpected result for %s: %v", mode, err)
		}
	}
	for _, mode := range []string{"no-usb", "open-change", "ok"} {
		s := mustLoad(t, fixture(t, mode))
		id := attached
		if mode == "ok" {
			id.Generation = "stale"
		}
		if w, err := s.Open(t.Context(), id, "test"); !errors.Is(err, ErrIdentity) {
			if w != nil {
				w.Close()
			}
			t.Fatalf("%s: accepted changed identity: %v", mode, err)
		}
	}
	for _, mode := range []string{"disconnect", "call-change", "call-usb", "nested", "sensitive", "controls", "oversize-output"} {
		w := openFixture(t, mustLoad(t, fixture(t, mode)), attached)
		if got, err := w.Call(t.Context(), "test-call", "status", nil); err == nil || got != nil {
			t.Fatalf("%s: unconfirmed result accepted", mode)
		}
		assertStopped(t, w)
	}
}

func TestBlockedAdapter(t *testing.T) {
	for _, mode := range []string{"deadline", "close"} {
		row := fixture(t, "blocked")
		marker := filepath.Join(t.TempDir(), "started")
		row["argv"] = append(row["argv"].([]string), marker)
		w := openFixture(t, mustLoad(t, row), attached)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		done := make(chan error, 1)
		go func() {
			_, err := w.Call(ctx, "first-call", "status", nil)
			done <- err
		}()
		for {
			if _, err := os.Stat(marker); err == nil {
				break
			}
			if ctx.Err() != nil {
				cancel()
				t.Fatal("driver never received request")
			}
			time.Sleep(time.Millisecond)
		}
		queued, stop := context.WithTimeout(t.Context(), 10*time.Millisecond)
		_, err := w.Call(queued, "queued-call", "status", nil)
		stop()
		if !errors.Is(err, context.DeadlineExceeded) {
			cancel()
			t.Fatal(err)
		}
		if mode == "close" {
			if err := w.Close(); err != nil {
				cancel()
				t.Fatal(err)
			}
		}
		select {
		case err = <-done:
			cancel()
			if err == nil || mode == "deadline" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%s failed: %v", mode, err)
			}
		case <-time.After(3 * time.Second):
			cancel()
			t.Fatal("blocked exchange survived cancellation")
		}
		assertStopped(t, w)
	}
}

func TestIdleExitAndCleanupFailure(t *testing.T) {
	w := openFixture(t, mustLoad(t, fixture(t, "idle-exit")), attached)
	assertStopped(t, w)
	w, err := mustLoad(t, fixture(t, "ok")).Open(t.Context(), attached, "test")
	if err != nil {
		t.Fatal(err)
	}
	stop := w.stop
	w.stop = func() bool { stop(); return false }
	if !errors.Is(w.Close(), ErrCleanup) || !errors.Is(w.Close(), ErrCleanup) {
		t.Fatal("unconfirmed teardown was ignored")
	}
}
