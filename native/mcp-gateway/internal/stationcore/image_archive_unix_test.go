//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestControllerArchiveReference(t *testing.T) {
	for _, action := range []string{"import", "import-archive"} {
		t.Run(action, func(t *testing.T) {
			f := apiStation(t, false)
			ctx, store := t.Context(), f.s.artifacts
			o := stationartifact.Owner{Actor: "web"}
			data := strings.Repeat("local archive", 170000)
			path := filepath.Join(stationTestBase(t), "local image.tar.gz")
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			p := object{"action": action, "path": path, "request_id": randomID()}
			result := workspaceJob(t, f, p)
			row := child(result, "artifact")
			id := text(row, "id")
			if row["sha256"] != fingerprint(data) || row["state"] != "ready" || row["size"] != float64(len(data)) || row["received"] != row["size"] {
				t.Fatal(row)
			}
			if raw, _ := json.Marshal(result); strings.Contains(string(raw), path) {
				t.Fatal("source path leaked to client")
			}
			prefix := filepath.Join(f.s.config.Base, "transfers", id)
			for _, ext := range []string{".part", ".bin"} {
				if _, err := os.Lstat(prefix + ext); !os.IsNotExist(err) {
					t.Fatal("archive was staged", ext, err)
				}
			}
			descriptor, err := os.ReadFile(prefix + ".archive.json")
			if err != nil || len(descriptor) >= 1024 {
				t.Fatal(len(descriptor), err)
			}
			if err = store.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			if _, generic, err := store.Read(ctx, id, o, ""); err == nil {
				generic.Close()
				t.Fatal("a generic transfer opened a local path")
			}
			if _, other, err := store.ReadImage(ctx, id, stationartifact.Owner{Actor: "shared-agent/0123456789abcdef"}, ""); err == nil {
				other.Close()
				t.Fatal("cross-owner read")
			}
			_, reader, err := store.ReadImage(ctx, id, o, "")
			if err != nil {
				t.Fatal(err)
			}
			st, err := reader.Stat()
			if err != nil || !os.SameFile(st, before) || reader.Name() != path {
				t.Fatal("wrong source", err)
			}
			budget, release, err := f.s.imageBudget(ctx, t.TempDir(), st.Size(), reader.LocalArchive())
			if err != nil {
				t.Fatal(err)
			}
			reserved := f.s.flashCache.reserved
			release()
			if budget.total-reserved != st.Size() || f.s.flashCache.reserved != 0 {
				t.Fatal("the existing input must not consume free disk space", budget, reserved)
			}
			if _, err := store.Remove(ctx, id, o); err == nil {
				t.Fatal("deleted pinned source")
			}
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			// Plain uploaded bytes can never select a path on the controller.
			fake := f.stageNamed(t, "other.zip", descriptor)
			_, stream, err := store.ReadImage(ctx, text(fake, "id"), o, "")
			if err != nil {
				t.Fatal(err)
			}
			content, err := io.ReadAll(stream)
			stream.Close()
			if err != nil || string(content) != string(descriptor) {
				t.Fatal("interpreted uploaded data")
			}
			if _, err = store.Remove(ctx, id, o); err != nil {
				t.Fatal(err)
			}
			if _, err = os.Lstat(prefix + ".archive.json"); !os.IsNotExist(err) {
				t.Fatal("reference not removed", err)
			}
			b, err := os.ReadFile(path)
			if err != nil || string(b) != data {
				t.Fatal("source was modified", err)
			}
		})
	}
}

func TestControllerArchiveChanges(t *testing.T) {
	for _, mutation := range []string{"overwrite", "replace", "link", "missing", "during-preparation", "cached"} {
		t.Run(mutation, func(t *testing.T) {
			f := apiStation(t, false)
			dir := stationTestBase(t)
			path := filepath.Join(dir, "source.zip")
			write := func(dest, body string) {
				t.Helper()
				if err := os.WriteFile(dest, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write(path, "before")
			original, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			result := workspaceJob(t, f, object{"action": "import", "path": path, "request_id": randomID()})
			row := child(result, "artifact")
			id, sha := text(row, "id"), text(row, "sha256")
			receipt := filepath.Join(f.s.imageDir(sha), "prepared-"+sha+".json")
			var runs atomic.Int32
			f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
				if op != "prepare-image" || child(q, "artifact")["path"] != path {
					return nil, errors.New("unexpected operation or source")
				}
				runs.Add(1)
				value, err := imageFixture(t, op, q)
				if err == nil && (mutation == "during-preparation" || mutation == "cached") {
					err = os.WriteFile(path, []byte("edited"), 0600)
				}
				return value, err
			}
			switch mutation {
			case "overwrite":
				write(path, "edited")
			case "replace", "link", "missing":
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
				if mutation == "replace" {
					write(path, "edited")
				}
				if mutation == "link" {
					if err := os.Symlink(path+".old", path); err != nil {
						t.Fatal(err)
					}
				}
			case "cached":
				if err := os.MkdirAll(filepath.Dir(receipt), 0700); err != nil {
					t.Fatal(err)
				}
				write(receipt, "{}")
			}
			if mutation == "overwrite" || mutation == "replace" {
				if err := os.Chtimes(path, original.ModTime(), original.ModTime()); err != nil {
					t.Fatal(err)
				}
			}
			task := child(f.call(t, "image-prepare", object{"id": id, "request_id": randomID()}, 202), "task")
			got := f.waitJob(t, text(task, "id"))
			if got["state"] != "failed" || !strings.Contains(text(got, "error"), "镜像包") {
				t.Fatal(got)
			}
			if (runs.Load() == 1) != (mutation == "during-preparation" || mutation == "cached") {
				t.Fatal("unexpected executor call", runs.Load())
			}
			if _, err := os.Stat(receipt); (err == nil) != (mutation == "cached") {
				t.Fatal("invalid receipt cleanup", err)
			}
			if rec := child(f.call(t, "artifact?id="+id, nil, 200), "artifact"); rec["state"] != "ready" {
				t.Fatal(rec)
			}
		})
	}
}

func TestControllerArchiveRAMAndPreview(t *testing.T) {
	f := apiStation(t, false)
	path := filepath.Join(stationTestBase(t), "ram.tgz")
	if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	var prepared, planned atomic.Int32
	d := f.diskSetup(t, func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if child(q, "artifact")["path"] != path {
			return nil, errors.New("preview did not use original archive")
		}
		switch op {
		case "prepare-image":
			prepared.Add(1)
		case "image-plan":
			planned.Add(1)
		case "check-plan":
		default:
			return nil, errors.New("unexpected request")
		}
		return imageFixture(t, op, q)
	})
	p := object{"action": "import-archive", "path": path, "request_id": randomID()}
	result := workspaceJob(t, f, p)
	if result["preparation_task"] != nil || prepared.Load() != 0 {
		t.Fatal("RAM import expanded a flash workspace", result)
	}
	id := text(child(result, "artifact"), "id")
	if replay := workspaceJob(t, f, p); child(replay, "artifact")["id"] != id {
		t.Fatal(replay)
	}
	q := planInput(d, id)
	q["request_id"] = randomID()
	task := child(f.call(t, "flash-plan", q, 202), "task")
	row := f.waitJob(t, text(task, "id"))
	if row["state"] != "completed" || planned.Load() != 1 || prepared.Load() != 1 {
		t.Fatalf("preview %v, %d preparations, %d plans", row["error"], prepared.Load(), planned.Load())
	}
	if raw, _ := json.Marshal(row["result"]); strings.Contains(string(raw), path) {
		t.Fatal("preview exposed archive path")
	}
}

func TestControllerArchiveOutsideWorkspace(t *testing.T) {
	f := apiStation(t, false)
	dir := f.s.imageDir(fingerprint("archive"))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "original.zip")
	if err := os.WriteFile(source, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	f.call(t, "image-workspace", object{"action": "import", "path": source, "request_id": randomID()}, 400)
	if b, err := os.ReadFile(source); err != nil || string(b) != "archive" {
		t.Fatal("workspace cleanup touched the input", err)
	}
}

func TestControllerArchiveRecovery(t *testing.T) {
	f := apiStation(t, false)
	ctx, store := t.Context(), f.s.artifacts
	o := stationartifact.Owner{Actor: "web"}
	path := filepath.Join(t.TempDir(), "original.tar")
	if err := os.WriteFile(path, []byte("archive"), 0600); err != nil {
		t.Fatal(err)
	}
	res := workspaceJob(t, f, object{"action": "import-archive", "path": path, "request_id": randomID()})
	id := text(child(res, "artifact"), "id")
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if row, err := store.Get(ctx, id, o); err != nil || row.State != "ready" {
		t.Fatal("missing external drive must not break recovery", err)
	}
	if _, reader, err := store.ReadImage(ctx, id, o, ""); err == nil {
		reader.Close()
		t.Fatal("detached archive opened")
	}
	ref := filepath.Join(f.s.config.Base, "transfers", id+".archive.json")
	if err := os.WriteFile(ref, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if row, err := store.Get(ctx, id, o); err != nil || row.State != "failed" {
		t.Fatal("damaged reference survived recovery", row, err)
	}
	if b, err := os.ReadFile(path + ".away"); err != nil || string(b) != "archive" {
		t.Fatal("source changed", err)
	}
}

func TestControllerArchiveCancelledWhileHashing(t *testing.T) {
	f := apiStation(t, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	q := stationtask.ImagePrepare{Action: "accept-import"}
	q.Actor, q.RequestID, q.InputDigest, q.Limit = "web", randomID(), fingerprint("test"), 2
	admission, err := f.s.registry.ImagePrepare(ctx, q)
	if err != nil || admission.TaskID == nil {
		t.Fatal(err)
	}
	j := &job{s: f.s, ctx: ctx, id: *admission.TaskID, r: request{actor: q.Actor}}
	if started, err := j.startHostedImage(); err != nil || !started {
		t.Fatal(started, err)
	}
	// FinishArchive receives an already validated physical name from importImage.
	path := filepath.Join(stationTestBase(t), "archive.zip")
	data := strings.Repeat("A", 2<<20)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	initial, err := src.Stat()
	if err != nil {
		t.Fatal(err)
	}
	store := f.s.artifacts
	row, err := store.CreateArchive(ctx, initial.Name(), initial.Size(), j.id)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.bindImageOutput(row.ID, true); err != nil {
		t.Fatal(err)
	}
	_, err = store.FinishArchive(ctx, row.ID, j.id, src, initial, func(done int64) error {
		if done >= initial.Size() {
			t.Fatal("read past cancellation")
		}
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := store.Fail(t.Context(), row.ID, j.id); err != nil {
		t.Fatal(err)
	}
	if err := j.finishHostedImage(nil, err, true); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if task := f.waitJob(t, j.id); task["state"] != "cancelled" {
		t.Fatal(task)
	}
	if files, err := filepath.Glob(filepath.Join(f.s.config.Base, "transfers", row.ID+".*")); err != nil || len(files) != 0 {
		t.Fatal("incomplete artifact left behind", files, err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != data {
		t.Fatal("source changed", err)
	}
}
