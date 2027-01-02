//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

// Leave exactly the records a crash between claiming the upload and
// recording the executor result would leave. No physical device is opened.
func unfinishedPreparation(t *testing.T, f *apiFixture, file object, actor, key string, tracked bool) string {
	t.Helper()
	ctx := t.Context()
	id, sha, serial := text(file, "id"), text(file, "sha256"), text(file, "serial")
	q := stationtask.ImagePrepare{Action: "accept", ArtifactID: id}
	q.Actor, q.Serial, q.RequestID, q.Limit = actor, serial, key, 4
	q.InputDigest = fingerprint(stationconfig.ASCIIJSON(object{"kind": "image-prepare", "artifact_id": id, "sha256": sha, "serial": serial}))
	accepted, err := f.s.registry.ImagePrepare(ctx, q)
	if err != nil || accepted.TaskID == nil {
		t.Fatalf("accept: %+v %v", accepted, err)
	}
	task := *accepted.TaskID
	if ok, err := f.s.registry.Queue(ctx, stationtask.QueueRequest{TaskID: task, Operation: "claim", TracksOutcome: true}); err != nil || !ok {
		t.Fatalf("claim: %t %v", ok, err)
	}
	q.Action, q.TaskID, q.Event, q.Workspace = "state", task, "begin", f.s.imageDir(sha)
	q.TrackedWorker = tracked
	if result, err := f.s.registry.ImagePrepare(ctx, q); err != nil || !result.Changed {
		t.Fatalf("begin: %+v %v", result, err)
	}
	if _, err := f.s.artifacts.Claim(ctx, id, stationartifact.Owner{Actor: q.Actor, Serial: &serial}, task); err != nil {
		t.Fatal(err)
	}
	return task
}

func TestRestartResumesStoppedImagePreparation(t *testing.T) {
	opts, port := prepareAPIStation(t, false, 0)
	f := openAPIStation(t, opts, port)
	file := f.stageNamed(t, "disk.img", []byte(strings.Repeat("abcd", 4096)))
	key := randomID()
	id := unfinishedPreparation(t, f, file, "web", key, false)
	ctx, finish := stationowner.WithTask(t.Context(), opts.Base, id)
	cmd := exec.Command("/bin/sh", "-c", "read line || :")
	if err := stationowner.InheritTask(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	})
	finish() // orphan holds the original worker lock
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	program := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	prepare := stationflash.Executor(program, f.s.flashRoot())
	opts.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			panic("recovery must not touch the board")
		}
		calls.Add(1)
		if program != "" {
			return prepare(ctx, op, q, event)
		}
		return object{"artifact_sha256": child(q, "artifact")["sha256"], "files": []any{object{"name": "image.bin"}}}, nil
	}
	f = openAPIStation(t, opts, port)
	original := f.waitJob(t, id)
	if original["state"] != "interrupted" || original["image_recovery_pending"] != true || child(original, "flash")["recovery_required"] != true || calls.Load() != 0 {
		t.Fatalf("live helper lost its hold: %v", original)
	}
	byRequest := child(f.call(t, "task?request_id="+key, nil, 200), "task")
	list := f.call(t, "tasks", nil, 200)["tasks"].([]any)
	if len(list) != 1 || list[0].(object)["id"] != id || list[0].(object)["image_recovery_pending"] != true ||
		byRequest["id"] != id || byRequest["image_recovery_pending"] != true {
		t.Fatalf("reconnect lost pending recovery: list=%v request=%v", list, byRequest["image_recovery_pending"])
	}
	// A live artifact reader also postpones cleanup. It must not consume
	// the surviving launcher's only proof of termination.
	_, reader, err := f.s.artifacts.Read(t.Context(), text(file, "id"), stationartifact.Owner{Actor: "web"}, id)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err = in.Close(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(450 * time.Millisecond)
	if attempts, err := f.s.registry.InterruptedImages(t.Context()); err != nil || len(attempts) != 1 || calls.Load() != 0 {
		t.Fatal("released a source while it was still being read", attempts, err)
	}
	reader.Close()
	var recovered object
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		recovered = f.waitJob(t, id)
		if child(child(recovered, "flash"), "recovery_confirmation")["retry_task_id"] != nil && recovered["image_recovery_pending"] == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	details := child(recovered, "flash")
	confirmation := child(details, "recovery_confirmation")
	next := text(confirmation, "retry_task_id")
	if recovered["state"] != "interrupted" || details["recovery_required"] != false || details["cleanup_confirmed"] != true || confirmation["actor"] != "collector" || next == "" || next == id {
		t.Fatalf("stopped preparation still needs manual recovery or lost the retry: %v", recovered)
	}
	done := f.waitJob(t, next)
	if done["state"] != "completed" || child(done, "flash")["retry_of"] != id || calls.Load() != 1 {
		t.Fatal(done, calls.Load())
	}
	if replay := child(f.call(t, "image-prepare", object{"id": file["id"], "request_id": key}, 202), "task"); replay["id"] != id {
		t.Fatal("old request was replayed as a new attempt", replay)
	}
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f = openAPIStation(t, opts, port)
	item := f.call(t, "image-library", nil, 200)["artifacts"].([]any)[0].(object)
	// The library also verifies the on-disk receipt, which only the real
	// host executor writes. Both paths must keep the task and original.
	if f.waitJob(t, next)["state"] != "completed" || item["state"] != "ready" || calls.Load() != 1 ||
		(program != "" && child(item, "preparation_task")["id"] != next) {
		t.Fatal(item, calls.Load())
	}
}

func waitForImageRelease(t *testing.T, f *apiFixture, id string) object {
	t.Helper()
	for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
		detail := child(f.waitJob(t, id), "flash")
		if detail["recovery_required"] == false {
			if detail["cleanup_confirmed"] != true || child(detail, "recovery_confirmation")["actor"] != "collector" {
				t.Fatal(detail)
			}
			return detail
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("cache hold was not released")
	return nil
}

func TestRestartImageRetryCannotLoop(t *testing.T) {
	opts, port := prepareAPIStation(t, false, 0)
	f := openAPIStation(t, opts, port)
	file := f.stageNamed(t, "disk.img", []byte("interrupted"))
	entered := make(chan struct{}, 2)
	opts.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-image" {
			panic("unexpected board operation")
		}
		entered <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	// No attached UART when the journal is fenced, as on a host-only
	// download. Serial capture must not run against a closed registry.
	open := func() *apiFixture {
		s := newTestStation(t, opts)
		server := httptest.NewServer(s)
		t.Cleanup(server.Close)
		return &apiFixture{s: s, server: server, client: f.client}
	}
	f = open()
	task := child(f.call(t, "image-prepare", object{"id": file["id"]}, 202), "task")
	first := text(task, "id")
	var retry string
	for attempt := range 2 {
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatalf("attempt %d never started", attempt)
		}
		if attempt == 1 {
			retry = text(child(waitForImageRelease(t, f, first), "recovery_confirmation"), "retry_task_id")
			if retry == "" || retry == first {
				t.Fatal("retry is not linked")
			}
		}
		// A lost journal means the worker cannot record cleanup. Even
		// without a child process the collector must reconcile its hold.
		f.s.registry.Fence()
		if err := f.s.Close(); err != nil {
			t.Fatal(err)
		}
		f = open()
	}
	d := waitForImageRelease(t, f, retry)
	if d["retry_of"] != first || child(d, "recovery_confirmation")["retry_task_id"] != nil {
		t.Fatal(d)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	if len(entered) != 0 {
		t.Fatal("second interruption started a retry loop")
	}
}

func TestRestartCancelledPreparationOnlyReleases(t *testing.T) {
	opts, port := prepareAPIStation(t, false, 0)
	f := openAPIStation(t, opts, port)
	file := f.stageNamed(t, "disk.img", []byte("cancelled"))
	id := unfinishedPreparation(t, f, file, "web", randomID(), true)
	if ok, err := f.s.registry.Queue(t.Context(), stationtask.QueueRequest{Operation: "cancel", TaskID: id, Requester: "web"}); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	opts.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
		panic("replayed a cancelled task")
	}
	f = openAPIStation(t, opts, port)
	d := waitForImageRelease(t, f, id)
	row := child(f.call(t, "artifact?id="+text(file, "id"), nil, 200), "artifact")
	if row["state"] != "ready" || child(d, "recovery_confirmation")["retry_task_id"] != nil || f.waitJob(t, id)["cancel_requested"] != true {
		t.Fatal(row, d)
	}
}

func TestRestartImageOnlyRetriesStoredUploads(t *testing.T) {
	for _, mode := range []string{"archive", "ambiguous-archive", "revoked", "legacy-no-proof", "bad-lock", "changed-request", "directory"} {
		t.Run(mode, func(t *testing.T) {
			opts, port := prepareAPIStation(t, false, 0)
			f := openAPIStation(t, opts, port)
			var file object
			actor := "web"
			switch mode {
			case "revoked":
				actor = "shared-agent/0123456789abcdef"
				serial := f.a.serial()
				upload := child(f.call(t, "artifact-create", object{"actor": actor, "serial": serial,
					"connection_id": f.a.id, "name": "disk.img", "size": 3}, 200), "artifact")
				f.call(t, "artifact-append", object{"actor": actor, "serial": serial, "id": upload["id"], "offset": 0, "data_b64": "YWJj"}, 200)
				file = child(f.call(t, "artifact-seal", object{"actor": actor, "serial": serial, "id": upload["id"]}, 200), "artifact")

			case "archive", "ambiguous-archive":
				archive := filepath.Join(t.TempDir(), "removable.tar.gz")
				if err := os.WriteFile(archive, []byte("external"), 0600); err != nil {
					t.Fatal(err)
				}
				file = child(workspaceJob(t, f, object{"action": "import-archive", "path": archive, "request_id": randomID()}), "artifact")
				if mode == "ambiguous-archive" {
					// A stray blob must not convert an external archive into
					// an upload that the collector can automatically reopen.
					path := filepath.Join(opts.Base, "transfers", text(file, "id")+".bin")
					if err := os.WriteFile(path, []byte("external"), 0600); err != nil {
						t.Fatal(err)
					}
				}
			case "directory":
				file = f.stageNamed(t, "example.directory", []byte("not a local archive"))
			default:
				file = f.stageNamed(t, "disk.img", []byte(mode))
			}
			id := unfinishedPreparation(t, f, file, actor, randomID(), mode != "legacy-no-proof")
			if mode == "revoked" {
				if _, err := f.s.grants.Block(t.Context(), actor, 1); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "bad-lock" {
				if err := os.Symlink("missing", filepath.Join(opts.Base, ".worker-"+id+".lock")); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "changed-request" {
				db, err := openFixtureRegistry(f.s)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.ExecContext(t.Context(), "UPDATE flash_requests SET input_digest=? WHERE task_id=?", strings.Repeat("f", 64), id); err != nil {
					t.Fatal(err)
				}
				db.Close()
			}
			if err := f.s.Close(); err != nil {
				t.Fatal(err)
			}
			opts.Flash = func(context.Context, string, object, stationflash.EventSink) (object, error) {
				panic("reopened unverified or external source")
			}
			f = openAPIStation(t, opts, port)
			task := f.waitJob(t, id)
			for deadline := time.Now().Add(4 * time.Second); task["image_recovery_pending"] == true && time.Now().Before(deadline); {
				time.Sleep(25 * time.Millisecond)
				task = f.waitJob(t, id)
			}
			if task["image_recovery_pending"] != nil {
				t.Fatal("unfinished image check", mode)
			}
			d := child(task, "flash")
			if mode == "legacy-no-proof" || mode == "bad-lock" {
				if d["recovery_required"] != true || d["recovery_confirmation"] != nil {
					t.Fatal(d)
				}
			} else if d = waitForImageRelease(t, f, id); child(d, "recovery_confirmation")["retry_task_id"] != nil {
				t.Fatal(d)
			}
		})
	}
}
