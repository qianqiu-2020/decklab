//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

func TestBoardPluginChild(t *testing.T) {
	i := slices.Index(os.Args, "--")
	if i < 0 {
		return
	}
	args := os.Args[i+1:]
	if (len(args) == 3 || len(args) == 4) && args[0] == "command" && args[1] == "BOARD-1" && args[2] == "demo" {
		if len(args) == 4 {
			takeBoardPluginAction(args[3])
		}
		os.Exit(0)
	}
	if (len(args) != 1 && len(args) != 2) || args[0] != "driver" {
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
	if len(args) == 2 {
		takeBoardPluginAction(args[1])
		os.Exit(0)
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

// The fake action reaches a private marker after dispatch. Its bounded
// fallback also exits when a test is interrupted before releasing it.
func takeBoardPluginAction(base string) {
	if err := os.WriteFile(filepath.Join(base, "ready"), nil, 0600); err != nil {
		os.Exit(5)
	}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(base, "finish")); err == nil {
			if err := os.WriteFile(filepath.Join(base, "finished"), nil, 0600); err != nil {
				os.Exit(6)
			}
			return
		}
	}
	os.Exit(7)
}

func TestBoardHelperRecoveryWhilePreviousWorkerAlive(t *testing.T) {
	const baseEnv = "DECKLAB_TEST_BOARD_HELPER_RECOVERY"
	const providerEnv = "DECKLAB_TEST_BOARD_HELPER_PROVIDER"
	const requestID = "fixture-board-reset"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if base := os.Getenv(baseEnv); base != "" {
		ports := filepath.Join(base, "ports")
		if err := os.Mkdir(ports, 0700); err != nil {
			t.Fatal(err)
		}
		opts := Options{Base: base, Directory: ports}
		port := virtualPort(t, opts.Directory, "demo")
		prepareStation(t, opts, port)
		f := openAPIStation(t, opts, port)
		argv := []string{exe, "-test.run=^TestBoardPluginChild$", "--"}
		switch provider := os.Getenv(providerEnv); provider {
		case "command":
			cmd := object{"argv": []any{exe, "-test.run=^TestBoardPluginChild$", "--", "command", "{serial}", "{port}", base}}
			doc := object{"boards": object{"BOARD-1": object{"reset": cmd}}}
			f.s.wiring.Store(&doc)
		case "external":
			manifest, _ := json.Marshal(object{"id": "fixture", "protocol": 1,
				"platforms": []string{runtime.GOOS}, "actions": []string{"reset"},
				"argv": append(argv, "driver", base)})
			path := filepath.Join(base, "driver.json")
			if err := os.WriteFile(path, manifest, 0600); err != nil {
				t.Fatal(err)
			}
			managementTarget(t, f, "BOARD-1", object{"provider": "external",
				"manifest": path, "controller": "fixture", "slot": 2, "actions": []any{"reset"}})
		default:
			t.Fatal("unknown fixture provider", provider)
		}
		f.call(t, "task-start", object{"kind": "hardware-reset", "serial": "BOARD-1",
			"connection_id": f.a.id, "client_id": "fixture", "request_id": requestID}, 202)
		waitBoardPluginMarker(t, base, "ready")
		os.Exit(84) // lose only the collector, with no shutdown hooks
	}

	for _, provider := range []string{"command", "external"} {
		t.Run(provider, func(t *testing.T) {
			base := stationTestBase(t)
			finishPath := filepath.Join(base, "finish")
			t.Cleanup(func() {
				_ = os.WriteFile(finishPath, nil, 0600)
				if _, err := os.Stat(filepath.Join(base, "ready")); err == nil {
					waitBoardPluginMarker(t, base, "finished")
				}
			})
			collector := exec.Command(exe, "-test.run=^TestBoardHelperRecoveryWhilePreviousWorkerAlive$")
			collector.Env = append(os.Environ(), baseEnv+"="+base, providerEnv+"="+provider)
			collector.Stdout, collector.Stderr = os.Stdout, os.Stderr
			if err := collector.Run(); collector.ProcessState == nil || collector.ProcessState.ExitCode() != 84 {
				t.Fatal(err)
			}

			s := newTestStation(t, Options{Base: base, Directory: filepath.Join(base, "ports")})
			q := stationtask.ReceiptQuery{Actor: "web", RequestID: new(requestID)}
			d, err := s.registry.Receipt(t.Context(), q)
			if err != nil || d.Task == nil || d.Task.State != "interrupted" ||
				string(d.Task.Outcome) != `"unknown"` || !pendingRecovery(d.Task) {
				t.Fatal("missing interrupted receipt", err, d.Task)
			}
			r := request{ctx: t.Context(), owner: true, actor: "web", data: object{
				"id": d.Task.ID, "expected_updated": json.Number(strconv.FormatFloat(d.Task.Updated, 'g', -1, 64)),
				"reason": "fixture collector exited", "process_stopped_confirmed": true,
			}}
			var failure *stationtask.QueueFailure
			if _, err = s.recoverJob(r); !errors.As(err, &failure) || failure.Status != 409 {
				t.Error("confirmed recovery while the previous board helper was live", err)
			}
			pending, err := s.registry.Receipt(t.Context(), q)
			if err != nil || !pendingRecovery(pending.Task) {
				t.Error("the hold changed while the board helper was live", err)
			}
			if err := os.WriteFile(finishPath, nil, 0600); err != nil {
				t.Fatal(err)
			}
			waitBoardPluginMarker(t, base, "finished")
			if t.Failed() {
				return
			}
			for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				if _, err = s.recoverJob(r); err == nil {
					break
				}
				if !errors.As(err, &failure) || failure.Status != 409 || time.Now().After(deadline) {
					t.Fatal("could not recover after the previous board helper exited", err)
				}
			}
			after, err := s.registry.Receipt(t.Context(), q)
			if err != nil || after.Task == nil || after.Task.State != "interrupted" ||
				string(after.Task.Outcome) != `"unknown"` || pendingRecovery(after.Task) {
				t.Fatal("recovery changed the outcome or did not clear the hold", err, after.Task)
			}
		})
	}
}

func waitBoardPluginMarker(t *testing.T, base, marker string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(base, marker)); err == nil {
			return
		}
	}
	t.Fatalf("board helper did not publish %q", marker)
}

func TestBoardHelperFailsBeforeIssueWithoutTaskLock(t *testing.T) {
	base := stationTestBase(t)
	ctx, finish := stationowner.WithTask(t.Context(), filepath.Join(base, "missing"), randomID())
	defer finish()
	marker := filepath.Join(base, "launched")
	argv := []string{"/bin/sh", "-c", `: > "$1"`, "fixture", marker}
	j := &job{ctx: ctx}
	h := &hardwareRoute{managed: &managedControl{job: j, config: &stationboard.Control{
		Argv: argv, Driver: &stationboard.Driver{Argv: argv},
	}}}
	issued := false
	issue := func() error { issued = true; return nil }
	check := func() error { return nil }
	for _, e := range []error{
		h.commandHelper(ctx, nil, issue, check),
		h.externalHelper(ctx, nil, "", issue, check, nil),
	} {
		var failure *stationtask.QueueFailure
		if !errors.As(e, &failure) || failure.Status != 503 {
			t.Fatalf("unverifiable helper did not fail before launch: %v", e)
		}
	}
	if issued {
		t.Fatal("recorded a control issue without a task lock")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("launched a helper without a task lock", err)
	}
}
