//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
)

func slotSetup(t *testing.T, mode string, batch bool) (*apiFixture, object, *atomic.Int32) {
	t.Helper()
	verify := mode == "verify" || mode == "wrong" || mode == "wired" || mode == "rotate"
	var f *apiFixture
	if verify {
		f = apiStation(t, false)
	} else {
		f = pendingStation(t)
	}
	// Let waitTarget observe one empty scan before the loader appears.
	// A batch also scans at acknowledgement to exclude existing devices.
	emptyScans := int32(1)
	if batch {
		emptyScans++
	}
	var reads, issued atomic.Int32
	entity := "button.demo_board_0_fastboot_mode"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer demo-fixture" {
			w.WriteHeader(403)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/states/" + entity:
			if mode == "offline" {
				w.WriteHeader(404)
				return
			}
			json.NewEncoder(w).Encode(object{"entity_id": entity, "state": "ready"})
		case "POST /api/services/button/press":
			var m object
			if json.NewDecoder(r.Body).Decode(&m) != nil || m["entity_id"] != entity {
				t.Error("wrong target")
				w.WriteHeader(400)
				return
			}
			issued.Add(1)
			if mode == "lost" {
				w.Header().Set("Content-Length", "7")
			}
			f.v.feed(t, "U-Boot SPL 2024.01\n")
			io.WriteString(w, "[]")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)
	key := "demo/0"
	inventory := object{key: object{"name": "Fixture", "area": "lab", "entities": object{"enter-download": entity}}}
	bindings := object{}
	if verify {
		b, _ := buildSlot(child(inventory, key), "BOARD-1", false)
		bindings[key] = b
	}
	config := object{"home_assistant": object{server.URL: object{"controller_tokens": object{"demo": "demo-fixture"}, "slots": bindings}}}
	r := request{ctx: t.Context()}
	result, e := f.s.editSlots(r, "", func(tx *stationconfig.Transaction, _ *wiring) (object, error) {
		return f.s.commitWiring(r, tx, config, map[string]bool{}, nil, "", nil)
	})
	if e != nil {
		t.Fatal(e)
	}
	scan := &controlScan{origin: server.URL, inventory: inventory, controller: "demo", token: "demo-fixture", revision: text(result, "revision")}
	f.s.scans.put(scan)
	op := "identify-slot"
	if verify {
		op = "verify-slot"
	}
	req := object{"action": op, "request_id": randomID(), "revision": scan.revision, "scan": scan.id, "slot": key, "client_id": "fixture"}
	if mode == "fixed" || mode == "pair" {
		req["key"], req["connection_id"] = f.a.key(), f.a.id
	}
	var peer testPort
	if mode == "ambiguous" {
		peer = virtualPort(t, f.s.config.Directory, "other")
		if e = f.s.Scan(t.Context()); e != nil {
			t.Fatal(e)
		}
	}
	f.s.config.FlashFlags = func(context.Context) map[string]bool {
		return map[string]bool{"eeprom_identity": mode != "pair" && mode != "pair-any"}
	}
	f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
		switch op {
		case "discover":
			if issued.Load() == 0 || reads.Add(1) <= emptyScans || mode == "cancel" {
				return object{"devices": []any{}}, nil
			}
			if mode == "two" {
				return object{"devices": []any{testUSB(9, ""), object{"device": object{"port_path": []int{1, 2, 4}, "usb_address": 8, "vendor_id": 0x361c, "product_id": 0x1001}, "mode": "loader"}}}, nil
			}
			d := testUSB(9, "")
			if nonce := text(m, "link_token"); nonce != "" {
				d["link_sent"] = true
				if mode != "verify" && mode != "wrong" && mode != "silent" {
					f.v.feed(t, "decklab-link-"+nonce+"\r\n")
				}
				if mode == "ambiguous" {
					peer.feed(t, "decklab-link-"+nonce+"\r\n")
				}
			}
			return singleUSB(d), nil
		case "eeprom-identity":
			if mode == "pair" || mode == "pair-any" || m["field"] != nil || m["value"] != nil {
				t.Error("unexpected identity operation")
			}
			if mode == "wrong" || mode == "rotate" {
				return fakeContents("BOARD-2"), nil
			}
			if mode == "placeholder" {
				return fakeContents("0123456789ABCDEF"), nil
			}
			return fakeContents("BOARD-1"), nil
		}
		t.Errorf("unexpected operation %q", op)
		return nil, context.Canceled
	}
	return f, req, &issued
}
func TestSlotLifecycle(t *testing.T) {
	for _, mode := range []string{"any", "fixed", "pair", "pair-any", "verify", "wired", "wrong", "ambiguous", "silent", "placeholder", "two", "cancel", "offline", "lost"} {
		t.Run(mode, func(t *testing.T) {
			f, req, issued := slotSetup(t, mode, false)
			id := text(child(f.call(t, "control-slots", req, 200), "task"), "id")
			if mode == "cancel" {
				for end := time.Now().Add(time.Second); issued.Load() == 0 && time.Now().Before(end); {
					time.Sleep(time.Millisecond)
				}
				time.Sleep(50 * time.Millisecond)
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			out := child(task, "result")
			// Identity commits first. The settings receipt follows separately.
			for end := time.Now().Add(time.Second); child(out, "slot_binding")["state"] == "pending-save" && time.Now().Before(end); {
				time.Sleep(5 * time.Millisecond)
				task = f.waitJob(t, id)
				out = child(task, "result")
			}
			ok := func() bool {
				switch mode {
				case "any", "fixed":
					return task["state"] == "completed" && out["serial"] == "BOARD-1" && child(out, "slot_binding")["state"] == "saved" && f.a.serial() == "BOARD-1"
				case "pair", "pair-any":
					return task["state"] == "completed" && out["paired"] != nil && f.a.serial() == ""
				case "verify":
					return task["state"] == "completed" && out["verified_by"] == "usb-serial"
				case "wired":
					return task["state"] == "completed" && out["verified_by"] == "uart-echo"
				case "cancel":
					return task["state"] == "cancelled" && out["cleanup_confirmed"] == true
				case "offline":
					return task["state"] == "failed" && out["cleanup_confirmed"] == true
				case "lost":
					return task["state"] == "failed" && out["cleanup_confirmed"] == false
				default:
					return task["state"] == "failed" && out["cleanup_confirmed"] == true
				}
			}()
			if !ok {
				t.Fatalf("unexpected %s status=%v err=%v out=%v", mode, task["state"], task["error"], out)
			}
			again := child(f.call(t, "control-slots", req, 200), "task")
			if again["id"] != id || issued.Load() != 1 && mode != "offline" || mode == "offline" && issued.Load() != 0 {
				t.Fatal("replayed control or changed task", issued.Load())
			}
			if mode == "pair" || mode == "pair-any" {
				login := text(child(f.call(t, "task-start", f.identifyParams(), 202), "task"), "id")
				// Admission returns 202 before the worker has checked the
				// profile and acquired the console. Start the PTY deadline
				// at the original task's shell check, as it waits for us.
				for end := time.Now().Add(4 * time.Second); ; {
					row := child(f.call(t, "task?id="+login, nil, 200), "task")
					phase := child(row, "progress")["phase"]
					if row["state"] == "running" && phase == "checking-shell" {
						break
					}
					if time.Now().After(end) || row["state"] != "queued" && row["state"] != "running" {
						t.Fatalf("identify did not reach the shell check: %v %v %v", row["state"], phase, row["error"])
					}
					time.Sleep(10 * time.Millisecond)
				}
				f.sendProbe(t, login, "BOARD-1")
				bound := f.waitJob(t, login)
				if bound["state"] != "completed" || child(bound, "result", "slot_binding")["state"] != "saved" {
					t.Fatalf("pairing did not close: %v", bound)
				}
			}
		})
	}
}
