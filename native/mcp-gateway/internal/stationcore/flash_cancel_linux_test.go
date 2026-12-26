//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

func (f *apiFixture) checkWriteProtected(t *testing.T, id string) {
	t.Helper()
	for range 2 {
		if reply := f.call(t, "task-cancel", object{"id": id}, 409); reply["code"] != "unsafe-task-cancel" {
			t.Fatalf("unexpected refusal: %v", reply)
		}
		task := child(f.call(t, "task?id="+id, nil, 200), "task")
		if task["state"] != "running" || task["cancel_requested"] != false || task["cancel_effective"] != false {
			t.Fatalf("rejected cancellation changed the receipt: %v", task)
		}
	}
}

func TestHardwareFlashHelperCannotBeStoppedThroughTerminal(t *testing.T) {
	f := apiStation(t, false)
	marker := filepath.Join(t.TempDir(), "writing")
	cmd := object{"exclusive_serial": true, "argv": []any{"/bin/sh", "-c",
		`: > "$1"; while test -f "$1"; do sleep 0.02; done`, "fixture", marker}}
	wiring := object{"boards": object{"BOARD-1": object{"flash": cmd}}}
	f.s.wiring.Store(&wiring)
	args := object{"kind": "hardware-flash", "request_id": randomID(), "serial": "BOARD-1", "connection_id": f.a.id}
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	for until := time.Now().Add(4 * time.Second); ; {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatalf("helper not started: %v", f.call(t, "task?id="+id, nil, 200))
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.checkWriteProtected(t, id)
	op := object{"serial": "BOARD-1", "connection_id": f.a.id, "id": f.a.status()["id"]}
	if reply := f.call(t, "operation-cancel", op, 409); reply["code"] != "unsafe-task-cancel" {
		t.Fatalf("unexpected refusal: %v", reply)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if task := f.waitJob(t, id); task["state"] != "completed" || f.a.capturePaused() {
		t.Fatalf("helper did not finish or release serial port: %v", task)
	}
}

func TestFlashCancelAtStorageDispatch(t *testing.T) {
	for _, mode := range []string{"local", "stream", "cancel-before-stream"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			var terminal *fakePTY
			var send object
			if mode != "cancel-before-stream" {
				f.ip()
				terminal = f.interactive()
				kind := "ssh"
				if mode == "stream" {
					kind = "adb"
				}
				sid := f.openShell(t, f.openArgs(kind))
				send = object{"sid": sid, "client_id": "first", "serial": "BOARD-1", "connection_id": f.a.id, "data": "printf fixture\n"}
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			control := object{"argv": []any{exe, "-test.run=^TestBoardPluginChild$", "--", "command", "{serial}", "{port}"}}
			wiring := object{"boards": object{"BOARD-1": object{"reset": control, "power-off": control}}}
			f.s.wiring.Store(&wiring)
			f.s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"stream_flash_v2": true} }
			ready, resume := make(chan struct{}), make(chan struct{})
			var writes atomic.Int32
			params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				switch op {
				case "storage-inventory":
					if mode == "cancel-before-stream" {
						close(ready)
						<-ctx.Done()
					}
					return streamInventoryFixture(), nil
				case "execute", "stream-flash":
					if writes.Add(1) != 1 || mode == "cancel-before-stream" {
						return nil, errors.New("unexpected write")
					}
					// A real worker may already be writing before its first event.
					if op == "stream-flash" {
						if err := event(object{"event": "progress", "phase": "streaming-image", "done": 6, "total": 12}); err != nil {
							return nil, err
						}
					}
					close(ready)
					select {
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-resume:
						return object{"ok": true, "write_result": "completed", "system_disk": "mmc:0", "verify_result": "verified"}, nil
					}
				}
				return imageFixture(t, op, q)
			})
			path := "flash-stream"
			body := object{"request_id": randomID(), "target_id": params["target_id"], "target_generation": params["target_generation"]}
			if mode == "local" {
				row := f.stageNamed(t, "fixture.img", []byte("sealed"))
				preview := child(f.call(t, "flash-plan", planInput(params, text(row, "id")), 202), "task")
				plan := child(f.waitJob(t, text(preview, "id")), "result", "plan")
				path = "task-start"
				body["kind"], body["plan_id"], body["binding_revision"] = "flash", plan["plan_id"], 1
			} else {
				body["url"], body["system_storage"], body["serial"] = streamLink, "mmc:0", "BOARD-1"
			}
			start := func() string { return text(child(f.call(t, path, body, 202), "task"), "id") }
			if mode == "local" {
				// Simulate a session that passed its lease check and is
				// sending the last bytes while the USB hold is requested.
				f.a.remoteInput.RLock()
				f.call(t, path, body, 423)
				f.a.remoteInput.RUnlock()
				if writes.Load() != 0 {
					t.Fatal("USB write crossed an in-flight input")
				}
			}
			id := start()
			select {
			case <-ready:
			case <-time.After(4 * time.Second):
				t.Fatalf("worker not reached: %v", f.call(t, "task?id="+id, nil, 200))
			}
			if mode == "cancel-before-stream" {
				f.call(t, "task-cancel", object{"id": id}, 200)
				if task := f.waitJob(t, id); task["state"] != "cancelled" || writes.Load() != 0 {
					t.Fatalf("cancelled preflight dispatched a write: %v", task)
				}
				return
			}
			f.checkWriteProtected(t, id)
			if start() != id {
				t.Fatal("retry did not match the original task")
			}
			for _, kind := range []string{"hardware-reset", "hardware-power-off"} {
				f.call(t, "task-start", object{"kind": kind, "request_id": randomID(), "serial": "BOARD-1", "connection_id": f.a.id}, 423)
			}
			f.call(t, "session-send", send, 423)
			if len(terminal.input) != 0 {
				t.Fatal("terminal bypassed the active flash hold")
			}
			close(resume)
			if task := f.waitJob(t, id); task["state"] != "completed" || writes.Load() != 1 {
				t.Fatalf("write did not finish exactly once: %v", task)
			}
			f.call(t, "session-send", send, 200)
			if len(terminal.input) != 1 {
				t.Fatal("terminal remained blocked after the write")
			}
		})
	}
}

func TestStorageWriteAfterFinalCheck(t *testing.T) {
	for _, tc := range []struct {
		op    string
		data  object
		write bool
	}{
		{"execute", nil, true},
		{"media-execute", nil, true},
		{"media-preview", nil, false},
		{"stream-flash", nil, true},
		{"boot-priority", nil, true},
		{"calibrate", object{"measure_write": true}, true},
		{"calibrate", object{"measure_write": false}, false},
		{"eeprom-identity", object{"field": "serial"}, true},
		{"eeprom-identity", object{}, false},
		{"fastboot-sequence", object{"steps": []object{{"command": "getvar:version"}, {"command": "erase:boot"}}}, true},
		{"fastboot-sequence", object{"steps": []object{{"command": "vendor-action"}}}, true},
		{"fastboot-sequence", object{"steps": []object{{"download": object{}}, {"command": "getvar:version"}}}, false},
	} {
		t.Run(tc.op, func(t *testing.T) {
			if writesStorage(tc.op, tc.data) != tc.write {
				t.Fatalf("wrong storage-write decision for %v", tc.data)
			}
			if !tc.write {
				return
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			j := &job{s: &Station{}, ctx: ctx}
			j.s.config.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
				t.Error("executor entered after accepted stop")
				return nil, nil
			}
			// Force the race where the last journal check succeeds but
			// cancellation is accepted before entering the executor.
			_, err := j.flashCall(tc.op, tc.data, time.Second, func() error { cancel(); return nil }, nil)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("dispatch returned %v", err)
			}
		})
	}
}
