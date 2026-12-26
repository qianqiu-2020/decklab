package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestCardToolAbsentCapability(t *testing.T) {
	type doc = map[string]any
	call := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/flash-capabilities" {
			t.Errorf("unexpected request to %s", r.URL.Path)
		}
		json.NewEncoder(w).Encode(doc{"board_serial": "BOARD-1", "storage_inventory_supported": true})
	})
	raw, _ := call("inspect_flash_disks", doc{"removable": true, "target": doc{"target_id": strings.Repeat("a", 24), "target_generation": strings.Repeat("b", 24), "serial": "BOARD-1"}, "binding_revision": 1, "request_id": "card-rejected"}, nil, true)
	err := decodeTestReceipt(t, raw)
	if err["code"] != "removable-media-unavailable" || !strings.Contains(raw, "Never substitute an internal disk") {
		t.Error(raw)
	}
}

// Exercise the installed MCP schema, JSON-RPC dispatcher and read-only
// recovery with neither a device directory entry nor a serial connection.
func TestUSBCardMCPReceipts(t *testing.T) {
	type doc = map[string]any
	const board = "BOARD-1"
	targetID, generation := strings.Repeat("a", 24), strings.Repeat("b", 24)
	plan, media := strings.Repeat("c", 24), strings.Repeat("d", 64)
	request := "card-request"
	target := doc{"target_id": targetID, "target_generation": generation, "serial": board}
	for _, test := range []struct{ tool, mode, mismatch string }{
		{"inspect_flash_disks", "", ""},
		{"preview_flash", "boot-card", ""},
		{"preview_flash", "production-card", ""},
		{"start_flash", "production-card", ""},
		{"start_flash", "boot-card", "request_serial"},
		{"start_flash", "boot-card", "board_serial"},
		{"start_flash", "production-card", "target_id"},
		{"start_flash", "production-card", "target_generation"},
		{"start_flash", "production-card", "id"},
		{"start_flash", "boot-card", "target_storage"},
		{"start_flash", "boot-card", "media_id"},
		{"start_flash", "boot-card", "mode"},
		{"start_flash", "production-card", "verify"},
		{"start_flash", "boot-card", "physical_storage"},
		{"start_flash", "boot-card", "result.media"},
		{"start_flash", "production-card", "result.plan_id"},
		{"start_flash", "production-card", "result.mode"},
		{"start_flash", "production-card", "result.artifact_sha256"},
		{"start_flash", "production-card", "result.verified_bytes"},
		{"start_flash", "production-card", "result.verify_result"},
		{"start_flash", "boot-card", ""},
	} {
		t.Run(test.tool+"/"+test.mode+"/"+test.mismatch, func(t *testing.T) {
			args := doc{"target": target, "binding_revision": 1, "request_id": request}
			kind, path := "flash", "/api/task-start"
			flash := doc{"request_serial": board, "target_id": targetID, "target_generation": generation}
			switch test.tool {
			case "inspect_flash_disks":
				args["removable"] = true
				flash["operation"], flash["removable"], flash["storage_inventory_only"] = "storage-inventory", true, true
			case "preview_flash":
				kind, path = "flash-preview", "/api/flash-plan"
				intent := doc{"mode": test.mode, "verify": "required", "artifact_id": plan, "media_id": media, "target_storage": "usb:2"}
				for k, v := range intent {
					args[k] = v
				}
				flash["preview_intent"] = intent
			case "start_flash":
				args["plan_id"] = plan
				p := doc{"id": plan, "board_serial": board, "target_generation": generation, "target_id": targetID, "mode": test.mode, "media_id": media, "target_storage": "usb:2", "physical_storage": "usb:2", "image_type": "card", "ready": true, "write_layout": true, "total_bytes": 2048, "verify": "required",
					"artifact": doc{"sha256": strings.Repeat("6", 64)},
					"media":    doc{"id": "usb:2", "kind": "usb", "size": int64(8) << 30, "sector_size": 512, "capacity_verified": true, "usb_hint": "1209:7abc/9Ab1", "media_id": media}}
				flash["plan_id"], flash["binding_revision"], flash["plan"] = plan, 1, p
				if test.mismatch == "request_serial" {
					flash["request_serial"] = "BOARD-2"
				} else if test.mismatch != "" && !strings.HasPrefix(test.mismatch, "result.") {
					p[test.mismatch] = "other"
				}
			}
			var posts, reads atomic.Int32
			call := receiptProbe(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/flash-capabilities":
					json.NewEncoder(w).Encode(doc{"board_serial": board, "removable_media_supported": true})
				case path:
					posts.Add(1)
					var q doc
					if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || q["target_id"] != targetID || q["target_generation"] != generation || q["serial"] != board || q["request_id"] != request || q["connection_id"] != nil {
						t.Error("unbound USB request")
					}
					for k, v := range args {
						if k != "binding_revision" && k != "target" && q[k] != v {
							t.Errorf("missing %s in %s", k, test.tool)
						}
					}
					http.Error(w, "lost acknowledgement", 502)
				case "/api/task":
					reads.Add(1)
					q := r.URL.Query()
					if r.Method != "GET" || q.Get("request_id") != request || q.Get("target_id") != targetID || q.Get("serial") != board {
						t.Error("unbound request lookup")
					}
					task := doc{"id": strings.Repeat("e", 24), "kind": kind, "request_id": request, "state": "running", "flash": flash,
						"flash_targets": []doc{{"target_id": targetID, "generation": generation}}}
					if test.tool == "start_flash" && (test.mode == "boot-card" || strings.HasPrefix(test.mismatch, "result.")) {
						c := doc{"mode": test.mode, "media": flash["plan"].(doc)["media"], "artifact_sha256": strings.Repeat("6", 64), "board_serial": board, "target_generation": generation, "verified_bytes": 2048}
						result := doc{"ok": true, "plan_id": plan, "media_result": c, "verify_result": "verified", "write_result": "completed", "boot_result": "not-requested", "written_bytes": 2048, "verified_bytes": 2048}
						if key, change := strings.CutPrefix(test.mismatch, "result."); change {
							if _, inResult := result[key]; inResult {
								result[key] = "bad"
							} else {
								c[key] = "bad"
							}
						}
						task["state"], task["result"] = "completed", result
					}
					json.NewEncoder(w).Encode(doc{"task": task})
				default:
					t.Errorf("unexpected path %s", r.URL.Path)
				}
			})
			raw, _ := call(test.tool, args, nil, test.mismatch != "")
			if posts.Load() != 1 || reads.Load() != 1 || test.mismatch == "" && !strings.Contains(raw, request) {
				t.Errorf("expected one submission and one confirmed lookup, got %d/%d", posts.Load(), reads.Load())
			}
		})
	}
}
