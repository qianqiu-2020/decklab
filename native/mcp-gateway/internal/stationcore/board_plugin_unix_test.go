//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

func TestBoardPluginChild(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 {
		return
	}
	args := os.Args[i+1:]
	if len(args) == 3 && args[0] == "command" && args[1] == "BOARD-1" && args[2] == "demo" {
		os.Exit(0)
	}
	if len(args) != 1 || args[0] != "driver" {
		os.Exit(1)
	}
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		os.Exit(2)
	}
	fmt.Println(`{"jsonrpc":"2.0","id":"describe","result":{"protocol":1,"id":"fixture","actions":["reset"]}}`)
	if !scanner.Scan() {
		os.Exit(3)
	}
	var req object
	if json.Unmarshal(scanner.Bytes(), &req) != nil || child(req, "params")["serial"] != "BOARD-1" || child(req, "params")["slot"] != float64(2) {
		os.Exit(4)
	}
	fmt.Println(`{"jsonrpc":"2.0","method":"control.progress","params":{"id":"execute","done":1,"total":2}}`)
	fmt.Println(`{"jsonrpc":"2.0","id":"execute","result":{"outcome":"acknowledged","receipt_id":"receipt-1"}}`)
	os.Exit(0)
}
func TestManagedBoardExternal(t *testing.T) {
	f := apiStation(t, false)
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	manifest, _ := json.Marshal(object{"id": "fixture", "protocol": 1, "platforms": []string{runtime.GOOS}, "actions": []string{"reset"}, "argv": []string{exe, "-test.run=^TestBoardPluginChild$", "--", "driver"}})
	cfg := object{"provider": "external", "manifest": managementFile(t, string(manifest)), "controller": "fixture", "slot": 2, "actions": []any{"reset"}}
	managementTarget(t, f, "BOARD-1", cfg)
	task := managedReset(t, f, "BOARD-1")
	if task["state"] != "completed" || child(task, "result", "control")["driver_receipt_id"] != "receipt-1" {
		t.Fatalf("driver failed: %v %v", task["state"], task["error"])
	}
}

func TestManagedBoardExclusiveCommand(t *testing.T) {
	f := apiStation(t, false)
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	cmd := object{"exclusive_serial": true, "argv": []any{exe, "-test.run=^TestBoardPluginChild$", "--", "command", "{serial}", "{port}"}}
	doc := object{"boards": object{"BOARD-1": object{"reset": cmd}}}
	f.s.wiring.Store(&doc)
	task := managedReset(t, f, "BOARD-1")
	if task["state"] != "completed" || f.a.capturePaused() || f.a.stopping.Load() {
		t.Fatalf("command did not resume: %v %v", task["state"], task["error"])
	}
	f.v.feed(t, "after-resume")
	awaitBytes(t, f.a, "after-resume")
}

// A Mac may reuse the same device path, inode and device number when a
// controller temporarily owns the UART. Simulate only the registry changing.
func TestManagedBoardExclusiveCallout(t *testing.T) {
	for _, tc := range []struct {
		phase, outcome string
		ran, detached  bool
	}{
		{"before", "not-issued", false, false},
		{"released", "not-issued", false, true},
		{"recorded", "unknown", false, true},
		{"during", "unknown", true, true},
		{"reopened", "unknown", true, true},
		{"controller", "not-issued", false, false},
		{"unavailable", "not-issued", false, false},
		{"cancel", "unknown", true, false},
		{"same", "acknowledged", true, false},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			f := apiStation(t, false)
			marker := filepath.Join(t.TempDir(), "ran")
			f.a.callout = "11:12:13"
			var observations atomic.Int32
			f.s.callouts = func(ctx context.Context, ports []stationuart.Port) map[string]observedCallout {
				if ctx.Err() != nil || tc.phase == "unavailable" {
					return nil
				}
				observation := observedCallout{instance: f.a.callout}
				_, markerErr := os.Stat(marker)
				switch {
				case tc.phase == "controller":
					observation.controller = true
				case tc.phase == "before",
					tc.phase == "released" && f.a.capturePaused(),
					// The second check while paused follows the durable issue record.
					tc.phase == "recorded" && f.a.capturePaused() && observations.Add(1) >= 2,
					tc.phase == "during" && markerErr == nil,
					// The reader verifies the instance both before and after open.
					tc.phase == "reopened" && markerErr == nil && observations.Add(1) >= 2:
					observation.instance = "21:22:23"
				}
				return map[string]observedCallout{f.v.port.Device: observation}
			}
			script := `printf ran >> "$1"`
			if tc.phase == "cancel" {
				script += "; exec sleep 20"
			}
			cmd := object{"exclusive_serial": true, "argv": []any{"/bin/sh", "-c", script, "fixture", marker}}
			doc := object{"boards": object{"BOARD-1": object{"reset": cmd}}}
			f.s.wiring.Store(&doc)
			var task object
			if tc.phase == "cancel" {
				args := object{"kind": "hardware-reset", "request_id": randomID(), "serial": "BOARD-1", "connection_id": f.a.id}
				id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
				for until := time.Now().Add(3 * time.Second); ; {
					if v, _ := os.ReadFile(marker); string(v) == "ran" {
						break
					}
					if time.Now().After(until) {
						t.Fatal("helper did not start")
					}
					time.Sleep(10 * time.Millisecond)
				}
				f.call(t, "task-cancel", object{"id": id}, 200)
				task = f.waitJob(t, id)
				if task["state"] != "cancelled" {
					t.Fatalf("state=%v", task["state"])
				}
			} else {
				task = managedReset(t, f, "BOARD-1")
			}
			ran, err := os.ReadFile(marker)
			if task["outcome"] != tc.outcome || tc.ran && string(ran) != "ran" || !tc.ran && !os.IsNotExist(err) {
				t.Fatalf("outcome %v want %s, helper marker %q", task["outcome"], tc.outcome, ran)
			}
			if f.a.capturePaused() || f.a.stopping.Load() != tc.detached {
				t.Fatal("capture resumed on another device or the original reader was not restored")
			}
			if !tc.detached {
				f.v.feed(t, "after-resume")
				awaitBytes(t, f.a, "after-resume")
			}
		})
	}
}

func TestExcludedSerialRelay(t *testing.T) {
	f := apiStation(t, false)
	port := virtualPort(t, f.s.config.Directory, "sensor")
	path := filepath.Join(f.s.config.Directory, port.port.Key)
	cfg := object{"provider": "serial-relay", "actions": object{"reset": true}, "slot": 3, "port": path}
	managementTarget(t, f, "BOARD-1", cfg)
	doc := f.s.wiring.Load()
	if f.s.managedRoute(doc, "BOARD-1", "reset") == nil {
		t.Fatal("missing fixture relay")
	}
	f.s.config.ExcludedSerial = []string{port.port.Device}
	if f.s.managedRoute(doc, "BOARD-1", "reset") != nil || !f.s.controlPortExcluded(path) {
		t.Fatal("configured relay could still open an excluded port through its symlink")
	}
}

func TestManagedBoardRelay(t *testing.T) {
	f := apiStation(t, false)
	port := virtualPort(t, f.s.config.Directory, "relay")
	path := filepath.Join(f.s.config.Directory, port.port.Key)
	cfg := object{"provider": "serial-relay", "actions": object{"reset": true}, "slot": 3, "port": path}
	managementTarget(t, f, "BOARD-1", cfg)
	if e := f.s.Scan(t.Context()); e != nil || f.s.ports["relay"] != nil {
		t.Fatal("reserved relay attached as console")
	}
	args := object{"request_id": randomID(), "kind": "hardware-reset", "client_id": "panel", "serial": "BOARD-1", "connection_id": f.a.id}
	task := child(f.call(t, "task-start", args, 202), "task")
	frame := modbusrtu.WriteCoil(1, 3, true)
	for until := time.Now().Add(2 * time.Second); ; {
		var data [8]byte
		n, e := unix.Read(port.fd, data[:])
		if e == nil && n > 0 {
			if data != frame {
				t.Fatal("unexpected relay frame")
			}
			port.feed(t, string(frame[:]))
			break
		}
		if time.Now().After(until) {
			t.Fatal("no relay frame")
		}
		time.Sleep(time.Millisecond)
	}
	got := f.waitJob(t, text(task, "id"))
	if got["state"] != "completed" || child(got, "result", "control")["slot"] != float64(3) {
		t.Fatalf("relay failed: %v %v", got["state"], got["error"])
	}
}
