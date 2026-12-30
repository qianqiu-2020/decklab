//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

func TestUSBOnlyControllerAdmission(t *testing.T) {
	const board = "BOARD-1"
	const entity = "button.demo_board_0_fastboot_mode"
	for _, tc := range []struct{ name, denial string }{
		{"missing", "串口控制器未连接"},
		{"command", "槽位控制器"},
		{"requires-console", "在线串口"},
		{"suspended", "串口控制器未连接"},
		{"unverified", "身份未核实"},
		{"swapped", "另一块控制器，请核对槽位并重新绑定"},
		{"network", ""},
		{"dual", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := apiStation(t, false)
			var issued atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/states/" + entity:
					json.NewEncoder(w).Encode(object{"entity_id": entity, "state": "ready"})
				case "POST /api/services/button/press":
					var data object
					if json.NewDecoder(r.Body).Decode(&data) != nil || data["entity_id"] != entity {
						t.Error("unexpected slot")
					}
					issued.Add(1)
					json.NewEncoder(w).Encode([]object{})
				default:
					t.Error("unexpected controller request")
					w.WriteHeader(404)
				}
			}))
			defer server.Close()
			slot := object{"serial": board, "area": "lab", "name": "demo", "allow_agent": false, "entities": object{"enter-download": entity}}
			doc := object{"home_assistant": object{server.URL: object{"secret_token": "demo-fixture", "slots": object{"demo/0": slot}}}}
			esp := object{"provider": espProvider, "controller_key": "control", "controller_identity": "fixture", "allow_agent": false, "slot": 0}
			switch tc.name {
			case "command", "requires-console":
				args := []any{filepath.Join(t.TempDir(), "helper")}
				if tc.name == "command" {
					delete(doc, "home_assistant")
				} else {
					args = append(args, "{port}")
					slot["entities"] = object{"reset": "button.demo_board_0_reset"}
				}
				doc["boards"] = object{board: object{"enter-download": object{"argv": args}}}
			case "network":
				// Only the network slot is bound.
			default:
				doc["boards"] = object{board: object{"control": esp}}
				switch tc.name {
				case "missing":
					delete(doc, "home_assistant")
				case "suspended":
					slot["suspended_on"] = "previous"
				case "unverified", "swapped":
					port, a := f.consolePort(t, "control", "usb-power")
					if tc.name == "swapped" {
						port.feed(t, help)
						awaitBytes(t, a, help)
					}
					esp["controller_key"] = a.key()
				}
			}
			if err := validateWiring(doc); err != nil {
				t.Fatal(err)
			}
			f.s.wiring.Store(&doc)
			f.s.config.Flash = func(_ context.Context, op string, q object, _ stationflash.EventSink) (object, error) {
				if op != "discover" {
					t.Errorf("unexpected operation %s", op)
				}
				address, serial := 23, ""
				if issued.Load() != 0 {
					address = 42
				}
				if q["probe"] == true {
					serial = board
				}
				return singleUSB(testUSB(address, serial)), nil
			}
			f.call(t, "flash-target", usbParams(f.discoverOne(t)), 200)
			if err := os.Remove(filepath.Join(f.s.config.Directory, f.v.port.Key)); err != nil {
				t.Fatal(err)
			}
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			args := object{"serial": board, "client_id": "tab-one", "request_id": randomID()}
			if tc.denial != "" {
				result := f.call(t, "usb-download-resolve", args, 409)
				if !strings.Contains(text(result, "error"), tc.denial) || result["task"] != nil || issued.Load() != 0 {
					t.Fatalf("unexpected refusal: %v", result)
				}
				f.call(t, "task?request_id="+text(args, "request_id"), nil, 404)
				return
			}
			result := f.call(t, "usb-download-resolve", args, 202)
			task := f.waitJob(t, text(child(result, "task"), "id"))
			if task["state"] != "completed" || task["outcome"] != "observed" || issued.Load() != 1 ||
				child(task, "result", "flash_target")["serial"] != board {
				t.Fatalf("unexpected network download: %v", task)
			}
		})
	}
}
