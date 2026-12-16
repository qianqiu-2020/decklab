package stationapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPreviewUSBSerialConstraint(t *testing.T) {
	for _, tc := range []struct {
		name, supplied, observed string
		status                   int
	}{
		{"verified", serial, serial, 200},
		{"changed-board", serial, "OTHER", 200},
		{"missing-board", serial, "", 200},
		{"forbidden", serial, "", 403},
		{"stale-generation", serial, "", 409},
		{"pair-only", "", "", 0},
		{"cached-lease", "", serial, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var queries, posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/api/flash-capabilities" && tc.status != 0 {
					queries.Add(1)
					q := r.URL.Query()
					if q.Get("target_id") != taskID || q.Get("target_generation") != generation ||
						q.Get("serial") != tc.supplied || q.Has("serial") != (tc.supplied != "") {
						t.Error("capability query changed the caller's USB target")
					}
					w.WriteHeader(tc.status)
					json.NewEncoder(w).Encode(Object{"board_serial": tc.observed})
					return
				}
				posts.Add(1)
				var m Object
				if r.Method != "POST" || r.URL.Path != "/api/flash-plan" || json.NewDecoder(r.Body).Decode(&m) != nil ||
					m["target_id"] != taskID || m["target_generation"] != generation || str(m, "serial") != tc.supplied ||
					has(m, "serial") != (tc.supplied != "") || has(m, "execution_lease") != (tc.name == "cached-lease") {
					t.Error("unexpected preview request")
				}
				json.NewEncoder(w).Encode(Object{"task": Object{"id": taskID, "request_id": request, "kind": "flash-preview", "state": "running",
					"flash_targets": []Object{{"target_id": taskID, "generation": generation}}}})
			})
			target := Object{"target_id": taskID, "target_generation": generation}
			if tc.supplied != "" {
				target["serial"] = tc.supplied
			}
			if tc.name == "cached-lease" {
				key := s.operationKey(serial)
				release, err := s.server.writes.try(key)
				if err != nil {
					t.Fatal(err)
				}
				s.server.writes.save(key, heldLease{proof: Object{"id": "fixture"}, expires: s.server.writes.clock() + 60})
				release()
			}
			result, err := s.Flash(t.Context(), "preview_flash", Object{"target": target, "request_id": request, "artifact_id": taskID, "mode": "full", "binding_revision": 1})
			if queries.Load() > 1 || (queries.Load() == 1) != (tc.status != 0) {
				t.Fatalf("capability queries=%d", queries.Load())
			}
			if tc.status >= 400 || tc.supplied != "" && tc.supplied != tc.observed {
				var f *Failure
				if result != nil || posts.Load() != 0 || !errors.As(err, &f) ||
					tc.status >= 400 && f.Status != tc.status || tc.status == 200 && f.Detail["code"] != "usb-target-serial-mismatch" {
					t.Fatalf("posts=%d error=%v", posts.Load(), err)
				}
			} else if err != nil || posts.Load() != 1 || obj(result, "task")["id"] != taskID {
				t.Fatalf("posts=%d error=%v", posts.Load(), err)
			}
		})
	}
}

func TestUSBReplayReadsExactAttachmentOnly(t *testing.T) {
	for _, reason := range []string{"lost", "rejected", "truncated", "request", "generation", "id", "revision", "operation", "additional"} {
		t.Run(reason, func(t *testing.T) {
			var posts, gets atomic.Int32
			scope := flashScope{ID: taskID, Generation: generation, expectedSerial: serial}
			data := scope.fields()
			data["request_id"], data["revision"] = request, strings.Repeat("a", 64)
			session := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/flash-target" {
					posts.Add(1)
					switch reason {
					case "rejected":
						http.Error(w, "generation changed", 409)
					case "truncated":
						w.WriteHeader(http.StatusAccepted)
						_, _ = w.Write([]byte("{"))
					default:
						http.Error(w, "no reply", 502)
					}
					return
				}
				gets.Add(1)
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/api/task" || q.Get("request_id") != request ||
					q.Get("target_id") != taskID || q.Get("serial") != serial || q.Has("target_generation") {
					t.Error("lookup was not pinned to the original submission")
				}
				preset := Object{"revision": data["revision"]}
				scopeRow := Object{"target_id": taskID, "generation": generation}
				flash := Object{"operation": "fastboot-sequence", "fastboot_sequence": preset}
				task := Object{"state": "running", "id": taskID, "request_id": request, "flash": flash, "flash_targets": []Object{scopeRow}}
				switch reason {
				case "request":
					task["request_id"] = "another"
				case "generation":
					scopeRow["generation"] = taskID
				case "id":
					scopeRow["target_id"] = generation
				case "revision":
					preset["revision"] = "stale"
				case "operation":
					flash["operation"] = "eeprom-read"
				case "additional":
					task["flash_targets"] = []Object{scopeRow, scopeRow}
				}
				_ = json.NewEncoder(w).Encode(Object{"task": task})
			})
			receipt, err := session.submitUSB(t.Context(), scope, "fastboot-sequence", data)
			success := reason == "lost" || reason == "truncated"
			if (err == nil) != success || success && obj(receipt, "task")["id"] != taskID || !success && receipt != nil {
				t.Fatalf("invalid recovery: %v", err)
			}
			if posts.Load() != 1 || reason == "rejected" && gets.Load() != 0 || reason != "rejected" && gets.Load() != 1 {
				t.Fatalf("POST=%d lookup=%d", posts.Load(), gets.Load())
			}
		})
	}
}
