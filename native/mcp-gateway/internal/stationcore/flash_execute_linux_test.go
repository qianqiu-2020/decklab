//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
)

func TestExecuteFromVerifiedPreview(t *testing.T) {
	for _, kind := range []string{"verified", "stale", "missing", "changed-scope", "interrupted", "unconfirmed", "verify-fail", "skip-unrequested", "skip-explicit", "cancel", "cleanup-unknown"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			var calls atomic.Int32
			ready, resume := make(chan struct{}), make(chan struct{})
			row := f.stageNamed(t, "fixture.img", []byte("sealed"))
			m := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				if op != "execute" {
					output, err := imageFixture(t, op, q)
					if op == "prepare-image" && err == nil && kind != "skip-explicit" {
						meta, _ := json.Marshal(object{"metadata_version": stationflash.MetadataVersion, "payload_metadata": []any{object{"partition": "os", "sha256": child(q, "artifact")["sha256"], "content": object{"os": object{"id": "debian"}}}}})
						err = os.WriteFile(filepath.Join(text(q, "workspace"), "image-metadata.json"), meta, 0600)
					}
					return output, err
				}
				if calls.Add(1) != 1 {
					t.Error("unconfirmed write repeated")
					return nil, problem(409, "write repeated")
				}
				if q["task_id"] == nil || q["task_id"] != q["attempt_id"] || q["board_serial"] != "BOARD-1" || q["reset_after"] != true || child(q, "plan")["mode"] != "partitions" {
					t.Error("lost plan identity")
				}
				if e := event(object{"event": "progress", "phase": "writing", "done": 6, "total": 6}); e != nil {
					return nil, e
				}
				switch kind {
				case "interrupted":
					return nil, &stationflash.Failure{Status: 502, Message: "partial transfer", Outcome: object{"write_result": "partial", "written_bytes": 3, "system_os": "buildroot"}}
				case "cleanup-unknown":
					return nil, &stationflash.Failure{Status: 502, Message: "worker detached", CleanupUnknown: true}
				case "unconfirmed":
					return nil, problem(502, "lost reply")
				}
				if e := event(object{"event": "progress", "phase": "verifying", "done": 0, "total": 6}); e != nil {
					return nil, e
				}
				result := object{"ok": true, "write_result": "completed", "written_bytes": 6, "verify_result": "verified", "verified_bytes": 6, "boot_result": "reset", "system_os": "buildroot"}
				switch kind {
				case "cancel", "skip-explicit":
					close(ready)
					select {
					case <-resume:
					case <-ctx.Done():
						return nil, ctx.Err()
					case <-time.After(5 * time.Second):
						return nil, problem(502, "test timed out")
					}
					result["verify_result"] = "skipped"
				case "verify-fail":
					result["verify_result"] = "unavailable"
				case "skip-unrequested":
					result["verify_result"] = "skipped"
				}
				return result, nil
			})
			preview := planInput(m, text(row, "id"))
			preview["reset_after"] = true
			job := child(f.call(t, "flash-plan", preview, 202), "task")
			original := f.waitJob(t, text(job, "id"))
			if original["state"] != "completed" {
				t.Fatal(original["state"], original["error"])
			}
			plan := child(child(original, "result"), "plan")
			submit := object{"kind": "flash", "plan_id": plan["plan_id"], "target_id": preview["target_id"], "target_generation": preview["target_generation"], "binding_revision": 1, "request_id": randomID()}
			switch kind {
			case "stale":
				submit["target_generation"] = randomID()
				f.call(t, "task-start", submit, 409)
				if calls.Load() != 0 {
					t.Fatal("stale plan issued")
				}
				return
			case "changed-scope":
				submit["selections"] = []any{}
				f.call(t, "task-start", submit, 400)
				if calls.Load() != 0 {
					t.Fatal("client changed plan")
				}
				return
			case "missing":
				f.call(t, "artifact-delete", object{"id": row["id"], "serial": "BOARD-1"}, 200)
			case "verified":
				patch := maps.Clone(submit)
				patch["retain_backup"] = true
				f.call(t, "task-start", patch, 409)
			}
			start := func() string { return text(child(f.call(t, "task-start", submit, 202), "task"), "id") }
			id := start()
			if kind == "skip-explicit" || kind == "cancel" {
				select {
				case <-ready:
				case <-time.After(3 * time.Second):
					t.Fatalf("verification not entered: %v", f.call(t, "task?id="+id, nil, 200))
				}
				if kind == "skip-explicit" {
					skip := object{"action": "skip-verification", "id": id, "target_id": submit["target_id"], "target_generation": randomID()}
					f.call(t, "flash-selection", skip, 409)
					skip["target_generation"] = submit["target_generation"]
					task := child(f.call(t, "flash-selection", skip, 200), "task")
					if child(task, "flash")["verify_skip_requested"] != true {
						t.Fatal("request not recorded")
					}
					close(resume)
				} else {
					f.call(t, "task-cancel", object{"id": id}, 200)
				}
			}
			task := f.waitJob(t, id)
			if id != start() {
				t.Fatal("resubmitted original request")
			}
			result := child(task, "result")
			if result["plan_id"] != plan["plan_id"] || result["plan_digest"] != plan["digest"] {
				t.Fatalf("plan not preserved: %v", task)
			}
			if kind == "missing" {
				if calls.Load() != 0 || task["state"] != "failed" || result["write_result"] != "not-started" {
					t.Fatal(task)
				}
				return
			}
			if calls.Load() != 1 {
				t.Fatalf("calls %d: %v", calls.Load(), task)
			}
			wantOS := ""
			if kind == "verified" {
				wantOS = "debian"
			}
			if result["system_os"] != wantOS || child(task, "flash")["system_os"] != wantOS {
				t.Fatalf("unconfirmed or stale OS: result=%v receipt=%v, want %q", result["system_os"], child(task, "flash")["system_os"], wantOS)
			}
			_, family, err := f.s.loginProfile(t.Context(), view{f.a, f.a.board}, profile{})
			if err != nil || family != wantOS {
				t.Fatalf("login family=%q, want %q: %v", family, wantOS, err)
			}
			switch kind {
			case "verified":
				if task["state"] != "completed" || task["outcome"] != "verified" || result["verify_result"] != "verified" {
					t.Fatal(task)
				}
			case "skip-explicit":
				if task["state"] != "completed" || task["outcome"] != "acknowledged" || result["verify_result"] != "skipped" {
					t.Fatal(task)
				}
			case "cancel":
				if task["state"] != "cancelled" || task["outcome"] != "unknown" {
					t.Fatal(task)
				}
			case "interrupted":
				if result["write_result"] != "partial" {
					t.Fatal(task)
				}
			case "cleanup-unknown":
				if child(task, "flash")["recovery_required"] != true {
					t.Fatal(task)
				}
			default:
				if task["state"] != "failed" || task["outcome"] != "unknown" {
					t.Fatal(task)
				}
			}
			if kind == "verified" {
				submit["temporary_snapshot"] = true
				f.call(t, "task-start", submit, 409)
			}
			artifact := child(f.call(t, "artifact?id="+text(row, "id")+"&serial=BOARD-1", nil, 200), "artifact")
			if (artifact["state"] == "claimed") != (kind == "cleanup-unknown") {
				t.Fatalf("unexpected image state %v", artifact["state"])
			}
			if kind == "cleanup-unknown" {
				flash := child(task, "flash")
				recover := object{"id": id, "attempt_id": flash["attempt_id"], "confirm_stopped": true, "reason": "Confirmed test executor stopped", "target_id": submit["target_id"], "target_generation": submit["target_generation"]}
				for k, v := range (object{"attempt_id": randomID(), "target_generation": randomID(), "reason": " ", "confirm_stopped": false}) {
					bad := maps.Clone(recover)
					bad[k] = v
					status := 409
					if k == "reason" || k == "confirm_stopped" {
						status = 400
					}
					f.call(t, "flash-recovery", bad, status)
				}
				_, reader, e := f.s.artifacts.Read(t.Context(), text(row, "id"), stationartifact.Owner{Actor: "web"}, id)
				if e != nil {
					t.Fatal(e)
				}
				f.call(t, "flash-recovery", recover, 409)
				reader.Close()
				for range 2 {
					resumed := child(f.call(t, "flash-recovery", recover, 200), "task")
					proof := child(resumed, "flash", "recovery_confirmation")
					if proof["attempt_id"] != flash["attempt_id"] || proof["reason"] != recover["reason"] || resumed["state"] != task["state"] || resumed["outcome"] != task["outcome"] || calls.Load() != 1 {
						t.Fatal("recovery changed outcome", proof)
					}
				}
				if after := child(f.call(t, "artifact?id="+text(row, "id")+"&serial=BOARD-1", nil, 200), "artifact"); after["state"] != "ready" {
					t.Fatal("image not released")
				}
			}
		})
	}
}
