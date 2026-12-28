package stationapi

import (
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBootRequestExecutionLease(t *testing.T) {
	caps, err := Decode([]byte(strings.Replace(durable, "adb-command", "hardware-enter-download", 1)))
	if err != nil {
		t.Fatal(err)
	}
	caps["flashing"] = Object{"download_target_resolution_field": "resolve_flash_target"}
	explicit := Object{"id": taskID, "generation": json.Number("2"), "token": "explicit-fixture"}
	cached := Object{"id": generation, "generation": json.Number("1"), "token": "cached-fixture"}
	for _, tc := range []struct {
		name        string
		cache       bool
		proof, want Object
		reject      bool
	}{
		{"explicit", false, explicit, explicit, false},
		{"serial-driver", false, explicit, explicit, false},
		{"explicit overrides cache", true, explicit, explicit, false},
		{"rejected proof never retries with cache", true, explicit, explicit, true},
		{"cached", true, nil, cached, false},
		{"unclaimed", false, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, reads atomic.Int32
			revision := strings.Repeat("a", 64)
			hardware := Object{"wiring": Object{"revision": revision}}
			if tc.name == "serial-driver" {
				revision = strings.Repeat("b", 64)
				hardware["providers"] = Object{"enter-download": "serial-driver"}
				hardware["serial_drivers"] = []Object{
					{"revision": strings.Repeat("c", 64), "actions": []Object{{"id": "reset"}}},
					{"revision": revision, "actions": []Object{{"id": "enter-download"}}},
				}
			}
			board := Object{"key": "port", "connection_id": generation, "serial": serial}
			target := Object{"serial": serial, "target_id": taskID, "target_generation": generation}
			task := Object{"id": taskID, "request_id": request, "kind": "hardware-enter-download",
				"state": "completed", "targets": []Object{board}, "flash": Object{"resolve_flash_target": true},
				"result": Object{"flash_target": target}}
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				var out Object
				switch r.URL.Path {
				case "/api/devices":
					out = Object{"devices": []Object{board}}
				case "/api/task":
					if r.Method != "GET" || r.URL.Query().Get("request_id") != request {
						t.Error("wrong request lookup")
					}
					if reads.Add(1) == 1 {
						w.WriteHeader(404)
						return
					}
					out = Object{"task": task}
				case "/api/hardware":
					out = hardware
				case "/api/capabilities":
					out = caps
				case "/api/task-start":
					posts.Add(1)
					var data Object
					dec := json.NewDecoder(r.Body)
					dec.UseNumber()
					if r.Method != "POST" || dec.Decode(&data) != nil || data["request_id"] != request || data["wiring_revision"] != revision ||
						data["resolve_flash_target"] != true || has(data, "execution_lease") != (tc.want != nil) ||
						!maps.Equal(obj(data, "execution_lease"), tc.want) {
						t.Error("unexpected download admission or lease proof")
					}
					if tc.reject {
						w.WriteHeader(423)
						return
					}
					out = Object{"task": task}
				case "/api/flash-discover", "/api/log":
					out = Object{}
				default:
					t.Error("unexpected route", r.URL.Path)
					w.WriteHeader(400)
					return
				}
				_ = json.NewEncoder(w).Encode(out)
			})
			if tc.cache {
				key := s.operationKey(serial)
				w := &s.server.writes
				unlock, err := w.try(key)
				if err != nil {
					t.Fatal(err)
				}
				w.save(key, heldLease{proof: cached, expires: w.clock() + 3600})
				unlock()
			}
			args := Object{"device": serial, "request_id": request, "wait_seconds": json.Number("0")}
			if tc.proof != nil {
				args["execution_lease"] = tc.proof
			}
			result, err := s.Flash(t.Context(), "reboot_to_bootrom", args)
			if posts.Load() != 1 || reads.Load() != 1 || (err != nil) != tc.reject {
				t.Fatalf("unexpected submission: posts=%d reads=%d err=%v", posts.Load(), reads.Load(), err)
			}
			if tc.reject {
				return
			}
			if result["ok"] != true || result["task_id"] != taskID || has(result, "execution_lease") {
				t.Fatal("invalid public download receipt")
			}
			delete(args, "execution_lease")
			replay, err := s.Flash(t.Context(), "reboot_to_bootrom", args)
			if err != nil || replay["task_id"] != taskID || posts.Load() != 1 || reads.Load() != 2 {
				t.Fatal("repeated request must only read the original task")
			}
		})
	}
}

func TestStageRequiresOrderedBanners(t *testing.T) {
	rom := "2026-01-01T10:13:17.090  \x00ROM: usb download handler"
	linux := "[ 0.00] Linux version 6.10"
	for _, tt := range []struct {
		mode, stage, basis string
		logs               []string
	}{
		{"", "unknown", "none", []string{"echo Welcome to Linux", "U-Boot 2025.01 getvar version"}},
		{"", "linux", "serial-log", []string{"board login: "}},
		{"loader", "uboot-download", "usb", []string{rom, linux}},
		{"bootrom", "bootrom", "usb+serial-log", []string{linux, rom}},
		{"bootrom", "spl", "serial-log", []string{rom, "DDR training consume 2 s"}},
		{"loader", "spl", "usb+serial-log", []string{"U-Boot SPL 2025.06"}},
		{"loader", "linux", "serial-log", []string{rom, "U-Boot 2025.02", linux}},
	} {
		rows := []any{}
		for _, s := range tt.logs {
			rows = append(rows, Object{"text": s})
		}
		usb := Object{}
		ev := Object{"usb_targets": []any{usb}}
		st, b := stageEvidence(tt.mode, rows, ev)
		stale := tt.mode != "" && tt.basis == "serial-log"
		if st != tt.stage || b != tt.basis || (usb["stale"] == true) != stale || len(tt.logs) > 3 && len(ev["serial_tail"].([]string)) != 3 {
			t.Errorf("%+v got %s %s %v", tt, st, b, ev)
		}
	}
	if len([]rune(shortLine(strings.Repeat("测", 401)))) != 400 {
		t.Fatal("truncated a codepoint")
	}
}

func TestRepeatedBootRequestNeverResubmits(t *testing.T) {
	for _, state := range []string{"completed", "running", "changed", "unrelated", "unavailable", "swapped", "failed"} {
		t.Run(state, func(t *testing.T) {
			var posts atomic.Int32
			s := httpStation(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					posts.Add(1)
					w.WriteHeader(500)
					return
				}
				var out Object
				switch r.URL.Path {
				case "/api/devices":
					out = Object{"devices": []Object{{"key": "port", "connection_id": generation, "serial": serial}}}
				case "/api/task":
					if state == "unavailable" {
						w.WriteHeader(503)
						return
					}
					a := Object{"serial": serial, "connection_id": generation}
					target := Object{"serial": serial, "target_id": taskID, "target_generation": generation}
					task := Object{"id": taskID, "request_id": request, "kind": "hardware-enter-download", "state": "completed", "targets": []Object{a}, "flash": Object{"resolve_flash_target": true}, "result": Object{"flash_target": target}}
					switch state {
					case "changed":
						a["connection_id"] = taskID
					case "unrelated":
						task["kind"] = "serial-command"
					case "swapped":
						target["serial"] = "other"
					case "running", "failed":
						task["state"] = state
						delete(task, "result")
					}
					out = Object{"task": task}
				case "/api/flash-discover":
					out = Object{"targets": []Object{{"serial": "unrelated", "mode": "bootrom"}, {"serial": serial, "mode": "fastboot"}}}
				case "/api/log":
					out = Object{"lines": []Object{{"text": "U-Boot SPL 2024.09"}}}
				default:
					t.Error("unexpected route", r.URL.Path)
					w.WriteHeader(400)
					return
				}
				_ = json.NewEncoder(w).Encode(out)
			})
			res, e := s.Flash(t.Context(), "reboot_to_bootrom", Object{"device": serial, "request_id": request, "wait_seconds": json.Number("0")})
			if posts.Load() != 0 {
				t.Fatal("posted a repeated request")
			}
			switch state {
			case "completed", "running", "failed":
				if e != nil || res["stage"] != "spl" || res["ok"] != (state == "completed") || res["timed_out"] != (state == "running") {
					t.Fatalf("%v %v", res, e)
				}
			default:
				if e == nil {
					t.Fatal("used invalid receipt")
				}
			}
		})
	}
}
