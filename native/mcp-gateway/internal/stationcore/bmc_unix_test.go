//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationboard"
)

func managementFile(t *testing.T, data string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "private.json")
	if e := os.WriteFile(path, []byte(data), 0600); e != nil {
		t.Fatal(e)
	}
	return path
}
func managementCredentials(t *testing.T) string {
	data, _ := json.Marshal(object{"username": "fixture", "password": randomID()})
	return managementFile(t, string(data))
}
func managementTarget(t *testing.T, f *apiFixture, serial string, config object) {
	t.Helper()
	doc := object{"boards": object{serial: object{"control": config}}}
	f.s.wiring.Store(&doc)
	if e := f.s.validateManagement(); e != nil {
		t.Fatal(e)
	}
}
func managementPoll(t *testing.T, f *apiFixture) {
	t.Helper()
	f.s.pollManagement(t.Context())
	for until := time.Now().Add(3 * time.Second); time.Now().Before(until); {
		f.s.management.mu.Lock()
		pending := len(f.s.management.polling)
		f.s.management.mu.Unlock()
		if pending == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("management inspection did not finish")
}
func managedReset(t *testing.T, f *apiFixture, serial string) object {
	t.Helper()
	v, e := f.s.selectView("", serial, "")
	if e != nil {
		t.Fatal(e)
	}
	args := object{"request_id": randomID(), "kind": "hardware-reset", "client_id": "panel", "serial": serial, "connection_id": v.connection()}
	task := child(f.call(t, "task-start", args, 202), "task")
	id := text(task, "id")
	result := f.waitJob(t, id)
	if again := child(f.call(t, "task-start", args, 202), "task"); again["id"] != id {
		t.Fatal("request replay submitted twice")
	}
	return result
}

func TestManagedBoardBMC(t *testing.T) {
	for _, variant := range []string{"approved", "stale", "lost", "inventory"} {
		t.Run(variant, func(t *testing.T) {
			f := apiStation(t, false)
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/login":
					fmt.Fprintf(w, `{"code":0,"data":{"access_token":%q}}`, randomID())
				case "GET /api/v1/devices/name/node":
					index := 2
					if variant == "stale" {
						index++
					}
					fmt.Fprintf(w, `{"code":0,"data":{"name":"node","module_index":%d,"adb_port":"usb:1-2","serial":"BOARD-2","status":"offline"}}`, index)
				case "POST /api/v1/openbmc/devices/node/reset":
					calls.Add(1)
					if variant == "lost" {
						w.WriteHeader(503)
						io.WriteString(w, "private-reply")
						return
					}
					io.WriteString(w, `{"code":0}`)
				default:
					t.Error("unexpected request")
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			serial := "BOARD-1"
			cfg := object{"provider": "bmc", "url": srv.URL, "board": "node", "module_index": 2, "usb_port": "1-2", "credentials_file": managementCredentials(t), "actions": []any{"reset"}}
			if variant == "inventory" {
				serial = "BOARD-2"
				cfg["observe_only"] = true
				delete(cfg, "actions")
			}
			managementTarget(t, f, serial, cfg)
			managementPoll(t, f)
			data := f.call(t, "hardware?serial="+serial, nil, 200)
			if child(data, "management")["identity_verified"] != (variant != "stale") {
				t.Fatal("unexpected mapping state")
			}
			if len(f.s.boardControls(serial, "agent")) != 0 {
				t.Fatal("agent granted controls")
			}
			if variant == "inventory" {
				v, e := f.s.selectView("", serial, "")
				if e != nil || v.live() || v.b.info["identity_status"] != "provisional" || len(f.s.boardControls(serial, "web")) != 0 {
					t.Fatal("inventory observation promoted to active board")
				}
				if _, e = f.s.route(serial, "web", "reset"); e == nil {
					t.Fatal("read-only action permitted")
				}
				f.call(t, "input-claim", object{"scope": "board", "serial": serial, "client_id": "panel", "connection_id": v.connection()}, 409)
				row := object{}
				f.s.managementLinks(v, row)
				if row["management"] != nil || child(row, "management_observation")["source"] != "bmc-inventory" {
					t.Fatal("inventory leaked allocatable management state")
				}
				return
			}
			receipt := managedReset(t, f, serial)
			expected := map[string]string{"stale": "not-issued", "approved": "acknowledged", "lost": "unknown"}[variant]
			if receipt["outcome"] != expected || calls.Load() != map[bool]int32{true: 0, false: 1}[variant == "stale"] {
				t.Fatalf("outcome=%v error=%v calls=%d", receipt["outcome"], receipt["error"], calls.Load())
			}
			raw, _ := json.Marshal([]object{receipt, data})
			if strings.Contains(string(raw), srv.URL) || strings.Contains(string(raw), "private-reply") {
				t.Fatal("private details exposed")
			}
		})
	}
}

func TestManagedBoardRedfish(t *testing.T) {
	f := apiStation(t, false)
	var sent atomic.Int32
	var replaced atomic.Bool
	const uuid = "01234567-abcd-4321-a987-123456789abc"
	const path = "/redfish/v1/Systems/server"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET " + path:
			id := uuid
			if replaced.Load() {
				id = "changed"
			}
			json.NewEncoder(w).Encode(object{"@odata.id": path, "Id": "server", "UUID": id, "PowerState": "Off", "Actions": object{"#ComputerSystem.Reset": object{"target": path + "/Actions/ComputerSystem.Reset", "ResetType@Redfish.AllowableValues": []string{"ForceRestart"}}}})
		case "POST " + path + "/Actions/ComputerSystem.Reset":
			sent.Add(1)
			w.WriteHeader(204)
		default:
			t.Error("unexpected Redfish request")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	ca := managementFile(t, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	cfg := object{"provider": "redfish", "url": srv.URL, "system_id": "server", "system_uuid": strings.ToUpper(uuid), "ca_file": ca, "credentials_file": managementCredentials(t), "actions": []any{"reset", "power-on"}}
	managementTarget(t, f, "SERVER-1", cfg)
	managementPoll(t, f)
	v, e := f.s.selectView("", "SERVER-1", "")
	if e != nil || v.live() || v.b.info["management_id"] != "redfish:"+uuid {
		t.Fatalf("registration failed: %v, %v", e, f.s.managementDiagnostics())
	}
	data := f.call(t, "hardware?serial=SERVER-1", nil, 200)
	if len(child(data, "providers")) != 1 || child(data, "providers")["reset"] != "redfish" {
		t.Fatal("unsupported power type advertised")
	}
	claim := object{"scope": "board", "serial": v.serial(), "client_id": "panel", "connection_id": v.connection()}
	proof := f.call(t, "input-claim", claim, 200)["execution_lease"]
	if proof == nil {
		t.Fatal("no Redfish execution lease")
	}
	claim["execution_lease"] = proof
	f.call(t, "input-release", claim, 200)
	delete(claim, "execution_lease")
	task := managedReset(t, f, "SERVER-1")
	if task["outcome"] != "acknowledged" || child(task, "result")["http_status"] != float64(204) || sent.Load() != 1 {
		t.Fatalf("unexpected result %v, %v", task["state"], task["error"])
	}
	replaced.Store(true)
	task = managedReset(t, f, "SERVER-1")
	if task["outcome"] != "not-issued" || sent.Load() != 1 {
		t.Fatal("changed UUID not blocked")
	}
	managementTarget(t, f, "SERVER-1", cfg)
	managementPoll(t, f)
	f.call(t, "input-claim", claim, 409)
}

func TestManagedBoardPluginAccess(t *testing.T) {
	f := apiStation(t, false)
	if code, _, _ := f.s.boardPlugins(request{ctx: context.Background()}); code != 403 {
		t.Fatal("plugin listing without owner")
	}
	data := f.call(t, "plugins/board-control", nil, 200)
	if runtime.GOOS == "darwin" || !stationboard.Supported() {
		// A standalone Mac test process has no bundled driver archives.
		if data["available"] != false || len(data["plugins"].([]any)) != 0 {
			t.Fatal("missing archive advertised as ready")
		}
		f.call(t, "plugins/board-control", object{"id": "modbus-driver"}, 409)
		return
	}
	if data["available"] != true || len(data["plugins"].([]any)) != 2 {
		t.Fatal("plugin list")
	}
	f.call(t, "plugins/board-control", object{"id": "unknown"}, 400)
	f.call(t, "plugins/board-control", object{"id": "modbus-driver", "url": "https://example.test"}, 400)
}
