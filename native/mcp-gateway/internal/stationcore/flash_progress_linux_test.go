//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationflash"
)

func TestFlashProgressJournal(t *testing.T) {
	f := apiStation(t, false)
	var plans, writes atomic.Int32
	params := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		switch op {
		case "prepare-image":
			if e := event(object{"event": "progress", "phase": "checking-image-sha256", "done": 1, "total": 6}); e != nil {
				return nil, e
			}
		case "check-plan":
			plans.Add(1)
		case "execute":
			writes.Add(1)
			if e := event(object{"event": "progress", "phase": "writing", "storage": "mmc:0", "partition": "os", "done": 3, "total": 6}); e != nil {
				return nil, e
			}
			return object{"ok": true, "write_result": "completed", "verify_result": "verified", "written_bytes": 6, "verified_bytes": 6}, nil
		}
		return imageFixture(t, op, q)
	})
	var plan object
	for i := range 2 {
		file := f.stageNamed(t, "fixture.img", []byte("sealed"))
		q := planInput(params, text(file, "id"))
		q["request_id"] = randomID()
		id := text(child(f.call(t, "flash-plan", q, 202), "task"), "id")
		row := f.waitJob(t, id)
		if row["state"] != "completed" {
			t.Fatal(row["state"], row["error"])
		}
		if replay := text(child(f.call(t, "flash-plan", q, 202), "task"), "id"); replay != id || plans.Load() != int32(i+1) {
			t.Fatal("duplicate inspection")
		}
		progress := child(row, "flash", "preview_progress")
		stages, _ := progress["stages"].([]any)
		if len(stages) != 7 || progress["active"] != false || progress["state"] != "completed" || progress["sample_count"] != float64(i) || stages[1].(object)["state"] != "completed" || stages[6].(object)["phase"] != "sealing-preview" || stages[6].(object)["estimated_seconds"] == nil {
			t.Fatalf("invalid stages %v", progress)
		}
		plan = child(row, "result", "plan")
	}
	submit := object{"kind": "flash", "plan_id": plan["plan_id"], "target_id": params["target_id"], "target_generation": params["target_generation"], "binding_revision": 1, "request_id": randomID()}
	start := func() string { return text(child(f.call(t, "task-start", submit, 202), "task"), "id") }
	id := start()
	row := f.waitJob(t, id)
	progress := child(row, "progress")
	if row["state"] != "completed" || progress["partition_total"] != float64(6) || progress["partition_done"] != float64(3) || progress["step_started_ms"] == nil {
		t.Fatal(row["state"], row["error"], progress)
	}
	if start() != id || writes.Load() != 1 {
		t.Fatal("duplicate submission")
	}
}

func TestFlashProgressOfflineExecutor(t *testing.T) {
	program := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if program == "" {
		t.Skip("optional isolated host image executor")
	}
	for _, mode := range []string{"image-prepare", "flash-plan"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			file := f.stageNamed(t, "disk.img", []byte(strings.Repeat("abcd", 4096)))
			run := stationflash.Executor(program, f.s.flashRoot())
			var runs atomic.Int32
			prepare := func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
				if op == "image-plan" || op == "check-plan" {
					return imageFixture(t, op, q)
				}
				if op != "prepare-image" || q["device"] != nil || runs.Add(1) != 1 {
					panic("unexpected executor dispatch")
				}
				return run(ctx, op, q, sink)
			}
			params := object{"id": file["id"], "request_id": randomID()}
			if mode == "flash-plan" {
				params = planInput(f.diskSetup(t, prepare), text(file, "id"))
			} else {
				f.s.config.Flash = prepare
			}
			start := func() string { return text(child(f.call(t, mode, params, 202), "task"), "id") }
			id := start()
			row := f.waitJob(t, id)
			p := child(row, "flash", "preview_progress")
			if row["state"] != "completed" || p["state"] != "completed" || p["active"] != false || start() != id || runs.Load() != 1 {
				t.Fatal(row["state"], row["error"], p)
			}
			if mode == "image-prepare" {
				if p["executor"] != "image-preparation:local" {
					t.Fatal("bad preparation history")
				}
				f.call(t, "flash-events?id="+id+"&after=0", nil, 404)
				return
			}
			out := f.call(t, "flash-events?id="+id+"&after=0", nil, 200)
			events, _ := out["events"].([]any)
			var first, last object
			for _, value := range events {
				d := value.(object)
				if d["event"] == "executor-start" {
					first = d
				}
				if d["event"] == "executor-end" {
					last = d
				}
			}
			if first["operation"] != "prepare-image" || last["invocation"] != first["invocation"] || first["image_sha256"] != file["sha256"] || len(text(first, "executor_sha256")) != 64 || first["received_ms"] == nil || last["elapsed_ms"] == nil {
				t.Fatal("missing evidence")
			}
			if raw, _ := json.Marshal(out); strings.Contains(string(raw), f.s.config.Base) || strings.Contains(string(raw), program) {
				t.Fatal("private paths in evidence")
			}
		})
	}
}
