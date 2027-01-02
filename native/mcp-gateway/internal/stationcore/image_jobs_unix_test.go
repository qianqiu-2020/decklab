//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestOfflineImagePreparation(t *testing.T) {
	program := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if program == "" {
		t.Skip("host image helper not selected")
	}
	f := apiStation(t, false)
	file := f.stageNamed(t, "disk.img", []byte(strings.Repeat("abcd", 4096)))
	exe := stationflash.Executor(program, f.s.flashRoot())
	var runs atomic.Int32
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			panic("host-only test cannot dispatch USB")
		}
		runs.Add(1)
		return exe(ctx, op, q, event)
	}
	m := object{"id": file["id"], "request_id": randomID()}
	first := child(f.call(t, "image-prepare", m, 202), "task")
	id := text(first, "id")
	if second := child(f.call(t, "image-prepare", m, 202), "task"); second["id"] != id {
		t.Fatal(second)
	}
	row := f.waitJob(t, id)
	raw, _ := json.Marshal(row["result"])
	if row["state"] != "completed" || child(row, "flash")["cleanup_confirmed"] != true || child(row, "progress")["phase"] != "image-preparation-ready" || strings.Contains(string(raw), f.s.config.Base) {
		t.Fatal(row)
	}
	delete(m, "request_id")
	if again := child(f.call(t, "image-prepare", m, 202), "task"); again["id"] != id || runs.Load() != 1 {
		t.Fatal("prepared image was not reused", again)
	}
	if q := child(f.call(t, "artifact?id="+text(file, "id"), nil, 200), "artifact"); q["state"] != "ready" {
		t.Fatal(q)
	}
	dir := f.s.imageDir(text(file, "sha256"))
	if e := os.Remove(filepath.Join(dir, "image-metadata.json")); e != nil {
		t.Fatal(e)
	}
	if fresh := child(f.call(t, "image-prepare", m, 202), "task"); fresh["id"] == id {
		t.Fatal("obsolete receipt reused")
	} else {
		f.waitJob(t, text(fresh, "id"))
	}
}

func TestOwnerFindsInterruptedDelegatedImageInLibrary(t *testing.T) {
	f := apiStation(t, false)
	const agent = "shared-agent/0123456789abcdef"
	serial := f.a.serial()
	file := child(f.call(t, "artifact-create", object{"actor": agent, "serial": serial,
		"connection_id": f.a.id, "name": "Debian-K3.img", "size": 3}, 200), "artifact")
	q := object{"actor": agent, "serial": serial, "id": file["id"]}
	f.call(t, "artifact-append", object{"actor": agent, "serial": serial, "id": file["id"],
		"offset": 0, "data_b64": base64.StdEncoding.EncodeToString([]byte("abc"))}, 200)
	f.call(t, "artifact-seal", q, 200)
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		return nil, &stationflash.Failure{Message: "worker cleanup unconfirmed", CleanupUnknown: true}
	}
	task := f.waitJob(t, text(child(f.call(t, "image-prepare", q, 202), "task"), "id"))
	if child(task, "flash")["recovery_required"] != true {
		t.Fatal(task)
	}
	for _, viewer := range []request{
		{ctx: t.Context(), actor: "web"},
		{ctx: t.Context(), actor: "shared-agent/9876543210abcdef", owner: true},
	} {
		if receipt, err := f.s.latestPreparation(viewer, text(file, "id")); err != nil || receipt != nil {
			t.Fatalf("unrelated viewer received another actor's task: %v, %v", receipt, err)
		}
	}
	row := f.call(t, "devices?session_activity=1", nil, 200)["devices"].([]any)[0].(object)
	if row["task_busy"] != false || row["task_activity"] != nil {
		t.Errorf("a cache hold made the device unavailable: %v", row["task_activity"])
	}
	images := f.call(t, "image-library", nil, 200)["artifacts"].([]any)
	image := images[0].(object)
	prep := child(image, "preparation_task")
	if image["id"] != file["id"] || image["state"] != "claimed" || prep["id"] != task["id"] || child(prep, "flash")["recovery_required"] != true {
		t.Errorf("owner cannot find the task for the claimed package: %v", image)
	}
	receipt := child(f.call(t, "image-prepare", object{"action": "recover", "task_id": task["id"],
		"attempt_id": child(task, "flash")["attempt_id"], "confirm_stopped": true, "reason": "fixture helper exited"}, 200), "task")
	if receipt["state"] != task["state"] || child(receipt, "flash")["recovery_required"] != false {
		t.Fatal(receipt)
	}
	released := f.call(t, "image-library?serial="+serial, nil, 200)["artifacts"].([]any)[0].(object)
	if released["state"] != "ready" || child(released, "preparation_task")["id"] != task["id"] {
		t.Fatalf("missing original receipt after release: %v", released)
	}
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			panic("cache preparation must not touch a board")
		}
		return object{"artifact_sha256": child(q, "artifact")["sha256"], "files": []any{object{"name": "image.bin"}}}, nil
	}
	newTask := child(f.call(t, "image-prepare", object{"id": file["id"]}, 202), "task")
	if done := f.waitJob(t, text(newTask, "id")); done["state"] != "completed" || done["id"] == task["id"] {
		t.Fatal(done)
	}
}

func TestImagePreparationRecoveryUsesOriginalBoardScope(t *testing.T) {
	f := apiStation(t, false)
	f.s.config.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
		return nil, &stationflash.Failure{Message: "worker cleanup unconfirmed", CleanupUnknown: true}
	}
	const actor = "shared-agent/0123456789abcdef"
	file := f.stageNamed(t, "disk.img", []byte("cached"))
	job := child(f.call(t, "image-prepare", object{"id": file["id"]}, 202), "task")
	task := f.waitJob(t, text(job, "id"))
	confirm := object{"action": "recover", "task_id": task["id"], "attempt_id": child(task, "flash")["attempt_id"],
		"actor": actor, "serial": f.a.serial(), "confirm_stopped": true, "reason": "fixture worker exited"}
	attempt := func(serial string, want int) object {
		t.Helper()
		body, _ := json.Marshal(confirm)
		req, err := http.NewRequest("POST", f.server.URL+"/api/image-prepare", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		header, _ := json.Marshal(object{"actor": actor, "serial": serial})
		req.Header.Set("X-DeckLab-Recovery-Maintainer", string(header))
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var got object
		if err = json.NewDecoder(resp.Body).Decode(&got); err != nil || resp.StatusCode != want {
			t.Fatalf("image recovery: want %d got %d %v", want, resp.StatusCode, got["error"])
		}
		return got
	}
	attempt("OTHER-BOARD", 403)
	got := attempt(f.a.serial(), 200)
	row := child(got, "task")
	if got["recovered_by"] != actor || got["audit_pending"] != nil || row["id"] != task["id"] ||
		row["state"] != task["state"] || child(row, "flash")["recovery_required"] != false {
		t.Fatal(got)
	}
	f.expect(t, "")
}

func TestImagePreparationRecovery(t *testing.T) {
	f := apiStation(t, false)
	row := f.stageNamed(t, "disk.img", []byte("cached"))
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		return nil, &stationflash.Failure{Message: "worker cleanup unconfirmed", CleanupUnknown: true}
	}
	p := object{"id": row["id"]}
	id := text(child(f.call(t, "image-prepare", p, 202), "task"), "id")
	task := f.waitJob(t, id)
	detail := child(task, "flash")
	if task["state"] != "failed" || detail["recovery_required"] != true || detail["cleanup_confirmed"] != false {
		t.Fatal(task)
	}
	if again := child(f.call(t, "image-prepare", p, 202), "task"); again["id"] != id {
		t.Fatal(again)
	}
	f.call(t, "artifact-delete", p, 409)
	confirm := object{"action": "recover", "task_id": id, "attempt_id": randomID(), "confirm_stopped": true, "reason": "fixture worker exited"}
	f.call(t, "image-prepare", confirm, 409)
	confirm["attempt_id"] = detail["attempt_id"]
	for range 2 {
		task := child(f.call(t, "image-prepare", confirm, 200), "task")
		if task["state"] != "failed" || child(task, "flash")["recovery_required"] != false || child(child(task, "flash"), "recovery_confirmation")["reason"] != confirm["reason"] {
			t.Fatal(task)
		}
	}
	if got := child(f.call(t, "artifact?id="+text(row, "id"), nil, 200), "artifact"); got["state"] != "ready" {
		t.Fatal(got)
	}
}
func TestAutoPrepareImages(t *testing.T) {
	f := apiStation(t, false)
	var calls atomic.Int32
	gate := make(chan struct{})
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if e := event(object{"phase": "checking-image-sha256", "done": int64(2), "total": 3}); e != nil {
			return nil, e
		}
		calls.Add(1)
		select {
		case <-gate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return object{"artifact_sha256": child(q, "artifact")["sha256"], "files": []any{object{"name": "image.bin"}}}, nil
	}
	f.s.config.FetchImage = func(context.Context, stationimage.FetchRequest) (*http.Response, error) {
		return &http.Response{StatusCode: 200, ContentLength: 3, Body: io.NopCloser(strings.NewReader("abc"))}, nil
	}
	id := text(child(f.call(t, "image-download", object{"url": "https://images.example.test/disk.img", "request_id": randomID()}, 202), "task"), "id")
	downloaded := f.waitJob(t, id)
	task := child(child(downloaded, "result"), "preparation_task")
	if downloaded["state"] != "completed" || task["kind"] != "image-prepare" {
		t.Fatal(downloaded)
	}
	for deadline := time.Now().Add(time.Second); calls.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	f.call(t, "task-cancel", object{"id": task["id"]}, 200)
	if cancelled := f.waitJob(t, text(task, "id")); cancelled["state"] != "cancelled" || child(cancelled, "flash")["cleanup_confirmed"] != true {
		t.Fatal(cancelled)
	}
	close(gate)
	for _, suffix := range []string{".img", ".txt", ".ZIP"} {
		file := child(f.call(t, "artifact-create", object{"name": "file" + suffix, "size": 3, "serial": "BOARD-1", "connection_id": f.a.id}, 200), "artifact")
		f.call(t, "artifact-append", object{"serial": "BOARD-1", "id": file["id"], "offset": 0, "data_b64": base64.StdEncoding.EncodeToString([]byte("def"))}, 200)
		seal := f.call(t, "artifact-seal", object{"id": file["id"], "prepare_image": true, "serial": "BOARD-1"}, 200)
		if suffix == ".txt" {
			if seal["preparation_task"] != nil {
				t.Fatal(seal)
			}
			continue
		}
		if row := f.waitJob(t, text(child(seal, "preparation_task"), "id")); row["state"] != "completed" {
			t.Fatal(row)
		}
	}
	if calls.Load() != 3 {
		t.Fatal(calls.Load())
	}
}

func TestLocalImportOptInAndFormat(t *testing.T) {
	for _, test := range []struct {
		name     string
		enabled  bool
		decoder  string
		parallel bool
	}{
		{"first.tar.gz", false, "", false}, {"next.tar.gz", true, "pgzip", true},
		{"small.tar.gz", true, "pgzip", false}, {"x64.tar.gz", true, "rapidgzip", false},
		{"file.tgz", true, "", false}, {"file.zip", true, "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := apiStation(t, false)
			f.s.config.RapidGzip = test.enabled
			var normal, fast atomic.Int32
			runner := func(counter *atomic.Int32) stationflash.Execute {
				return func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
					if op != "prepare-image" {
						panic("unexpected operation")
					}
					counter.Add(1)
					artifact := child(q, "artifact")
					digest := text(artifact, "sha256")
					seal := filepath.Join(text(q, "workspace"), "prepared-"+digest+".json")
					// Never infer a new invocation's decoder from the on-disk receipt.
					raw, _ := json.Marshal(object{"artifact_sha256": digest, "files": []any{object{"name": "file.bin"}}, "decoder": "stale", "parallel_readback": true})
					if err := os.WriteFile(seal, raw, 0600); err != nil {
						return nil, err
					}
					out := object{"ok": true, "artifact_sha256": digest, "receipt_path": seal, "reused": normal.Load()+fast.Load() > 1}
					if counter == &fast {
						out["decoder"] = test.decoder
						if test.parallel {
							out["parallel_readback"] = true
						}
					}
					return out, nil
				}
			}
			f.s.config.Flash, f.s.config.LocalImport = runner(&normal), runner(&fast)
			file := f.stageNamed(t, test.name, []byte("demo"))
			// Force the second request through the executor. An existing receipt,
			// even one needing revalidation, must always use the original path.
			for round := range 2 {
				request := object{"id": file["id"], "request_id": randomID()}
				task := child(f.call(t, "image-prepare", request, 202), "task")
				row := f.waitJob(t, text(task, "id"))
				if row["state"] != "completed" {
					t.Fatal(row)
				}
				again := child(f.call(t, "image-prepare", request, 202), "task")
				prep := child(child(again, "result"), "preparation")
				if again["id"] != task["id"] || prep["receipt_path"] != nil || prep["reused"] != (round == 1) {
					t.Fatal("request replay", again)
				}
				if round == 0 && test.decoder != "" {
					if fast.Load() != 1 || prep["decoder"] != test.decoder || (prep["parallel_readback"] == true) != test.parallel {
						t.Fatal("import result", prep)
					}
				} else if prep["decoder"] != nil || prep["parallel_readback"] != nil {
					t.Fatal("unexpected stale import result", prep)
				}
			}
			if normal.Load()+fast.Load() != 2 || (fast.Load() == 1) != (test.decoder != "") {
				t.Fatal(normal.Load(), fast.Load())
			}
		})
	}
}

// A large local extraction can delay the progress transaction on the same
// disk beyond the registry's two-second slow-write warning.
func TestHostedImageProgressWaitsForRegistry(t *testing.T) {
	f := apiStation(t, false)
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	input := f.stageNamed(t, "slow.zip", []byte("input"))
	var slow atomic.Bool
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			panic("unexpected action")
		}
		tx, err := db.Begin()
		if err != nil {
			return nil, err
		}
		done := make(chan error, 1)
		time.AfterFunc(2700*time.Millisecond, func() {
			slow.Store(f.s.registry.Degraded())
			done <- tx.Rollback()
		})
		err = event(object{"event": "progress", "phase": "expanding-image", "done": int64(1), "total": int64(5)})
		if e := <-done; e != nil {
			return nil, e
		}
		if err != nil {
			return nil, err
		}
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		return imageFixture(t, op, q)
	}
	task := child(f.call(t, "image-prepare", object{"id": input["id"]}, 202), "task")
	row := f.waitJob(t, text(task, "id"))
	if !slow.Load() || row["state"] != "completed" || f.s.registry.Lost() {
		t.Fatalf("slow=%v state=%v err=%v", slow.Load(), row["state"], row["error"])
	}
}

func TestCancelImagePayloadCheckWaitsForCleanup(t *testing.T) {
	f := apiStation(t, false)
	file := f.stageNamed(t, "disk.img", []byte(strings.Repeat("abcd", 4096)))
	checking, stopped, cleanup := make(chan struct{}), make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-cleanup:
		default:
			close(cleanup)
		}
	}()
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			t.Errorf("unexpected operation %s", op)
			return nil, context.Canceled
		}
		if err := event(object{"event": "progress", "phase": "checking-payloads", "done": 21, "total": 100}); err != nil {
			return nil, err
		}
		close(checking)
		<-ctx.Done()
		close(stopped)
		<-cleanup
		return nil, ctx.Err()
	}
	m := object{"id": file["id"], "request_id": randomID()}
	start := child(f.call(t, "image-prepare", m, 202), "task")
	id := text(start, "id")
	select {
	case <-checking:
	case <-time.After(5 * time.Second):
		t.Fatalf("did not reach checking-payloads: %+v", start)
	}
	cancel := func() object { return child(f.call(t, "task-cancel", object{"id": id}, 200), "task") }
	first := cancel()
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive cancellation")
	}
	at := first["cancel_requested_at"]
	if at == nil || first["cancel_requested"] != true || first["cancel_effective"] != false || first["cancel_wait_seconds"] == nil || first["cancel_hint"] == nil || first["elapsed_seconds"] == nil || first["state"] != "running" || child(first, "progress")["phase"] != "checking-payloads" {
		t.Fatal(first)
	}
	if again := cancel(); again["cancel_requested_at"] != at || again["state"] != "running" {
		t.Fatal(again)
	}
	close(cleanup)
	last := f.waitJob(t, id)
	if last["state"] != "cancelled" || last["cancel_effective"] != true || last["cancel_hint"] != nil || last["cancel_requested_at"] != at || child(last, "flash")["cleanup_confirmed"] != true {
		t.Fatal(last)
	}
}
