package stationcli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestExtensionChannelCLI(t *testing.T) {
	const session = "abcdef0123456789abcdef01"
	rev := strings.Repeat("a", 64)
	var mu sync.Mutex
	var actions []string
	var client string
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" && r.Method == "GET" && r.Header.Get("Authorization") == "Bearer example" {
			json.NewEncoder(w).Encode(fields{"devices": []fields{{
				"key": "fixture", "label": "sample-board", "serial": "BOARD-ONE", "connection_id": "0123456789abcdef01234567",
			}}})
			return
		}
		var p fields
		if r.URL.Path != "/api/channels" || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer example" ||
			json.NewDecoder(r.Body).Decode(&p) != nil || p["actor"] != "sample" || p["key"] != nil || p["device"] != nil {
			t.Errorf("unexpected station endpoint or arguments %v", p)
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if len(actions) == 0 {
			client, _ = p["client_id"].(string)
		}
		if !strings.HasPrefix(client, "cli-") || p["client_id"] != client {
			t.Error("CLI identity changed")
		}
		if p["request_id"] == "selected-open" {
			if p["serial"] != "BOARD-ONE" {
				t.Error("selected device label did not resolve to its serial")
			}
		} else if p["serial"] != nil {
			t.Error("unrequested serial")
		}
		action, _ := p["action"].(string)
		actions = append(actions, action)
		reply := fields{"action": action, "request_id": p["request_id"], "session_id": session, "state": "completed"}
		switch action {
		case "list":
			reply = fields{"channels": []fields{{"id": "probe", "revision": rev, "generation": "usb-1", "connection_id": "0123456789abcdef01234567"}}}
		case "open":
			if p["connection_id"] != "0123456789abcdef01234567" || p["generation"] != "usb-1" || p["channel"] != "probe" || p["revision"] != rev || p["ttl"] != float64(30) {
				t.Error("open lost binding")
			}
		case "call":
			params, _ := p["params"].(fields)
			if p["session_id"] != session || p["operation"] != "sample" || params["samples"] != float64(5) || params["trace"] != true {
				t.Error("wrong parameters", p)
			}
			w.WriteHeader(502)
			return
		case "status":
			if p["request_id"] != "request-2" || p["session_id"] != nil {
				t.Error("wrong request lookup", p)
			}
			reply["action"] = "call"
		case "renew", "close":
			if p["session_id"] != session {
				t.Error("wrong session")
			}
		default:
			t.Errorf("unknown operation %q", action)
		}
		json.NewEncoder(w).Encode(reply)
	}))
	defer host.Close()
	run := func(want int, args ...string) fields {
		t.Helper()
		var out, errs bytes.Buffer
		cmd := append([]string{"--url", host.URL, "--token", "example", "--actor", "sample"}, args...)
		code := Run(t.Context(), cmd, strings.NewReader(""), &out, &errs)
		var result fields
		if code != want || json.Unmarshal(out.Bytes(), &result) != nil {
			t.Fatalf("CLI %s returned %d: %s %s", args[0], code, out.String(), errs.String())
		}
		return result
	}
	run(0, "channels")
	run(0, "channel-open", "--channel", "probe", "--revision", rev, "--generation", "usb-1", "--connection-id", "0123456789abcdef01234567", "--ttl", "30", "--request-id", "request-1")
	if result := run(1, "channel-call", "--session-id", session, "--operation", "sample", "--params", `{"samples":5,"trace":true}`, "--request-id", "request-2"); result["code"] != "channel-unconfirmed" || result["request_id"] != "request-2" || result["outcome"] != "unknown" {
		t.Fatal(result)
	}
	run(0, "channel-request", "--request-id", "request-2")
	run(0, "channel-renew", "--session-id", session, "--request-id", "request-3", "--ttl", "3600")
	run(0, "channel-close", "--session-id", session, "--request-id", "request-4")
	selected := []string{"--device", "sample-board", "channel-open", "--channel", "probe", "--revision", rev, "--generation", "usb-1", "--ttl", "30", "--request-id", "selected-open", "--connection-id"}
	run(1, append(selected, "bbbbbbbbbbbbbbbbbbbbbbbb")...)
	run(0, append(selected, "0123456789abcdef01234567")...)
	run(1, "channel-call", "--session-id", session, "--operation", "sample", "--params", `{"samples":5,"samples":4}`, "--request-id", "request-5")
	run(1, "channel-renew", "--session-id", session, "--request-id", "request-6", "--ttl", "3601")
	run(1, "--device", "board", "channel-close", "--session-id", session, "--request-id", "request-7")
	for _, params := range []string{`{"samples":[1]}`, `{"samples":1.1}`, `{"samples":9007199254740992}`, `{"path":"../file"}`, `{"bad key":true}`} {
		run(1, "channel-call", "--session-id", session, "--operation", "sample", "--params", params, "--request-id", "request-8")
	}
	run(1, "channels", "--connection-id", "port-label")
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(actions, " ") != "list open call status renew close open" {
		t.Errorf("unexpected dispatch %v", actions)
	}
}
