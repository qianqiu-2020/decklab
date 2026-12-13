package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMCPImageReceipts(t *testing.T) {
	for _, mode := range []string{"lost", "wrong", "refused", "recovery", "wrong-attempt"} {
		t.Run(mode, func(t *testing.T) {
			var posts, reads atomic.Int32
			recovery := mode == "recovery" || mode == "wrong-attempt"
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/capabilities" {
					w.Write([]byte(strings.ReplaceAll(durable, "adb-command", "image-prepare")))
					return
				}
				if r.Method == "POST" {
					var m Object
					if json.NewDecoder(r.Body).Decode(&m) != nil || r.URL.Path != "/api/image-prepare" || m["actor"] != "web" {
						t.Error("incorrect route")
					}
					if recovery {
						if m["action"] != "recover" || m["id"] != nil || m["task_id"] != taskID || m["attempt_id"] != generation {
							t.Error("wrong recovery")
						}
					} else if m["id"] != generation || m["request_id"] != request {
						t.Error("wrong source")
					}
					posts.Add(1)
					if mode == "refused" {
						http.Error(w, "rejected", 409)
					} else {
						http.Error(w, "lost", 502)
					}
					return
				}
				reads.Add(1)
				if r.URL.Path != "/api/task" {
					t.Error("must read original")
				}
				target := "image-prepare:" + generation
				if mode == "wrong" {
					target = "image-workspace:" + generation
				}
				task := Object{"id": taskID, "kind": "image-prepare", "request_id": request, "state": "running", "targets": []Object{{"connection_id": target}}}
				if recovery {
					if r.URL.Query().Get("id") != taskID {
						t.Error("must check task")
					}
					d := Object{"attempt_id": generation, "recovery_required": posts.Load() == 0}
					if mode == "wrong-attempt" {
						d["attempt_id"] = taskID
					}
					if posts.Load() != 0 {
						d["recovery_confirmation"] = Object{"actor": "web", "attempt_id": generation, "reason": "confirmed", "process_stopped_confirmed": true}
					}
					task["state"] = "failed"
					task["flash"] = d
				} else if r.URL.Query().Get("request_id") != request {
					t.Error("must check request")
				}
				json.NewEncoder(w).Encode(Object{"task": task})
			})
			name, args := "prepare_cached_image", Object{"artifact_id": generation, "request_id": request}
			if recovery {
				name, args = "confirm_image_preparation_recovery", Object{"task_id": taskID, "attempt_id": generation, "reason": "confirmed", "confirm_stopped": true}
			}
			result, e := s.Flash(t.Context(), name, args)
			if !FlashTool(name) {
				t.Error("catalogue")
			}
			if mode == "wrong-attempt" {
				if posts.Load() != 0 || e == nil {
					t.Fatal("stale confirmation")
				}
				return
			}
			if posts.Load() != 1 || (mode == "refused" && reads.Load() != 0) {
				t.Fatal("unexpected resubmission or read")
			}
			if mode == "wrong" || mode == "refused" {
				if e == nil {
					t.Error("incorrect result accepted")
				}
			} else if e != nil || obj(result, "task")["id"] != taskID {
				t.Fatal(e)
			}
		})
	}
}
