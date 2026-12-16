package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStreamConfirmation(t *testing.T) {
	const link = "https://images.example.test/k3/package.tar"
	for _, reason := range []string{"confirmed", "wrong-generation", "original", "malformed", "other-url", "wrong-media", "other-confirmation", "stale", "lost", "prepared", "layout"} {
		t.Run(reason, func(t *testing.T) {
			id := strings.Repeat("3", 24)
			old := strings.Repeat("2", 24)
			var gets, posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if reason == "lost" && r.Method == "GET" {
					q := r.URL.Query()
					if q.Get("serial") != serial || q.Get("target_id") != taskID {
						t.Error("stream query lost its verified board")
					}
					if r.URL.Path == "/api/flash-capabilities" {
						_ = json.NewEncoder(w).Encode(Object{"board_serial": serial})
						return
					}
					if q.Has("target_generation") {
						t.Error("receipt lookup requires the original task, not a live generation")
					}
				}
				if r.Method == "GET" && r.URL.Query().Get("id") == id {
					gets.Add(1)
					p := Object{"target_id": taskID, "target_generation": generation, "source_url": link, "source_sha256": "", "system_storage": "mmc:1", "memory_budget": 1 << 30, "reset_after": false, "verify_archive": true, "media": []string{"system"}}
					d := Object{"operation": "stream-prepare", "prepared_loader_observed": true, "prepared_target_generation": generation, "target_generation": old}
					if reason == "wrong-generation" {
						p["target_generation"] = old
					}
					if reason == "lost" {
						p["serial"] = serial
					}
					if reason == "original" {
						d["target_generation"] = generation
					}
					if reason == "malformed" {
						delete(p, "media")
					}
					if reason == "stale" {
						d["recovery_required"] = true
					}
					_ = json.NewEncoder(w).Encode(Object{"task": Object{"id": id, "kind": "flash-preview", "state": "completed", "flash": d, "result": Object{"write_result": "not-started", "stream_preparation": p}}})
					return
				}
				if r.Method == "POST" {
					posts.Add(1)
					var m Object
					if r.URL.Path != "/api/flash-stream" || json.NewDecoder(r.Body).Decode(&m) != nil || m["target_generation"] != generation || m["request_id"] != request {
						t.Error("wrong stream route or attachment")
					}
					if reason != "layout" && reason != "prepared" && (m["prepared_stream_from"] != id || m["url"] != link || m["system_storage"] != "mmc:1" || m["reset_after"] != false || m["memory_budget"] != float64(1<<30)) {
						t.Error("changed original options")
					}
					if reason == "prepared" && (m["prepare_only"] != true || m["binding_revision"] != float64(1)) {
						t.Error("missing preparation only")
					}
					if reason == "layout" && (m["url"] != nil || m["builtin_layout_from"] != id) {
						t.Error("unexpected layout input")
					}
					if reason == "lost" {
						if m["serial"] != serial {
							t.Error("stream confirmation lost its verified board")
						}
						http.Error(w, "no reply", 502)
						return
					}
				} else if r.URL.Query().Get("request_id") != request || r.URL.Query().Get("target_id") != taskID {
					t.Error("wrong recovery")
				}
				f := Object{"source_url": link, "source_sha256": "", "media": []string{"system"}, "reset_after": false, "system_storage": "mmc:1", "memory_budget": 1 << 30, "verify_archive": true, "operation": "stream", "prepared_stream_from": id}
				task := Object{"kind": "flash", "request_id": request, "state": "running", "id": strings.Repeat("b", 24), "flash_targets": []Object{{"target_id": taskID, "generation": generation}}}
				switch reason {
				case "other-url":
					f["source_url"] = "https://images.example.test/k3/other.tar"
				case "other-confirmation":
					f["prepared_stream_from"] = old
				case "wrong-media":
					f["media"] = []string{"nor"}
				case "prepared":
					task["kind"] = "flash-preview"
					delete(f, "prepared_stream_from")
					f = Object{"operation": "stream-prepare", "stream_options": f}
				case "layout":
					f = Object{"operation": "stream", "builtin_layout_from": id, "source_sha256": strings.Repeat("c", 64)}
				}
				task["flash"] = f
				_ = json.NewEncoder(w).Encode(Object{"task": task})
			})
			m := Object{"task_id": id, "request_id": request, "target": Object{"target_id": taskID, "target_generation": generation}}
			name := "confirm_prepared_stream_flash"
			switch reason {
			case "lost":
				obj(m, "target")["serial"] = serial
			case "prepared":
				name = "prepare_stream_flash"
				m["url"], m["binding_revision"], m["reset_after"], m["system_storage"], m["verify_archive"] = link, 1, false, "mmc:1", true
			case "layout":
				name = "confirm_stream_flash_layout"
				m["layout_sha256"] = strings.Repeat("c", 64)
			}
			_, e := s.Flash(t.Context(), name, m)
			ok := reason == "confirmed" || reason == "prepared" || reason == "layout" || reason == "lost"
			if (e == nil) != ok || posts.Load() > 1 || ok && posts.Load() != 1 || name == "confirm_prepared_stream_flash" && gets.Load() != 1 {
				t.Fatalf("posts %d gets %d error %v", posts.Load(), gets.Load(), e)
			}
			if (reason == "wrong-generation" || reason == "original" || reason == "malformed" || reason == "stale") && posts.Load() != 0 {
				t.Fatal("invalid preparation posted")
			}
		})
	}
}
