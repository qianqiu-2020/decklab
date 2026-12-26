package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCardToolsRequireMatchingCapabilityAndOriginalRequest(t *testing.T) {
	for _, tool := range []string{"inspect_flash_disks", "preview_flash"} {
		for _, state := range []string{"missing-serial", "no-support", "denied", "another-board", "bad-options", "lost", "verified-preview", "other-policy", "other-intent", "wrong-serial", "stale-generation", "other-attachment"} {
			t.Run(tool+"/"+state, func(t *testing.T) {
				if tool != "preview_flash" && (state == "verified-preview" || state == "other-policy") {
					return
				}
				policy := "none"
				var probes, posts, reads atomic.Int32
				disk := strings.Repeat("c", 64)
				action := Object{"target_id": taskID, "target_generation": generation, "serial": serial}
				if state == "missing-serial" {
					delete(action, "serial")
				}
				args := Object{"target": action, "request_id": request, "binding_revision": 1}
				preview := tool == "preview_flash"
				if preview {
					args["mode"], args["media_id"], args["artifact_id"], args["target_storage"] = "production-card", disk, taskID, "usb:1"
					if state == "verified-preview" || state == "other-policy" {
						policy = "required"
						args["verify"] = policy
					}
					if state == "bad-options" {
						args["reset_after"] = true
					}
				} else {
					args["removable"] = true
					if state == "bad-options" {
						args["include_versions"] = true
					}
				}
				s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/flash-capabilities":
						probes.Add(1)
						q := r.URL.Query()
						if r.Method != "GET" || q.Get("target_id") != taskID || q.Get("target_generation") != generation || q.Get("serial") != serial {
							t.Error("USB preflight was not bound to the specified board")
						}
						if state == "denied" {
							http.Error(w, "denied", 403)
							return
						}
						cap := Object{"board_serial": serial}
						if state == "another-board" {
							cap["board_serial"] = "ANOTHER"
						}
						if state != "no-support" {
							cap["removable_media_supported"] = true
						}
						_ = json.NewEncoder(w).Encode(cap)
					case "/api/flash-plan", "/api/task-start":
						posts.Add(1)
						var m Object
						if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&m) != nil || m["request_id"] != request || m["target_id"] != taskID ||
							m["target_generation"] != generation || m["serial"] != serial || m["connection_id"] != nil || m["binding_revision"] != float64(1) {
							t.Error("incorrect USB submission")
						}
						if preview {
							if r.URL.Path != "/api/flash-plan" || m["mode"] != "production-card" || m["media_id"] != disk || m["verify"] != policy || m["target_storage"] != "usb:1" || m["artifact_id"] != taskID {
								t.Error("preview did not pin archive, verification and card")
							}
						} else if r.URL.Path != "/api/task-start" || m["kind"] != "nor-backup" || m["read_system"] != true || m["removable"] != true || m["inventory_only"] != true || m["include_versions"] == true {
							t.Error("changed inventory request")
						}
						http.Error(w, "lost reply", 502)
					case "/api/task":
						reads.Add(1)
						q := r.URL.Query()
						if r.Method != "GET" || q.Get("request_id") != request || q.Get("target_id") != taskID || q.Get("serial") != serial || q.Has("target_generation") {
							t.Error("lookup lost original request scope")
						}
						binding := Object{"target_id": taskID, "generation": generation}
						details := Object{"request_serial": serial}
						task := Object{"request_id": request, "state": "running", "id": taskID, "flash_targets": []Object{binding}, "flash": details}
						if preview {
							task["kind"] = "flash-preview"
							details["preview_intent"] = Object{"mode": "production-card", "media_id": disk, "verify": policy, "target_storage": "usb:1", "artifact_id": taskID}
							if state == "other-policy" {
								obj(details, "preview_intent")["verify"] = "none"
							}
							if state == "other-intent" {
								obj(details, "preview_intent")["mode"] = "boot-card"
							}
						} else {
							task["kind"] = "flash"
							details["operation"], details["storage_inventory_only"], details["removable"] = "storage-inventory", true, state != "other-intent"
						}
						switch state {
						case "wrong-serial":
							details["request_serial"] = "ANOTHER"
						case "stale-generation":
							binding["generation"] = taskID
						case "other-attachment":
							binding["target_id"] = generation
						}
						_ = json.NewEncoder(w).Encode(Object{"task": task})
					default:
						t.Errorf("unexpected endpoint %s", r.URL.Path)
						http.Error(w, "not found", 404)
					}
				})
				result, e := s.Flash(t.Context(), tool, args)
				accepted := state == "lost" || state == "verified-preview"
				if (e == nil) != accepted || (result != nil) != accepted {
					t.Fatalf("unexpected receipt %v, error %v", result, e)
				}
				var count int32
				switch state {
				case "lost", "verified-preview", "other-policy", "other-intent", "wrong-serial", "stale-generation", "other-attachment":
					count = 1
				}
				if posts.Load() != count || reads.Load() != count || probes.Load() > 1 || (probes.Load() == 0) != (state == "missing-serial") {
					t.Fatalf("probes=%d posts=%d reads=%d", probes.Load(), posts.Load(), reads.Load())
				}
			})
		}
	}
}
