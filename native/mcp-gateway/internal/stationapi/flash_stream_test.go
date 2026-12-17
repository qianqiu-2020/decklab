package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestStreamConfirmation(t *testing.T) {
	const link = "https://images.example.test/package.tar"
	cases := []string{"confirmed", "wrong-generation", "original", "malformed", "other-url", "wrong-media", "other-confirmation", "stale", "lost", "prepared", "layout",
		"k1-active", "k1-physical", "k1-nor", "k1-missing-list", "k1-exact-wrong-id", "k1-exact-old-loader", "k1-exact-active",
		"k1-exact-unrequested-nor", "k1-exact-missing-nor", "k1-exact-no-proof", "k1-exact-nor-disk"}
	// Both chips use the same MCP confirmation for all three media choices.
	for _, chip := range []string{"k1", "k3"} {
		cases = append(cases, chip+"-exact", chip+"-exact-firmware", chip+"-exact-both")
	}
	for _, reason := range cases {
		t.Run(reason, func(t *testing.T) {
			chip, scenario, _ := strings.Cut(reason, "-")
			exact := scenario == "exact" || scenario == "exact-both" || scenario == "exact-firmware"
			withSerial := exact || reason == "lost"
			id := strings.Repeat("3", 24)
			old := strings.Repeat("2", 24)
			disk := "mmc:1"
			if chip == "k1" {
				disk = "active"
				if strings.HasPrefix(scenario, "exact") {
					disk = "mmc:2"
				}
			} else if chip == "k3" {
				disk = "nvme:0"
			}
			media := []string{"system"}
			switch scenario {
			case "exact-both", "exact-unrequested-nor", "exact-missing-nor":
				media = append(media, "nor")
			case "exact-firmware", "exact-no-proof", "exact-nor-disk":
				media, disk = []string{"nor"}, "auto"
			}
			var gets, posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if withSerial && r.Method == "GET" {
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
					p := Object{"target_id": taskID, "target_generation": generation, "source_url": link, "source_sha256": "", "system_storage": disk, "memory_budget": 1 << 30, "reset_after": false, "verify_archive": true, "media": media}
					d := Object{"operation": "stream-prepare", "prepared_loader_observed": true, "prepared_target_generation": generation, "target_generation": old}
					if strings.HasPrefix(scenario, "exact") {
						d["bootrom_chip"] = chip
						if chip == "k1" {
							d["prepared_k1_disk_loader"] = reason != "k1-exact-no-proof" && reason != "k1-exact-old-loader"
						}
						d["request_serial"], p["serial"] = serial, serial
						d["stream_options"] = Object{"media": media}
						if reason == "k1-exact-unrequested-nor" {
							d["stream_options"] = Object{"media": []string{"system"}}
						}
						if reason == "k1-exact-missing-nor" {
							p["media"] = []string{"system"}
						}
						if reason == "k1-exact-nor-disk" {
							p["system_storage"] = "mmc:2"
						}
					}
					if disk == "mmc:2" {
						d["prepared_system_storage"] = disk
						d["storage_inventory"] = Object{"inventory_scope": "physical", "read_only": true, "default_storage": "",
							"full_backup": false, "boot_priority_editable": false, "versions_supported": false, "metadata_bytes_read": 0,
							"storages": []Object{{"id": disk, "media_type": "emmc", "state": "layout-unavailable", "read_only": true,
								"verify": false, "size": 16 << 30, "sector_size": 512, "capacity_verified": true,
								"capacity_source": "block-count", "partitions": []any{}}}}
						if reason == "k1-exact-wrong-id" {
							d["prepared_system_storage"] = "mmc:1"
						}
						if reason == "k1-exact-active" {
							p["system_storage"] = "active"
						}
					}
					if disk == "active" {
						d["bootrom_chip"] = "k1"
						d["storage_inventory"] = Object{"inventory_scope": "physical", "read_only": true, "default_storage": "", "storages": []Object{{"id": "mmc:2"}}}
						switch reason {
						case "k1-physical":
							p["system_storage"] = "mmc:2"
						case "k1-nor":
							p["media"] = []string{"system", "nor"}
						case "k1-missing-list":
							delete(d, "storage_inventory")
						}
					}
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
					if reason != "layout" && reason != "prepared" && (m["prepared_stream_from"] != id || m["url"] != link || m["system_storage"] != disk || m["reset_after"] != false || m["memory_budget"] != float64(1<<30)) {
						t.Error("changed original options")
					}
					if reason == "prepared" && (m["prepare_only"] != true || m["binding_revision"] != float64(1)) {
						t.Error("missing preparation only")
					}
					if exact {
						got, _ := json.Marshal(m["media"])
						want, _ := json.Marshal(media)
						if string(got) != string(want) {
							t.Error("media changed during confirmation")
						}
					}
					if reason == "layout" && (m["url"] != nil || m["builtin_layout_from"] != id) {
						t.Error("unexpected layout input")
					}
					if withSerial && m["serial"] != serial {
						t.Error("stream confirmation lost its verified board")
					}
					if reason == "lost" {
						http.Error(w, "no reply", 502)
						return
					}
				} else if r.URL.Query().Get("request_id") != request || r.URL.Query().Get("target_id") != taskID {
					t.Error("wrong recovery")
				}
				f := Object{"source_url": link, "source_sha256": "", "media": []string{"system"}, "reset_after": false, "system_storage": disk, "memory_budget": 1 << 30, "verify_archive": true, "operation": "stream", "prepared_stream_from": id}
				task := Object{"kind": "flash", "request_id": request, "state": "running", "id": strings.Repeat("b", 24), "flash_targets": []Object{{"target_id": taskID, "generation": generation}}}
				f["media"] = media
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
			if withSerial {
				obj(m, "target")["serial"] = serial
			}
			switch reason {
			case "prepared":
				name = "prepare_stream_flash"
				m["url"], m["binding_revision"], m["reset_after"], m["system_storage"], m["verify_archive"] = link, 1, false, "mmc:1", true
			case "layout":
				name = "confirm_stream_flash_layout"
				m["layout_sha256"] = strings.Repeat("c", 64)
			}
			_, e := s.Flash(t.Context(), name, m)
			ok := reason == "confirmed" || reason == "prepared" || reason == "layout" || reason == "lost" || reason == "k1-active" || exact
			if (e == nil) != ok || posts.Load() > 1 || ok && posts.Load() != 1 || name == "confirm_prepared_stream_flash" && gets.Load() != 1 {
				t.Fatalf("posts %d gets %d error %v", posts.Load(), gets.Load(), e)
			}
			if (reason == "wrong-generation" || reason == "original" || reason == "malformed" || reason == "stale" || strings.HasPrefix(reason, "k1-") && !ok) && posts.Load() != 0 {
				t.Fatal("invalid preparation posted")
			}
		})
	}
}
