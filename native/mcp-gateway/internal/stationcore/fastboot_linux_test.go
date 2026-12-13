//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
)

func TestFastbootWorkspace(t *testing.T) {
	f := apiStation(t, false)
	const action = "flash-target"
	row := f.stageNamed(t, "loader.bin", []byte("mock file"))
	save := object{"action": "sequence-save", "name": "预设 à", "script": "# comment\nstage \"test/例.bin\"\nfastboot getvar version\n", "files": object{"test/例.bin": row["id"]}}
	p := child(f.call(t, action, save, 200), "preset")
	id, rev := text(p, "id"), text(p, "revision")
	if !taskID.MatchString(id) || len(rev) != 64 {
		t.Fatal(p)
	}
	f.call(t, "artifact-delete", object{"id": row["id"], "serial": "BOARD-1"}, 409)
	save["id"], save["revision"], save["name"] = id, rev, "other"
	delete(save, "files")
	edited := child(f.call(t, action, save, 200), "preset")
	if child(edited, "files")["test/例.bin"] != row["id"] || edited["revision"] == rev {
		t.Fatal(edited)
	}
	f.call(t, action, save, 409)
	list := object{"action": "sequence-list", "client_id": "tab"}
	if len(f.call(t, action, list, 200)["presets"].([]any)) != 1 {
		t.Fatal("saved preset missing")
	}
	for _, r := range []request{
		{actor: "web", member: object{"id": "member"}, flashMaintainer: true},
		{actor: "grant", flashMaintainer: true},
		{actor: "web", scoped: true},
		{actor: "grant", connection: "scope", flashMaintainer: true},
	} {
		r.ctx, r.data = t.Context(), list
		status, items, _ := f.s.fastboot(r)
		if r.connection != "" || !r.flashMaintainer {
			if status != 403 {
				t.Fatal("unauthorized read")
			}
		} else if status != 200 || len(items["presets"].([]stationartifact.Preset)) != 0 {
			t.Fatal("wrong library")
		}
	}
	f.call(t, action, object{"action": "sequence-delete", "id": id, "revision": edited["revision"]}, 200)
	f.call(t, "artifact-delete", object{"id": row["id"], "serial": "BOARD-1"}, 200)
}

func TestFastbootExample(t *testing.T) {
	f := apiStation(t, false)
	dir := t.TempDir()
	f.s.config.BundleRoot = dir
	f.s.config.Loaders = loaderFixture(t)
	if f.s.ramRoot() != dir {
		t.Fatal("loader override redirected bundled RAM boot tools")
	}
	path := filepath.Join(dir, "release-edition.txt")
	payload := []byte("sample")
	b, _ := json.Marshal(object{"version": 1, "examples": []any{object{"id": "memory", "name": "RAM", "description": "Test only", "script": "stage demo.bin\ncontinue", "files": object{"demo.bin": object{"base64": base64.StdEncoding.EncodeToString(payload), "sha256": fmt.Sprintf("%x", sha256.Sum256(payload))}}}}})
	if os.WriteFile(filepath.Join(dir, "fastboot-examples.json"), b, 0600) != nil || os.WriteFile(path, []byte("community"), 0600) != nil {
		t.Fatal("fixture")
	}
	list := object{"action": "sequence-list"}
	f.call(t, "flash-target", list, 503)
	if e := os.WriteFile(path, []byte("internal"), 0600); e != nil {
		t.Fatal(e)
	}
	out := f.call(t, "flash-target", list, 200)
	if rows := out["examples"].([]any); len(rows) != 1 || rows[0].(object)["data"] != nil {
		t.Fatal(out)
	}
	post := object{"action": "sequence-save", "example_id": "memory"}
	saved := child(f.call(t, "flash-target", post, 200), "preset")
	if child(f.call(t, "flash-target", post, 200), "preset")["id"] != saved["id"] {
		t.Fatal("duplicate import")
	}
}

func TestFastbootSequenceAPI(t *testing.T) {
	for _, kind := range []string{"ready", "spl", "wrong", "issue-failed", "invalid-event", "failed-late", "missing", "unknown", "move", "changed"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			const board = "BOARD-1"
			var segments atomic.Int32
			var linked atomic.Bool
			f.s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"custom_fastboot_sequence": true} }
			f.s.config.Flash = func(ctx context.Context, op string, q object, ev stationflash.EventSink) (object, error) {
				if op == "discover" {
					n := 23
					if segments.Load() > 0 {
						n = 24
					}
					d := testUSB(n, "")
					if q["probe"] == true {
						d = testUSB(n, board)
						if n == 23 {
							linked.Store(true)
						}
						child(d, "identity")["version-bootloader"] = "U-Boot 2025"
						if n == 24 {
							if kind == "wrong" {
								d = testUSB(24, "OTHER-BOARD")
								child(d, "identity")["version-bootloader"] = "U-Boot 2025"
							}
							if kind == "spl" {
								d = testUSB(24, "")
								d["identity"] = object{"version-bootloader": "U-Boot 2025", "serialno": "0123456789ABCDEF"}
							}
						}
					}
					if n == 24 && kind == "move" {
						child(d, "device")["port_path"] = []int{1, 3, 2}
					}
					if n == 24 && kind == "missing" {
						return object{"devices": []any{}}, nil
					}
					return singleUSB(d), nil
				}
				if op != "fastboot-sequence" {
					return nil, errors.New("unknown USB operation")
				}
				count := segments.Add(1)
				if !linked.Load() || usbNumber(child(q, "device"), "usb_address") != 22+int(count) {
					t.Error("stale generation issued")
				}
				if count == 1 && kind == "unknown" {
					return nil, &stationflash.Failure{Status: 502, Message: "unknown", CleanupUnknown: true}
				}
				if count == 1 && kind == "issue-failed" {
					return nil, errors.New("failure")
				}
				steps := q["steps"].([]object)
				for i, step := range steps {
					d := object{"step": i + 1, "operation": "command", "state": "completed", "command": step["command"], "selector": q["device"], "elapsed_ms": 4}
					if file := child(step, "download"); file != nil {
						raw, e := os.ReadFile(text(file, "path"))
						if e != nil || string(raw) != "payload" {
							t.Error("wrong source")
						}
						d["operation"] = "download"
						d["artifact"] = file
					}
					if kind == "invalid-event" {
						d["step"] = 300
					}
					if count == 2 && kind == "failed-late" {
						d["state"], d["error"] = "failed", "device unavailable"
					}
					if e := ev(object{"event": "sequence-step", "result": d}); e != nil {
						return nil, e
					}
				}
				if count == 2 && kind == "failed-late" {
					return nil, &stationflash.Failure{Status: 502, Message: "failed late"}
				}
				return object{"steps_completed": len(steps)}, nil
			}
			row := f.stageNamed(t, "payload.bin", []byte("payload"))
			seq := object{"action": "sequence-save", "name": "memory", "script": "stage payload.bin\ncontinue\nwait-usb 1001 uboot 1\ngetvar version", "files": object{"payload.bin": row["id"]}}
			saved := child(f.call(t, "flash-target", seq, 200), "preset")
			target := f.discoverOne(t)
			f.call(t, "flash-target", usbParams(target), 200)
			p := usbParams(target)
			maps.Copy(p, object{"serial": board, "action": "sequence-run", "id": saved["id"], "revision": saved["revision"], "request_id": randomID()})
			if kind == "changed" {
				p["revision"] = strings.Repeat("d", 64)
				f.call(t, "flash-target", p, 409)
				if segments.Load() != 0 {
					t.Fatal("stale revision executed")
				}
				return
			}
			run := func() string { return text(child(f.call(t, "flash-target", p, 202), "task"), "id") }
			id := run()
			task := f.waitJob(t, id)
			out := f.call(t, "flash-events?id="+id+"&after=0", nil, 200)
			if out["next_after"] != out["next_cursor"] || out["gap"] != out["truncated_before"] {
				t.Fatal("cursor aliases")
			}
			raw, _ := json.Marshal(out)
			if strings.Contains(string(raw), f.s.config.Base) || strings.Contains(string(raw), "usb_serial") {
				t.Fatal("private path or descriptor in receipt")
			}
			if kind == "ready" {
				seen := false
				for _, item := range out["events"].([]any) {
					ev := item.(object)
					if ev["step_kind"] == "wait-usb" && ev["observed_stage"] == "uboot" && ev["status"] == "completed" {
						seen = true
					}
				}
				if !seen {
					t.Fatalf("no stage in events: %v", out["events"])
				}
			}
			f.call(t, "flash-events?id="+id+"&target_id="+randomID(), nil, 404)
			if run() != id {
				t.Fatal("replayed sequence")
			}
			success := kind == "ready" || kind == "move"
			n := int32(1)
			if success || kind == "failed-late" {
				n = 2
			}
			if success != (task["state"] == "completed") || segments.Load() != n {
				t.Fatalf("segments %d, task %v %v", segments.Load(), task["state"], task["error"])
			}
			if kind != "unknown" {
				files := f.call(t, "artifact?id="+text(row, "id")+"&serial="+board, nil, 200)
				if child(files, "artifact")["state"] != "ready" {
					t.Fatal("artifact claim retained")
				}
			}
		})
	}
}
