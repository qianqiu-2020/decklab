package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestExtensionChannelMCPDispatch(t *testing.T) {
	type obj = map[string]any
	rev := strings.Repeat("a", 64)
	session := strings.Repeat("f", 24)
	var sent []string
	call := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		var p obj
		if r.URL.Path != "/api/channels" || r.Method != "POST" || r.Header.Get("X-DeckLab-Client-Id") != "mcpc-0123456789abcdef" ||
			json.NewDecoder(r.Body).Decode(&p) != nil || p["key"] != nil || p["serial"] != nil || p["client_id"] != nil {
			t.Error("bad extension request", r.URL.Path, p)
			w.WriteHeader(400)
			return
		}
		action, _ := p["action"].(string)
		sent = append(sent, action)
		reply := obj{"action": action, "state": "completed", "request_id": p["request_id"], "session_id": session}
		switch action {
		case "list":
			reply = obj{"channels": []obj{{"id": "probe", "revision": rev, "generation": "usb-1", "connection_id": "0123456789abcdef01234567"}}}
		case "open":
			if p["generation"] != "usb-1" || p["revision"] != rev || p["channel"] != "probe" || p["connection_id"] != "0123456789abcdef01234567" || p["ttl"] != float64(300) {
				t.Error("wrong binding", p)
			}
		case "call":
			params, _ := p["params"].(obj)
			if p["operation"] != "inspect" || p["session_id"] != session || params["count"] != float64(4) || params["more"] != false || params["mode"] != "short" {
				t.Error("wrong operation", p)
			}
		case "status":
			if p["request_id"] != "sample-2" || p["session_id"] != nil {
				t.Error("wrong request lookup", p)
			}
			reply["action"] = "call"
		case "close", "renew":
			if p["session_id"] != session {
				t.Error("wrong session")
			}
		default:
			t.Error("unexpected action", action)
		}
		json.NewEncoder(w).Encode(reply)
	})
	call("list_channels", obj{}, nil, false)
	call("open_channel", obj{"channel": "probe", "revision": rev, "generation": "usb-1", "connection_id": "0123456789abcdef01234567", "ttl": 300, "request_id": "sample-1"}, nil, false)
	call("call_channel", obj{"session_id": session, "operation": "inspect", "params": obj{"count": 4, "more": false, "mode": "short"}, "request_id": "sample-2"}, nil, false)
	call("get_channel_request", obj{"request_id": "sample-2"}, nil, false)
	call("renew_channel", obj{"session_id": session, "request_id": "sample-3"}, nil, false)
	call("close_channel", obj{"session_id": session, "request_id": "sample-4"}, nil, false)
	call("open_channel", obj{"channel": "probe", "generation": "usb-1", "request_id": "sample-5"}, nil, true)
	call("call_channel", obj{"session_id": session, "operation": "inspect", "params": obj{"bad": obj{}}, "request_id": "sample-6"}, nil, true)
	call("renew_channel", obj{"session_id": session, "ttl": 3601, "request_id": "sample-7"}, nil, true)
	call("list_channels", obj{"action": "bind", "actor": "web"}, nil, true)
	if strings.Join(sent, " ") != "list open call status renew close" {
		t.Fatal("unexpected operations", sent)
	}
}
