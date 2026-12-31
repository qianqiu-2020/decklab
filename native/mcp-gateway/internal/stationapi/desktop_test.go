package stationapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDesktopNativeMCPRecovery(t *testing.T) {
	control := strings.Repeat("a", 32)
	sum := sha256.Sum256([]byte(control))
	tab := "mcp-" + hex.EncodeToString(sum[:])
	var posts, reads atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("caller credential missing")
		}
		switch r.URL.Path {
		case "/api/devices":
			enc.Encode(Object{"devices": []Object{{"serial": serial, "connection_id": generation, "key": "k", "alive": true}}})
		case "/api/desktop/input":
			var m Object
			if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
				t.Error(e)
			}
			if m["client_id"] != tab || has(m, "control_id") || m["serial"] != serial || m["actor"] != "web" || m["action"] != "click" || m["button"] != "left" || has(m, "text") {
				t.Error("invalid desktop dispatch")
			}
			posts.Add(1)
			w.WriteHeader(502)
		case "/api/task":
			reads.Add(1)
			if r.Method != "GET" || r.URL.Query().Get("request_id") != request || r.URL.Query().Get("lookup_actor") != "web" {
				t.Error("incorrect receipt lookup")
			}
			enc.Encode(Object{"task": Object{"id": taskID, "request_id": request, "client_id": tab, "kind": "desktop-input", "targets": []Object{{"connection_id": generation, "serial": serial}}, "state": "completed", "outcome": "acknowledged", "result": Object{"action": "click", "session_id": "desktop-example"}}})
		case "/api/desktop/frame":
			if r.URL.Query().Get("client_id") != tab || r.URL.Query().Get("sid") != "desktop-example" {
				t.Error("capture lost control identity")
			}
			enc.Encode(Object{"frame": Object{"id": "next"}, "png_base64": "example"})
		case "/api/desktop/sessions":
			enc.Encode(Object{"sessions": []Object{{"actor": "web", "connection_id": generation, "client_id": tab, "id": "desktop-example"}}})
		default:
			t.Error("unexpected endpoint")
			w.WriteHeader(404)
		}
	})
	args := Object{"device": serial, "control_id": control, "sid": "desktop-example", "frame_id": "first", "action": "click", "request_id": request, "text": "unrelated"}
	reply, e := s.Desktop(t.Context(), "desktop_input", args)
	if e != nil || obj(reply, "task")["id"] != taskID || obj(reply, "frame")["id"] != "next" || posts.Load() != 1 || reads.Load() != 1 {
		t.Fatal("lost receipt was not recovered exactly once", e)
	}
	reply, e = s.Desktop(t.Context(), "list_desktop_sessions", Object{"device": serial, "control_id": control})
	if e != nil || obj(reply, "owned_session")["id"] != "desktop-example" {
		t.Fatal("owner session missing", e)
	}
	s.actor = "decklab-mcp"
	for _, name := range []string{"open_desktop", "discover_desktop_endpoint", "disconnect_previous_desktop", "configure_desktop"} {
		if _, e = s.Desktop(t.Context(), name, args); !errors.Is(e, errOwner) {
			t.Fatalf("%s failed to restrict control", name)
		}
	}
}

func TestDesktopNativeMCPMismatchedReceipt(t *testing.T) {
	var posts atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts.Add(1)
		}
		json.NewEncoder(w).Encode(Object{"task": Object{"id": taskID, "request_id": request, "client_id": caller, "kind": "desktop-input", "targets": []Object{{"connection_id": "wrong", "serial": serial}}, "state": "completed", "result": Object{"action": "clipboard", "session_id": "sid"}}})
	})
	_, e := s.desktopTask(t.Context(), Attachment{Key: "k", Serial: serial, Connection: generation}, desktopBase+"clipboard", Object{"request_id": request, "client_id": caller, "sid": "sid", "action": "write"})
	if e == nil || !strings.Contains(e.Error(), "submission-unconfirmed") || posts.Load() != 1 {
		t.Fatal("wrong board receipt accepted or input retried")
	}
}

func TestAgentDesktopOpenPinsSelectedConnection(t *testing.T) {
	var opened atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/devices":
			json.NewEncoder(w).Encode(Object{"devices": []Object{{"key": "k", "serial": serial, "connection_id": generation, "alive": true}}})
		case "/api/desktop/open":
			var m Object
			if json.NewDecoder(r.Body).Decode(&m) != nil || m["connection_id"] != generation || m["serial"] != serial || m["key"] != "k" {
				t.Error("desktop open did not pin the selected board attachment")
			}
			opened.Add(1)
			json.NewEncoder(w).Encode(Object{"session": Object{"id": "desktop-test"}})
		default:
			t.Error("unexpected endpoint", r.URL.Path)
			w.WriteHeader(404)
		}
	})
	s.actor = "decklab-mcp"
	for _, pending := range []string{"serial", "ssh1", "adb1", openTerminalStream, desktopStream, ""} {
		key := s.operationKey(serial)
		key.stream = pending
		done, err := s.server.writes.try(key)
		if err != nil {
			t.Fatal(err)
		}
		before := opened.Load()
		_, e := s.Desktop(t.Context(), "open_desktop", Object{"device": serial})
		done()
		if pending == desktopStream || pending == "" {
			if e == nil || !strings.Contains(e.Error(), "busy") || opened.Load() != before {
				t.Fatalf("desktop bypassed %q: %v", pending, e)
			}
		} else if e != nil || opened.Load() != before+1 {
			t.Fatalf("desktop blocked by stream %q: %v", pending, e)
		}
	}
}

func TestExpiredBoardCanCloseOwnDesktopButNotTakeOver(t *testing.T) {
	var posts atomic.Int32
	s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		if r.URL.Path == "/api/devices" {
			enc.Encode(Object{"devices": []Object{{"serial": serial, "connection_id": generation, "key": "k", "alive": true}}})
			return
		}
		var body Object
		if r.URL.Path != "/api/desktop/close" || json.NewDecoder(r.Body).Decode(&body) != nil || body["sid"] != "desktop-example" || has(body, "takeover") || has(body, "execution_lease") {
			t.Error("unexpected call during lease recovery", r.URL.Path)
		}
		posts.Add(1)
		enc.Encode(Object{"ok": true})
	})
	key := s.operationKey(serial)
	unlock, err := s.server.writes.try(key)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	s.server.writes.save(key, heldLease{expires: s.server.writes.clock() - 1, proof: Object{"id": "reserved"}})
	args := Object{"device": serial, "control_id": strings.Repeat("a", 32), "sid": "desktop-example", "connection_id": generation, "confirmed": true}
	if _, err := s.Desktop(t.Context(), "close_desktop", args); err != nil {
		t.Fatal(err)
	}
	for _, op := range []string{"disconnect_previous_desktop", "desktop_input", "open_desktop"} {
		if _, err := s.Desktop(t.Context(), op, args); err == nil || !strings.Contains(err.Error(), "lease-unconfirmed") {
			t.Errorf("%s: %v", op, err)
		}
	}
	if posts.Load() != 1 {
		t.Fatal("unexpected desktop dispatch")
	}
}
