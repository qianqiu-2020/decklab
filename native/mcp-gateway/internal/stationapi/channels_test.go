package stationapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
)

func TestExtensionChannelsTargetAndReplay(t *testing.T) {
	const sessionID = "aaaaaaaaaaaaaaaaaaaaaaaa"
	const connection = "0123456789abcdef01234567"
	const request = "probe-001"
	revision := strings.Repeat("f", 64)
	sent := []Object{}
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			json.NewEncoder(w).Encode(Object{"devices": []Object{
				{"key": "board", "serial": "demo", "connection_id": "00112233445566778899aabb"},
				{"key": "port", "management_mode": "port", "connection_id": connection},
			}})
			return
		}
		var p Object
		if r.URL.Path != "/api/channels" || r.Method != "POST" || json.NewDecoder(r.Body).Decode(&p) != nil ||
			p["actor"] != "web" || r.Header.Get("X-DeckLab-Client-Id") != "client" || p["execution_lease"] != nil || p["key"] != nil || p["device"] != nil {
			t.Fatal("unexpected target or credentials")
		}
		sent = append(sent, p)
		switch p["action"] {
		case "list":
			json.NewEncoder(w).Encode(Object{"channels": []Object{{"id": "probe", "connection_id": connection}}})
		case "open":
			json.NewEncoder(w).Encode(Object{"action": "open", "state": "completed", "request_id": request, "session_id": sessionID})
		case "call":
			panic(http.ErrAbortHandler) // sent, no response
		case "status":
			json.NewEncoder(w).Encode(Object{"action": "call", "state": "unknown", "request_id": p["request_id"]})
		default:
			t.Fatal("unexpected action")
		}
	})).Session("Bearer example", "web", "client")
	s.proof = Object{"id": "unrelated"}
	for _, args := range []Object{
		{"serial": "demo", "device": "board", "channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request, "connection_id": "00112233445566778899aabc"},
		{"serial": "wrong", "device": "board", "channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request},
		{"device": "port", "channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request},
		{"device": "port", "serial": "port", "connection_id": connection, "channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request},
		{"serial": "@port:sample", "channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request},
		{"channel": "probe", "revision": "bad", "generation": "usb-2", "request_id": request},
		{"channel": "probe", "revision": revision, "request_id": request},
	} {
		if _, err := s.Channel(t.Context(), "open_channel", args); err == nil {
			t.Error("opened invalid target")
		}
	}
	if len(sent) != 0 {
		t.Fatal("dispatched stale target")
	}
	if _, err := s.Channel(t.Context(), "list_channels", Object{"device": "port"}); err != nil || len(sent) != 1 ||
		sent[0]["connection_id"] != connection || sent[0]["serial"] != nil {
		t.Fatal("port filter", sent, err)
	}
	for _, device := range []string{"", "port"} {
		args := Object{"channel": "probe", "revision": revision, "generation": "usb-2", "request_id": request, "connection_id": connection}
		if device != "" {
			args["device"] = device
		}
		if _, err := s.Channel(t.Context(), "open_channel", args); err != nil {
			t.Fatal(err)
		}
		if p := sent[len(sent)-1]; p["connection_id"] != connection || p["serial"] != nil {
			t.Fatal("wrong port", p)
		}
	}
	_, err := s.Channel(t.Context(), "call_channel", Object{"session_id": sessionID, "operation": "inspect", "request_id": "probe-002"})
	var f *Failure
	if !errors.As(err, &f) || f.Detail["code"] != "channel-unconfirmed" || f.Detail["request_id"] != "probe-002" || len(sent) != 4 {
		t.Fatal("uncertain action was retried or lost", sent, err)
	}
	got, err := s.Channel(t.Context(), "get_channel_request", Object{"request_id": "probe-002"})
	if err != nil || got["state"] != "unknown" || len(sent) != 5 || sent[4]["action"] != "status" || sent[4]["session_id"] != nil {
		t.Fatal("lookup did not preserve original request", sent, got, err)
	}
}

func TestExtensionChannelsMissingOrMismatchedReceipt(t *testing.T) {
	calls := 0
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		json.NewEncoder(w).Encode(Object{"action": "close", "state": "completed", "request_id": "wrong-id"})
	})).Session("Bearer example", "web", "client")
	var f *Failure
	if _, err := s.Channel(t.Context(), "list_channels", nil); !errors.As(err, &f) || f.Detail["code"] != "unsupported-channels" {
		t.Fatal(err)
	}
	if _, err := s.Channel(t.Context(), "close_channel", Object{"request_id": "original-id", "session_id": strings.Repeat("1", 24)}); !errors.As(err, &f) ||
		f.Detail["code"] != "channel-unconfirmed" || f.Detail["request_id"] != "original-id" || calls != 2 {
		t.Fatal("wrong operation accepted", err, calls)
	}
}
