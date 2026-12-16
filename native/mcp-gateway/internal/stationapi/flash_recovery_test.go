package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFlashRecoveryNeverRepeatsConfirmation(t *testing.T) {
	id, attempt, target, origin, final := strings.Repeat("a", 24), strings.Repeat("b", 24), strings.Repeat("c", 24), strings.Repeat("d", 24), strings.Repeat("e", 24)
	for _, mode := range []string{"lost", "same", "stale", "changed", "worker-active", "wrong-actor", "not-confirmed"} {
		t.Run(mode, func(t *testing.T) {
			var posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					var p Object
					if r.URL.Path != "/api/flash-recovery" || json.NewDecoder(r.Body).Decode(&p) != nil || p["id"] != id ||
						p["attempt_id"] != attempt || p["target_generation"] != final || p["target_id"] != target ||
						p["serial"] != serial || p["confirm_stopped"] != true {
						t.Error("unexpected update")
					}
					posts.Add(1)
					c, _, e := w.(http.Hijacker).Hijack()
					if e != nil {
						t.Error(e)
						return
					}
					c.Close()
					return
				}
				q := r.URL.Query()
				if r.URL.Path != "/api/task" || q.Get("id") != id || q.Get("target_id") != target ||
					q.Get("serial") != serial || q.Has("target_generation") {
					t.Error("unexpected read")
				}
				f := Object{"attempt_id": attempt, "prepared_target_generation": final, "recovery_required": true}
				task := Object{"id": id, "actor": "web", "kind": "flash", "state": "failed", "outcome": "unknown", "flash": f, "flash_targets": []Object{{"target_id": target, "generation": origin}}}
				if mode == "worker-active" {
					task["state"] = "running"
				}
				if mode == "stale" {
					f["prepared_target_generation"] = origin
				}
				if posts.Load() > 0 || mode == "same" {
					proof := Object{"reason": "stopped", "actor": "web", "attempt_id": attempt, "process_stopped_confirmed": true}
					if mode == "wrong-actor" {
						proof["actor"] = "other"
					}
					if mode == "changed" {
						task["outcome"] = "verified"
					}
					f["recovery_confirmation"], f["recovery_required"] = proof, false
				}
				json.NewEncoder(w).Encode(Object{"ok": true, "task": task})
			})
			reply, e := s.Flash(t.Context(), "confirm_flash_recovery", Object{"task_id": id, "attempt_id": attempt,
				"confirm_stopped": mode != "not-confirmed", "reason": " stopped ",
				"target": Object{"target_id": target, "target_generation": final, "serial": serial}})
			expected := int32(0)
			if mode == "lost" || mode == "changed" || mode == "wrong-actor" {
				expected = 1
			}
			success := mode == "lost" || mode == "same"
			if posts.Load() != expected || (e == nil) != success || success && obj(reply, "task")["outcome"] != "unknown" {
				t.Fatalf("posts=%d err=%v", posts.Load(), e)
			}
		})
	}
}
