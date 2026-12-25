package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestAgentMCPToolAccessAndSelection(t *testing.T) {
	owner, grant := "Bearer "+RandomID(16), "Bearer "+RandomID(16)
	approved := owner
	chat, id := RandomID(16), RandomID(16)
	requests := 0
	api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != approved {
			t.Error("caller changed")
		}
		var data Object
		if r.Method == "POST" {
			if json.NewDecoder(r.Body).Decode(&data) != nil || has(data, "actor") || has(data, "execution_lease") {
				t.Error("unsafe payload")
			}
		}
		v := Object{}
		switch r.URL.Path {
		case "/api/device-agent":
			if data != nil {
				if data["key"] != "board" || data["connection_id"] != "conn" || data["stream_answer"] != true || data["allow_board_commands"] != false || data["share_serial"] != true || data["browser_execution"] != nil {
					t.Error("unexpected tool scope")
				}
				v = Object{"chat_id": chat, "turn_id": id}
			}
		case "/api/devices":
			v = Object{"devices": []Object{{"key": "board", "serial": "sample", "alive": true, "connection_id": "conn"}}}
		case "/api/board-agent":
			if approved != grant || data["key"] != "board" || data["connection_id"] != "conn" || has(data, "allow_board_commands") {
				t.Error("diagnostics scope")
			}
		case "/api/device-agent/chats":
			if data != nil {
				t.Error("chat read mutated state")
			}
		case "/api/device-agent/frame":
			if r.URL.Query().Get("format") != "json" || r.URL.Query().Get("frame_id") != "frame" {
				t.Error("missing frame ID")
			}
		case "/api/device-agent/check", "/api/device-agent/runtime":
			if len(data) != 0 || data == nil {
				t.Error("expected exact empty payload")
			}
		case "/api/device-agent/config":
			if data["url"] != "https://models.example.test/chat/completions" || data["expected_revision"] != id || len(str(data, "request_id")) != 32 {
				t.Error("missing revision")
			}
		default:
			t.Error("unexpected path")
		}
		_ = json.NewEncoder(w).Encode(v)
	}))
	args := Object{"chat_id": chat, "turn_id": id, "request_id": id, "frame_id": "frame", "message": "inspect", "device": "board", "connection_id": "conn", "share_serial": true, "expected_revision": id, "expected_url": "https://models.example.test/v1", "url": "https://models.example.test", "key": RandomID(16), "execution_lease": "discard", "actor": "discard"}
	for _, name := range []string{"list_device_agent_chats", "read_device_agent_chat", "read_device_agent_turn", "send_device_agent_message", "get_device_agent_frame", "get_device_agent_runtime", "retry_device_agent_runtime", "check_device_agent_model", "configure_device_agent_model_endpoint", "diagnose_board"} {
		if !AgentTool(name) {
			t.Fatal("missing tool", name)
		}
		if name == "diagnose_board" {
			approved = grant
		} else {
			old := requests
			if _, e := api.Session(grant, "agent", "").Agent(t.Context(), name, args); e == nil || old != requests {
				t.Fatal("grant reached owner operation", name)
			}
		}
		actor := "web"
		if approved == grant {
			actor = "agent"
		}
		if _, e := api.Session(approved, actor, "").Agent(t.Context(), name, args); e != nil {
			t.Fatal(name, e)
		}
	}
}
func TestAgentMCPLostModelSaveAndTurnReceipt(t *testing.T) {
	revision := ""
	posts, reads := 0, 0
	api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			posts++
			var d Object
			_ = json.NewDecoder(r.Body).Decode(&d)
			if r.URL.Path == "/api/device-agent/config" {
				revision = str(d, "request_id")
			}
			w.WriteHeader(503)
			return
		}
		reads++
		_ = json.NewEncoder(w).Encode(Object{"configured": true, "url": "https://models.example.test/chat/completions", "config_revision": revision})
	}))
	session := api.Session("Bearer "+RandomID(16), "web", "")
	args := Object{"url": "https://models.example.test", "expected_url": "https://models.example.test/v1", "key": RandomID(16)}
	if _, e := session.Agent(t.Context(), "configure_device_agent_model_endpoint", args); e == nil || posts != 0 {
		t.Fatal("new key without revision")
	}
	args["expected_revision"] = RandomID(16)
	if _, e := session.Agent(t.Context(), "configure_device_agent_model_endpoint", args); e != nil || reads != 1 || posts != 1 {
		t.Fatal("model configuration replay", e)
	}
	id := RandomID(16)
	if _, e := session.Agent(t.Context(), "send_device_agent_message", Object{"chat_id": RandomID(16), "request_id": id, "message": "status"}); e == nil || !strings.Contains(e.Error(), id) || posts != 2 || reads != 1 {
		t.Fatal("unknown turn replay", e)
	}
}

func TestAgentMCPPortCommandSelection(t *testing.T) {
	chat, id := RandomID(16), RandomID(16)
	posts := 0
	api := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/devices" {
			json.NewEncoder(w).Encode(Object{"devices": []Object{{"key": "uart", "management_mode": "port", "serial": "", "connection_id": "current", "alive": true}}})
			return
		}
		var d Object
		if r.URL.Path != "/api/device-agent" || json.NewDecoder(r.Body).Decode(&d) != nil || d["key"] != "uart" || d["connection_id"] != "current" || d["allow_board_commands"] != true || d["share_serial"] != false || d["desktop"] != "none" || d["share_terminal"] != false {
			t.Error("wrong port scope", d)
		}
		posts++
		json.NewEncoder(w).Encode(Object{"chat_id": chat, "turn_id": id})
	}))
	session := api.Session("Bearer "+RandomID(16), "web", "")
	args := Object{"message": "check firmware", "chat_id": chat, "request_id": id, "device": "uart", "allow_board_commands": true}
	for _, conn := range []string{"", "old", "current"} {
		args["connection_id"] = conn
		if _, err := session.Agent(t.Context(), "send_device_agent_message", args); (err == nil) != (conn == "current") {
			t.Fatal(conn, err)
		}
	}
	if posts != 1 {
		t.Fatal(posts)
	}
}
