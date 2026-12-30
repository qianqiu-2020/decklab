//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func (f *apiFixture) resetFixture(t *testing.T, variant string) (*apiFixture, *atomic.Int32) {
	t.Helper()
	count := &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer demo-fixture" {
			t.Error("wrong authorization")
			w.WriteHeader(401)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/states/button.demo_board_0_reset":
			io.WriteString(w, `{"entity_id":"button.demo_board_0_reset","state":"ready"}`)
		case "POST /api/services/button/press":
			var data object
			if json.NewDecoder(r.Body).Decode(&data) != nil || data["entity_id"] != "button.demo_board_0_reset" {
				t.Error("target mismatch")
			}
			count.Add(1)
			if variant == "lost" {
				w.Header().Set("Content-Length", "5")
			}
			io.WriteString(w, "[]")
		default:
			t.Error("unexpected request")
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	net := object{server.URL: object{"secret_token": "demo-fixture", "slots": object{
		"demo/0": object{"serial": "BOARD-1", "allow_agent": variant != "restricted", "area": "台架", "name": "lab", "entities": object{"reset": "button.demo_board_0_reset"}},
	}}}
	doc := object{"home_assistant": net}
	var console *apiFixture
	if variant != "network" && variant != "lost" && variant != "offline" {
		p, a := f.consolePort(t, "control", "usb-power")
		p.feed(t, help)
		awaitBytes(t, a, help)
		id := a.controller.identity
		if variant == "swap" {
			id = fingerprint("other")
		}
		esp := object{"provider": espProvider, "controller_identity": id, "slot": 0, "controller_key": view{a: a}.key(), "allow_agent": true}
		doc["boards"] = object{"BOARD-1": object{"control": esp}}
		console = &apiFixture{f.s, p, a, f.server, f.client}
		if variant == "duplicate" {
			q, b := f.consolePort(t, "control2", "usb-power")
			q.feed(t, help)
			awaitBytes(t, b, help)
		}
	}
	if e := validateWiring(doc); e != nil {
		t.Fatal(e)
	}
	f.s.wiring.Store(&doc)
	return console, count
}
func TestHardwareAgentReplyKey(t *testing.T) {
	f := apiStation(t, false)
	_, calls := f.resetFixture(t, "network")
	api, a := f.adapter("shared-agent/0123456789abcdef")
	info, err := api.Hardware(t.Context(), a, nil)
	revision := text(child(info, "wiring"), "revision")
	if err != nil || info["key"] != a.Key || info["connection_id"] != a.Connection || revision == "" {
		t.Fatalf("hardware_actions: %v, %v", info, err)
	}
	request := randomID()
	args := object{"connection_id": a.Connection, "wiring_revision": revision, "request_id": request, "kind": "hardware-reset"}
	reply, err := api.Action(t.Context(), a, "start_task", args)
	id := text(child(reply, "task"), "id")
	if err != nil || reply["key"] != a.Key || id == "" {
		t.Fatalf("start_task: %v, %v", reply, err)
	}
	if task := f.waitJob(t, id); task["state"] != "completed" || task["outcome"] != "acknowledged" {
		t.Fatalf("unexpected result: %v", task)
	}
	original, err := api.Original(t.Context(), a, request)
	if err != nil || child(original, "task")["id"] != id || original["key"] != nil || calls.Load() != 1 {
		t.Fatalf("original request: %v, %v, calls=%d", original, err, calls.Load())
	}
}

func TestHardwareDispatch(t *testing.T) {
	for _, name := range []string{"serial", "network", "silent", "timeout", "rejection", "lost", "swap", "duplicate", "offline", "busy"} {
		t.Run(name, func(t *testing.T) {
			f := apiStation(t, false)
			console, count := f.resetFixture(t, name)
			kind := "hardware-reset"
			line := "reset 0\n"
			if name == "busy" {
				kind = "hardware-power-on"
				line = "power 0 3\n"
			}
			if name == "offline" {
				if e := os.Remove(filepath.Join(f.s.config.Directory, f.v.port.Key)); e != nil {
					t.Fatal(e)
				}
				if e := f.s.Scan(t.Context()); e != nil {
					t.Fatal(e)
				}
			}
			data := f.call(t, "hardware?serial=BOARD-1", nil, 200)
			wantController := "connected"
			switch name {
			case "swap":
				wantController = "replaced"
			case "duplicate":
				wantController = "duplicate"
			case "network", "lost", "offline":
				wantController = ""
			}
			if got := text(child(data, "wiring"), "controller_state"); got != wantController {
				t.Errorf("hardware controller %q, want %q", got, wantController)
			}
			revision := child(data, "wiring")["revision"]
			if revision == nil {
				t.Fatal("missing revision")
			}
			row, e := f.s.selectView("", "BOARD-1", "")
			if e != nil {
				t.Fatal(e)
			}
			args := object{"request_id": randomID(), "kind": kind, "client_id": "panel", "serial": "BOARD-1", "connection_id": row.connection(), "wiring_revision": "old"}
			f.call(t, "task-start", args, 409)
			args["wiring_revision"] = revision
			task := child(f.call(t, "task-start", args, 202), "task")
			id := text(task, "id")
			if id == "" {
				t.Fatal("missing task")
			}
			if console != nil && name != "swap" && name != "duplicate" {
				if got := console.readWire(t, id, "status\n"); got != "status\n" {
					t.Fatal(got)
				}
				if name != "silent" {
					console.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
					if got := console.readWire(t, id, line); got != line {
						t.Fatal(got)
					}
					switch name {
					case "serial":
						console.v.feed(t, "ok: reset 0\r\n")
					case "busy":
						console.v.feed(t, "err: power key busy\r\n")
					case "rejection":
						console.v.feed(t, "err: rejected\r\n")
					case "timeout":
						console.v.feed(t, "ok: reset 1\r\n")
					}
				}
			}
			receipt := f.waitJob(t, id)
			want, outcome, press := "completed", "acknowledged", int32(0)
			switch name {
			case "network", "silent", "offline":
				press = 1
			case "lost":
				want, outcome, press = "failed", "unknown", 1
			case "swap", "duplicate":
				want, outcome = "failed", "not-issued"
				if name == "swap" && !strings.Contains(text(receipt, "error"), "重新绑定") {
					t.Errorf("expected actionable replacement error, got %v", receipt["error"])
				}
			case "timeout":
				outcome = "issued"
			case "busy":
				want, outcome = "failed", "not-issued"
			case "rejection":
				want, outcome = "failed", "unknown"
			}
			if receipt["state"] != want || receipt["outcome"] != outcome || count.Load() != press {
				t.Errorf("%s/%s %v, presses %d, expected %s/%s %d", text(receipt, "state"), text(receipt, "outcome"), receipt["error"], count.Load(), want, outcome, press)
			}
			op := f.a.uart.action.Load()
			if (op != nil) != (outcome == "acknowledged" && name != "offline") || op != nil && op.kind != "reset" {
				t.Errorf("reset wiring evidence for %s/%s: %+v", name, outcome, op)
			}
			if name == "silent" && child(receipt, "result", "control")["transport"] != "home-assistant" {
				t.Fatal("fallback not recorded")
			}
			again := child(f.call(t, "task-start", args, 202), "task")
			if again["id"] != id || f.a.uart.action.Load() != op {
				t.Fatal("not idempotent")
			}
			args["kind"] = "hardware-power-off"
			f.call(t, "task-start", args, 409)
			if console != nil {
				console.expect(t, "")
			}
			if count.Load() != press {
				t.Fatal("unexpected network call")
			}
		})
	}
}

func TestHardwareNoFallbackAfterPermissionChange(t *testing.T) {
	f := apiStation(t, false)
	_, _ = f.resetFixture(t, "restricted")
	routes := f.s.boardControls("BOARD-1", "agent")
	if len(routes) != 5 {
		t.Fatal("unexpected capabilities")
	}
	for _, route := range routes {
		if route.network.Origin != "" {
			t.Fatal("forbidden fallback")
		}
	}
	snapshot := *f.s.wiring.Load()
	child(snapshot, "boards", "BOARD-1", "control")["allow_agent"] = false
	if len(f.s.boardControls("BOARD-1", "agent")) != 0 {
		t.Fatal("disabled capability advertised")
	}
	if _, e := f.s.route("BOARD-1", "agent", "reset"); e == nil {
		t.Fatal("unauthorized")
	}
}
func TestHardwareCancelledStatus(t *testing.T) {
	f := apiStation(t, false)
	c, count := f.resetFixture(t, "serial")
	body := object{"kind": "hardware-reset", "serial": "BOARD-1", "request_id": randomID(), "connection_id": f.a.id}
	task := child(f.call(t, "task-start", body, 202), "task")
	id := text(task, "id")
	c.readWire(t, id, "status\n")
	f.call(t, "task-cancel", object{"id": id}, 200)
	row := f.waitJob(t, id)
	if row["state"] != "cancelled" || row["outcome"] != "not-issued" {
		t.Fatal("cancel before dispatch", row["state"], row["outcome"])
	}
	c.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
	time.Sleep(20 * time.Millisecond)
	c.expect(t, "")
	if count.Load() != 0 {
		t.Fatal("network side effect")
	}
}
