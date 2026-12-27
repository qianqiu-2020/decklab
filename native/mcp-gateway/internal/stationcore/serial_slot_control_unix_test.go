//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

func slotButtonFixture(t *testing.T, bound bool) (*apiFixture, *apiFixture, object) {
	t.Helper()
	f := apiStation(t, false)
	p, c := f.consolePort(t, "buttons", "TestController")
	p.feed(t, help)
	awaitBytes(t, c, help)
	control := &apiFixture{f.s, p, c, f.server, f.client}
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	expected := ""
	if bound {
		expected = "BOARD-1"
		f.call(t, "control-slots", object{"action": "save-serial", "controller_key": c.key(), "connection_id": c.id,
			"revision": list()["revision"], "serial": expected, "allow_agent": false, "slot": 1}, 200)
	}
	cfg := list()
	if cfg["serial_slot_control"] != true {
		t.Fatal("missing control capability")
	}
	return f, control, object{"action": "control-serial-slot", "controller_key": c.key(), "controller_connection_id": c.id, "slot": 1,
		"client_id": "panel", "request_id": randomID(), "revision": cfg["revision"], "expected_serial": expected, "command": "reset"}
}

func TestSerialSlotButton(t *testing.T) {
	for _, mode := range []string{"online", "offline", "empty", "download", "lost-ack", "empty-lost", "reconnect", "lease", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f, c, args := slotButtonFixture(t, mode != "empty" && mode != "empty-lost")
			line := "reset 1"
			if mode == "download" {
				args["command"] = "enter-download"
				line = "fastboot 1"
			}
			if mode == "offline" || mode == "download" {
				if err := os.Remove(filepath.Join(f.s.config.Directory, f.v.port.Key)); err != nil {
					t.Fatal(err)
				}
				if err := f.s.Scan(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "lease" {
				f.call(t, "input-claim", object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "someone"}, 200)
				f.call(t, "control-slots", args, 423)
				c.expect(t, "")
				return
			}
			id := text(child(f.call(t, "control-slots", args, 200), "task"), "id")
			if id == "" {
				t.Fatal("missing receipt")
			}
			if got := c.readWire(t, id, "status\n"); got != "status\n" {
				t.Fatal(got)
			}
			if mode == "cancel" {
				f.call(t, "task-cancel", object{"id": id}, 200)
				c.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
				task := f.waitJob(t, id)
				if task["state"] != "cancelled" || task["outcome"] != "not-issued" {
					t.Fatal(task)
				}
				c.expect(t, "")
				return
			}
			if mode == "reconnect" {
				if err := os.Remove(filepath.Join(f.s.config.Directory, c.v.port.Key)); err != nil {
					t.Fatal(err)
				}
				if err := f.s.Scan(t.Context()); err != nil {
					t.Fatal(err)
				}
				task := f.waitJob(t, id)
				if task["state"] != "failed" || task["outcome"] != "not-issued" {
					t.Fatal(task)
				}
				return
			}
			c.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
			if got := c.readWire(t, id, line+"\n"); got != line+"\n" {
				t.Fatal(got)
			}
			unknown := mode == "lost-ack" || mode == "empty-lost"
			if !unknown {
				c.v.feed(t, "ok: "+line+"\r\n")
			}
			task := f.waitJob(t, id)
			res := child(task, "result")
			if unknown {
				if task["state"] != "failed" || task["outcome"] != "unknown" || res["cleanup_confirmed"] != false {
					t.Fatal(task)
				}
				other := maps.Clone(args)
				other["request_id"] = randomID()
				f.call(t, "control-slots", other, 423)
				recovery := object{"id": id, "expected_updated": task["updated"], "process_stopped_confirmed": true, "reason": "fixture controller stopped"}
				f.call(t, "task-recovery", recovery, 200)
				recovered := child(f.call(t, "control-slots", args, 200), "task")
				if recovered["outcome"] != "unknown" || child(recovered, "result")["cleanup_confirmed"] != false ||
					child(recovered, "result", "recovery_confirmation")["confirmed_stopped"] != true {
					t.Fatal(recovered)
				}
			} else if task["state"] != "completed" || task["outcome"] != "acknowledged" || res["cleanup_confirmed"] != true ||
				res["action"] != args["command"] || res["flash_target"] != nil || child(res, "control")["slot"] != float64(1) || child(res, "control")["observation"] != "not-checked" {
				t.Fatal(task)
			}
			if child(f.call(t, "control-slots", args, 200), "task")["id"] != id {
				t.Fatal("lost original receipt")
			}
			other := maps.Clone(args)
			if args["command"] == "reset" {
				other["command"] = "enter-download"
			} else {
				other["command"] = "reset"
			}
			f.call(t, "control-slots", other, 409)
			if f.call(t, "control-slots", object{"action": "list"}, 200)["revision"] != args["revision"] {
				t.Fatal("changed bindings")
			}
			c.expect(t, "")
		})
	}
}

func TestSerialSlotButtonRejects(t *testing.T) {
	f, c, args := slotButtonFixture(t, true)
	for _, bad := range []struct {
		field string
		value any
		code  int
	}{
		{"expected_serial", "", 409}, {"expected_serial", "BOARD-2", 409}, {"expected_serial", nil, 409},
		{"controller_connection_id", randomID(), 409}, {"controller_key", "elsewhere", 409}, {"revision", "old", 409},
		{"slot", 0, 409}, {"slot", 4, 400}, {"slot", 1.5, 400}, {"command", "flash", 400}, {"command", "power-off", 400},
		{"connection_id", "old", 400}, {"resolve_flash_target", true, 400}, {"actor", "guest", 403},
	} {
		req := maps.Clone(args)
		req[bad.field] = bad.value
		f.call(t, "control-slots", req, bad.code)
	}
	f.expect(t, "")
	c.expect(t, "")
}

func TestSerialSlotFixedPort(t *testing.T) {
	f, c, args := slotButtonFixture(t, true)
	a := f.changeMode(t, f.a, "port")
	ref := portControlKey(a.portID)
	args["expected_serial"], args["revision"] = ref, f.call(t, "control-slots", object{"action": "list"}, 200)["revision"]
	f.call(t, "control-slots", args, 409)
	args["port_connections"] = object{ref: a.id}
	b := f.changeMode(t, a, "")
	f.call(t, "control-slots", args, 409)
	c.expect(t, "")
	args["port_connections"] = object{ref: b.id}
	id := text(child(f.call(t, "control-slots", args, 200), "task"), "id")
	c.readWire(t, id, "status\n")
	c.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
	c.readWire(t, id, "reset 1\n")
	c.v.feed(t, "ok: reset 1\r\n")
	task := f.waitJob(t, id)
	if task["state"] != "completed" || task["outcome"] != "acknowledged" || task["targets"].([]any)[0].(object)["connection_id"] != b.id {
		t.Fatal(task)
	}
}

func TestSerialSlotReidentify(t *testing.T) {
	for _, mode := range []string{"same", "other", "no-reader", "online", "stale", "unbound"} {
		t.Run(mode, func(t *testing.T) {
			f, c, args := slotButtonFixture(t, mode != "unbound")
			if mode != "online" {
				if err := os.Remove(filepath.Join(f.s.config.Directory, f.v.port.Key)); err != nil {
					t.Fatal(err)
				}
			}
			uart := virtualPort(t, f.s.config.Directory, "reattach")
			if err := f.s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			a := f.s.ports["reattach"]
			delete(args, "command")
			args["action"], args["key"], args["connection_id"] = "identify-serial-slot", a.key(), a.id
			if mode == "stale" || mode == "unbound" {
				delete(args, "expected_serial")
			}
			var sent atomic.Bool
			probe := make(chan string)
			f.s.config.FlashFlags = func(context.Context) map[string]bool {
				return map[string]bool{"eeprom_identity": mode != "no-reader"}
			}
			f.s.config.Flash = func(ctx context.Context, op string, m object, _ stationflash.EventSink) (object, error) {
				switch op {
				case "discover":
					if !sent.Load() {
						return object{"devices": []any{}}, nil
					}
					d := testUSB(9, "")
					if nonce := text(m, "link_token"); nonce != "" {
						select {
						case probe <- nonce:
							d["link_sent"] = true
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return singleUSB(d), nil
				case "eeprom-identity":
					if mode == "other" {
						return fakeContents("BOARD-2"), nil
					}
					return fakeContents("BOARD-1"), nil
				}
				t.Errorf("unexpected operation %s", op)
				return nil, context.Canceled
			}
			if code := map[string]int{"online": 423, "no-reader": 409, "stale": 409}[mode]; code != 0 {
				f.call(t, "control-slots", args, code)
				c.expect(t, "")
				return
			}
			id := text(child(f.call(t, "control-slots", args, 200), "task"), "id")
			c.readWire(t, id, "status\n")
			c.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
			c.readWire(t, id, "fastboot 1\n")
			sent.Store(true)
			c.v.feed(t, "ok: fastboot 1\r\n")
			// A loader present at acknowledgement must first prove stable.
			// Answer its actual probe before polling for the terminal receipt.
			select {
			case nonce := <-probe:
				uart.feed(t, "decklab-link-"+nonce+"\r\n")
			case <-time.After(4 * time.Second):
				row := child(f.call(t, "task?id="+id, nil, 200), "task")
				t.Fatalf("missing USB link probe: state=%v phase=%v error=%v", row["state"], child(row, "progress")["phase"], row["error"])
			}
			task := f.waitJob(t, id)
			out := child(task, "result")
			// Clients refresh the directory as soon as the original receipt
			// completes. Check the first response, without polling for a bind.
			var port object
			for _, raw := range f.call(t, "devices", nil, 200)["devices"].([]any) {
				if d := raw.(object); d["connection_id"] == a.id {
					port = d
				}
			}
			if port == nil {
				t.Fatal("original serial connection missing after identification")
			}
			serial := text(port, "serial")
			if mode == "other" {
				if task["state"] != "failed" || serial != "" {
					t.Fatal(task)
				}
			} else if task["state"] != "completed" || out["serial"] != "BOARD-1" || serial != "BOARD-1" {
				t.Fatalf("state=%v result serial=%v directory serial=%q", task["state"], out["serial"], serial)
			}
			if f.call(t, "control-slots", object{"action": "list"}, 200)["revision"] != args["revision"] ||
				child(f.call(t, "control-slots", args, 200), "task")["id"] != id {
				t.Fatal("changed original wiring or repeated download")
			}
			c.expect(t, "")
		})
	}
}
