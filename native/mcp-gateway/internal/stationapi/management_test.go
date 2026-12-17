package stationapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestWorkbenchCaseAuthority(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		actions := workbench(Object{"case_library_admin": enabled, "settings_enabled": false})["workbench_actions"].(Object)
		if actions["case_library_admin"] != enabled || actions["station_settings"] != false {
			t.Fatalf("case management changed station privileges: %v", actions)
		}
	}
	legacy := workbench(Object{"grant_role": "maintainer"})["workbench_actions"].(Object)
	if _, ok := legacy["case_library_admin"]; ok {
		t.Fatal("do not infer case access from a role alone")
	}
}

func TestTaskConfirmationOneSubmission(t *testing.T) {
	const id = "abcdef012345abcdef012345"
	for _, variant := range []string{"original", "lost", "stale", "wrong-proof", "wrong-task", "rejected", "prior"} {
		t.Run(variant, func(t *testing.T) {
			var sent, read atomic.Int32
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				task := Object{"id": id, "state": "failed", "kind": "ssh-command", "outcome": "unknown", "updated": 1.25, "result": Object{"cleanup_confirmed": false}}
				if r.Method == "POST" {
					if r.URL.Path != "/api/task-recovery" {
						t.Error("wrong endpoint")
					}
					sent.Add(1)
					var p Object
					if json.NewDecoder(r.Body).Decode(&p) != nil || p["reason"] != "reviewed" || p["id"] != id || p["expected_updated"] != 1.25 || p["process_stopped_confirmed"] != true || p["actor"] != "web" {
						t.Error("wrong confirmation")
					}
					if variant == "lost" || variant == "wrong-proof" {
						w.WriteHeader(503)
						return
					}
					if variant == "rejected" {
						http.Error(w, `{"error":"denied"}`, 403)
						return
					}
				} else {
					if r.URL.Path != "/api/task" || r.URL.Query().Get("id") != id {
						t.Error("wrong readback")
					}
					read.Add(1)
				}
				if variant == "stale" {
					task["updated"] = 1.24
				}
				if sent.Load() > 0 || variant == "prior" {
					proof := Object{"confirmed_stopped": true, "actor": "web", "previous_updated": 1.25, "reason": "reviewed"}
					if variant == "wrong-proof" {
						proof["reason"] = "unrelated"
					}
					if variant == "wrong-task" {
						task["id"] = "unrelated"
					}
					task["updated"] = 2
					obj(task, "result")["recovery_confirmation"] = proof
				}
				json.NewEncoder(w).Encode(Object{"ok": true, "task": task})
			}))
			defer h.Close()
			srv, e := Local(h.URL)
			if e != nil {
				t.Fatal(e)
			}
			s := srv.Session("Bearer fixture", "web", "")
			d := Object{"task_id": id, "reason": " reviewed ", "expected_updated": json.Number("1.250"), "process_stopped_confirmed": true}
			got, e := s.Action(context.Background(), Attachment{}, "confirm_task_recovery", d)
			success := variant == "original" || variant == "lost" || variant == "prior"
			if (e == nil) != success || success && obj(got, "task")["id"] != id {
				t.Fatal(e)
			}
			var count int32 = 1
			if variant == "prior" || variant == "stale" {
				count = 0
			}
			var reads int32 = 1
			if variant == "lost" || variant == "wrong-task" || variant == "wrong-proof" {
				reads = 2
			}
			if read.Load() != reads || sent.Load() != count {
				t.Fatal(read.Load(), sent.Load())
			}
		})
	}
}

func TestOwnerActionsRequireExactTarget(t *testing.T) {
	s := &Session{actor: "web"}
	a := Attachment{Key: "a", Connection: "link"}
	for _, p := range []Object{{"scope": "device"}, {"scope": "all"}, {"scope": "connection", "connection_id": "wrong"}} {
		if _, e := s.manage(context.Background(), a, "create_agent_grant", p); e == nil {
			t.Fatal(p)
		}
	}
	s.actor = "decklab-mcp"
	for _, name := range []string{"list_agent_grants", "get_probe_settings", "revoke_agent_grant", "create_web_share_link", "change_device_preferences"} {
		if _, e := s.manage(context.Background(), a, name, nil); e == nil {
			t.Fatal(name)
		}
	}
}
