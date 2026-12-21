package stationapi

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

const sessionContract = `"command_session":{"version":1,"parameter":"command_session","scope":"execution_lease","kinds":["serial-command","adb-command","ssh-command"]},`

func TestCommandSessionBatch(t *testing.T) {
	for _, count := range []int{4, 20} {
		t.Run(fmt.Sprintf("%d", count), func(t *testing.T) {
			devices, targets := batchTargets(count, true)
			for i, entry := range targets {
				entry.(Object)["execution_lease"] = Object{"id": fmt.Sprintf("lease-%d", i), "token": "example", "generation": json.Number("1")}
			}
			var posts, reads atomic.Int32
			s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key := r.URL.Query().Get("key")
				switch r.URL.Path {
				case "/api/devices":
					json.NewEncoder(w).Encode(Object{"devices": devices})
					return
				case "/api/capabilities":
					io.WriteString(w, strings.Replace(durable, `"tasks":{`, `"tasks":{`+sessionContract, 1))
					return
				case "/api/task-start":
					posts.Add(1)
					var body Object
					if json.NewDecoder(r.Body).Decode(&body) != nil {
						t.Error("bad body")
					}
					key = str(body, "key")
					if body["command_session"] != true || body["kind"] != "adb-command" || body["request_id"] != "request-"+key || obj(body, "execution_lease")["id"] != "lease-"+strings.TrimPrefix(key, "board-") {
						t.Error("request or lease crossed boards", key)
					}
					if key == "board-0" {
						w.WriteHeader(503)
						io.WriteString(w, "{}")
						return
					}
				case "/api/task":
					reads.Add(1)
					if r.URL.Query().Get("request_id") != "request-board-0" || key != "board-0" {
						t.Error("wrong original")
					}
				default:
					t.Error(r.URL)
					return
				}
				var i int
				fmt.Sscanf(key, "board-%d", &i)
				receipt := Object{"state": "exited", "exit_code": 0}
				result := Object{"adb_receipt": receipt, "cleanup_confirmed": true}
				task := Object{"id": fmt.Sprintf("%024x", i+1), "command_session_id": fmt.Sprintf("%024x", i+101), "command_index": 9,
					"kind": "adb-command", "request_id": "request-" + key, "state": "completed", "outcome": "observed", "result": result,
					"targets": []Object{{"serial": "SN-" + key, "connection_id": fmt.Sprintf("current-%d", i)}}}
				switch i {
				case 1:
					receipt["exit_code"] = 1
				case 2:
					result["cleanup_confirmed"] = false
				case 3:
					task["outcome"] = "unknown"
				case 4:
					delete(task, "command_index")
				case 5:
					task["targets"] = []Object{{"serial": "SN-" + key, "connection_id": "replaced"}}
				}
				json.NewEncoder(w).Encode(Object{"task": task})
			})).Session("Bearer test", "web", "")
			rows, err := s.Batch(t.Context(), "execute_session_command", Object{"targets": targets, "command": "true", "channel": "adb"})
			if err != nil || len(rows) != count || int(posts.Load()) != count || reads.Load() != 1 {
				t.Fatal(err, len(rows), posts.Load(), reads.Load())
			}
			for i, row := range rows {
				if i == 4 || i == 5 {
					if row.Err == nil {
						t.Fatal("accepted wrong session identity", i)
					}
					continue
				}
				receipt := obj(row.Data, "task")
				if row.Err != nil || row.Data["ok"] != (i == 0 || i >= 6) || receipt["command_session_id"] != fmt.Sprintf("%024x", i+101) || receipt["command_index"] != json.Number("9") {
					t.Fatal(i, row)
				}
			}
		})
	}
}

func TestCommandSessionPageContinuity(t *testing.T) {
	id := strings.Repeat("a", 24)
	item := Object{"id": strings.Repeat("b", 24), "request_id": "request-one", "index": json.Number("1")}
	page := Object{"commands": []any{item}, "next_after": json.Number("1"), "has_more": true}
	reply := Object{"task": Object{"id": id, "kind": "command-session", "result": Object{"command_count": json.Number("2")}}, "command_page": page}
	if !validCommandPage(reply, id, 0, 1) || validCommandPage(reply, id, 1, 1) || validCommandPage(reply, id, 0, 2) {
		t.Fatal("cursor or page length was not checked")
	}
	for _, bad := range []struct {
		target Object
		name   string
		value  any
	}{{item, "id", id}, {item, "request_id", nil}, {item, "index", json.Number("2")}, {page, "has_more", false}, {page, "next_after", json.Number("0")}} {
		original := bad.target[bad.name]
		bad.target[bad.name] = bad.value
		if validCommandPage(reply, id, 0, 1) {
			t.Fatalf("invalid %s accepted", bad.name)
		}
		bad.target[bad.name] = original
	}
}

func TestCommandSessionOldStation(t *testing.T) {
	var posts int
	a := Attachment{Key: "example", Serial: "demo", Connection: "now"}
	s := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/capabilities" {
			io.WriteString(w, strings.Replace(durable, `"kinds":["adb-command"]`, `"kinds":["adb-command","ssh-connect"]`, 1))
			return
		}
		if r.URL.Path == "/api/task" {
			io.WriteString(w, `{"task":{"id":"abcdef0123456789abcdef01","kind":"command-session"}}`)
			return
		}
		var body Object
		if r.URL.Path != "/api/task-start" || json.NewDecoder(r.Body).Decode(&body) != nil || body["command_session"] != nil {
			t.Error("unexpected legacy call", r.URL)
		}
		posts++
		io.WriteString(w, `{"task":{"id":"abcdef0123456789abcdef01","request_id":"request-a","kind":"adb-command","state":"running","outcome":"issued"}}`)
	})).Session("Bearer test", "web", "")
	for _, args := range []Object{
		{"kind": "ssh-connect", "new_session": true, "connection_id": "now", "request_id": "ssh-first"},
		{"kind": "ssh-connect", "new_session": true, "connection_id": "now"},
		{"kind": "ssh-connect", "new_session": true, "request_id": "ssh-no-connection"},
		{"kind": "adb-connect", "new_session": true, "connection_id": "now", "request_id": "adb-first"},
	} {
		if _, err := s.Action(t.Context(), a, "start_task", args); err == nil || posts != 0 {
			t.Error("unsupported independent terminal opened or reused a session")
		}
	}
	for _, conn := range []string{"now", "stale", ""} {
		if _, err := s.Action(t.Context(), a, "execute_session_command", Object{"connection_id": conn, "command": "true", "channel": "adb", "request_id": "request-a"}); err == nil || posts != 0 {
			t.Error("explicit request silently downgraded")
		}
	}
	if _, err := s.GetTask(t.Context(), a, Object{"task_id": "abcdef0123456789abcdef01", "commands_after": json.Number("0")}); err == nil {
		t.Error("missing page accepted")
	}
	if _, err := s.submit(t.Context(), a, "adb-command", "request-a", Object{"command": "true"}, true); err != nil || posts != 1 {
		t.Fatal("optional grouping broke existing plans", err, posts)
	}
}
