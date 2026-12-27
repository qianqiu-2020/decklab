//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func workSource(t *testing.T) string {
	t.Helper()
	dir := stationTestBase(t)
	for name, data := range map[string]string{"fastboot.yaml": "{}", "note.txt": "original", "SHA256SUMS": fingerprint("original") + " *./note.txt\n", "partition_universal.json": `{"partitions":[]}`} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); e != nil {
			t.Fatal(e)
		}
	}
	return dir
}
func workspaceJob(t *testing.T, f *apiFixture, m object) object {
	t.Helper()
	task := child(f.call(t, "image-workspace", m, 202), "task")
	completed := f.waitJob(t, text(task, "id"))
	if completed["state"] != "completed" {
		t.Fatalf("workspace task %s: %v", completed["state"], completed["error"])
	}
	return child(completed, "result")
}

func TestWorkspacePreviewWithoutExtension(t *testing.T) {
	f := apiStation(t, false)
	dir := workSource(t)
	const readme = "中文说明\r\n\t<em>image</em>\n"
	files := map[string][]byte{
		"v1.2/README": []byte(readme), "empty": {}, "payload": {0x7f, 'E', 'L', 'F', 0},
		"unknown": {0xff}, "controls": {'a', 1, 2}, "large": make([]byte, 1<<20+1),
	}
	if err := os.Mkdir(filepath.Join(dir, "v1.2"), 0700); err != nil {
		t.Fatal(err)
	}
	for name, data := range files {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	result := workspaceJob(t, f, object{"action": "import", "path": dir, "request_id": randomID()})
	id := child(result, "artifact")["id"]
	list := func() object { return f.call(t, "image-workspace", object{"action": "list", "id": id}, 200) }
	rev := list()["revision"]
	for _, tc := range []struct {
		path string
		code int
	}{{"v1.2/README", 200}, {"empty", 200}, {"payload", 415}, {"unknown", 415}, {"controls", 415}, {"large", 413}, {"../empty", 409}} {
		t.Run(tc.path, func(t *testing.T) {
			m := f.call(t, "image-workspace", object{"id": id, "action": "read", "revision": rev, "path": tc.path}, tc.code)
			if tc.code == 200 && m["text"] != string(files[tc.path]) || tc.code != 200 && m["text"] != nil {
				t.Fatal("unexpected preview content")
			}
		})
	}
	if list()["revision"] != rev {
		t.Fatal("preview changed the workspace")
	}
	f.call(t, "image-workspace", object{"id": id, "action": "read", "revision": "stale", "path": "payload"}, 409)
}

func TestControllerImageWorkspace(t *testing.T) {
	f := apiStation(t, false)
	dir := workSource(t)
	original := filepath.Join(dir, "note.txt")
	mustRead := func(path string) string {
		t.Helper()
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return string(b)
	}
	p := object{"action": "import", "path": dir, "request_id": randomID()}
	result := workspaceJob(t, f, p)
	artifact := child(result, "artifact")
	file := text(artifact, "id")
	if !taskID.MatchString(file) || artifact["directory"] != true {
		t.Fatal(result)
	}
	prev := maps.Clone(p)
	prev["action"] = "import-status"
	matched := child(f.call(t, "image-workspace", prev, 200), "task")
	if child(child(matched, "result"), "artifact")["id"] != file {
		t.Fatal(matched)
	}
	prev["archive_only"] = true
	f.call(t, "image-workspace", prev, 409)
	list := func(id string) object { return f.call(t, "image-workspace", object{"action": "list", "id": id}, 200) }
	before := list(file)
	if before["directory"] != dir || before["editable"] != true || len(before["files"].([]any)) != 4 {
		t.Fatal(before)
	}
	data := object{"action": "read", "id": file, "path": "note.txt", "revision": before["revision"]}
	if m := f.call(t, "image-workspace", data, 200); m["text"] != "original" {
		t.Fatal(m)
	}
	for _, path := range []string{"../note.txt", original, "./note.txt", "a\\b", "a/../../note.txt"} {
		v := maps.Clone(data)
		v["path"] = path
		f.call(t, "image-workspace", v, 409)
	}
	fork := workspaceJob(t, f, object{"action": "fork", "id": file, "revision": before["revision"], "request_id": randomID()})
	cloned := list(text(child(fork, "artifact"), "id"))
	copyRoot := text(cloned, "directory")
	if copyRoot == dir || mustRead(filepath.Join(copyRoot, "note.txt")) != "original" {
		t.Fatal(cloned)
	}
	save := maps.Clone(data)
	save["action"], save["text"], save["request_id"] = "save", "new value", randomID()
	edited := workspaceJob(t, f, save)
	if mustRead(original) != "new value" || mustRead(filepath.Join(copyRoot, "note.txt")) != "original" || mustRead(filepath.Join(dir, "SHA256SUMS")) != fingerprint("new value")+" *./note.txt\n" {
		t.Fatal("editing affected the wrong revision")
	}
	exact := maps.Clone(save)
	exact["lookup_only"] = true
	if cached := child(f.call(t, "image-workspace", exact, 200), "task"); child(child(cached, "result"), "artifact")["id"] != child(edited, "artifact")["id"] {
		t.Fatal(cached)
	}
	exact["text"] = "changed"
	f.call(t, "image-workspace", exact, 409)
	f.call(t, "image-workspace", data, 409)
	staged := child(f.call(t, "image-workspace", object{"action": "stage", "name": "new.txt", "size": 3}, 200), "artifact")
	f.call(t, "artifact-append", object{"id": staged["id"], "offset": 0, "data_b64": base64.StdEncoding.EncodeToString([]byte("new"))}, 200)
	f.call(t, "artifact-seal", object{"id": staged["id"]}, 200)
	v := list(file)
	workspaceJob(t, f, object{"action": "replace", "id": file, "path": "note.txt", "replacement_id": staged["id"], "request_id": randomID(), "revision": v["revision"]})
	if mustRead(original) != "new" {
		t.Fatal("sealed replacement missing")
	}
	if e := os.Symlink(original, filepath.Join(dir, "unsafe")); e != nil {
		t.Fatal(e)
	}
	f.call(t, "image-workspace", object{"id": file}, 409)
	f.call(t, "artifact-delete", object{"id": file}, 200)
	if _, e := os.Stat(filepath.Join(f.s.config.Base, "transfers", file+".directory.json")); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}

func TestWorkspaceDirectoryLabels(t *testing.T) {
	f := apiStation(t, false)
	source := func(base string) string {
		t.Helper()
		dir := filepath.Join(stationTestBase(t), base)
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"fastboot.yaml": "{}", "note.txt": "original"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	// Both names fit the filesystem. The generated edit and copy labels exceed
	// the journal limit, and the names differ in the potentially elided middle.
	edge := strings.Repeat("镜", 39)
	labels := map[string]string{}
	for _, middle := range []string{"中文名", "e\u0301分类"} {
		base := edge + middle + edge
		dir := source(base)
		check := func(q object, suffix string) (string, object) {
			t.Helper()
			q["request_id"] = randomID()
			artifact := child(workspaceJob(t, f, q), "artifact")
			name, id := text(artifact, "name"), text(artifact, "id")
			if artifact["state"] != "ready" || strings.ContainsRune(name, utf8.RuneError) || !strings.HasSuffix(name, suffix+".directory") ||
				labels[name] != "" && labels[name] != dir {
				t.Fatalf("bad or ambiguous label %q", name)
			}
			labels[name] = dir
			return id, f.call(t, "image-workspace", object{"action": "list", "id": id}, 200)
		}
		id, v := check(object{"action": "import", "path": dir}, base)
		if v["directory"] != dir {
			t.Fatal("changed source path")
		}
		save := object{"action": "save", "id": id, "revision": v["revision"], "path": "note.txt", "text": "edited"}
		changed, next := check(save, "-edited")
		save["lookup_only"] = true
		old := child(f.call(t, "image-workspace", save, 200), "task")
		if old["state"] != "completed" || child(child(old, "result"), "artifact")["id"] != changed || next["directory"] != dir {
			t.Fatal("edit did not resolve to original task and directory")
		}
		_, fork := check(object{"action": "fork", "id": changed, "revision": next["revision"]}, "-work")
		copyDir := text(fork, "directory")
		if copyDir == dir {
			t.Fatal("reused source directory")
		}
		staged := f.stageNamed(t, "note.txt", []byte("replacement"))
		replaced, latest := check(object{"action": "replace", "id": changed, "revision": next["revision"],
			"path": "note.txt", "replacement_id": staged["id"]}, "-edited")
		if replaced == changed || latest["directory"] != dir {
			t.Fatal("same label reused the earlier artifact or changed origin")
		}
		for path, want := range map[string]string{dir: "replacement", copyDir: "edited"} {
			if b, err := os.ReadFile(filepath.Join(path, "note.txt")); err != nil || string(b) != want {
				t.Fatalf("%s: %q %v", path, b, err)
			}
		}
	}
	for _, name := range []string{"line\nbreak", strings.Repeat("镜", 82)} {
		dir := source(name)
		result := workspaceJob(t, f, object{"action": "import", "path": dir, "request_id": randomID()})
		id := child(result, "artifact")["id"]
		if f.call(t, "image-workspace", object{"action": "list", "id": id}, 200)["directory"] != dir {
			t.Fatal("changed path during import")
		}
		f.call(t, "image-workspace", object{"action": "stage", "name": name + ".directory", "size": 1}, 400)
	}
}

func TestControllerImportAndSourceChanges(t *testing.T) {
	f := apiStation(t, false)
	dir := workSource(t)
	host := t.TempDir()
	archive := filepath.Join(host, "image.zip")
	if e := os.WriteFile(archive, []byte("a sample"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(archive, filepath.Join(host, "ignored.zip")); e != nil {
		t.Fatal(e)
	}
	browse := f.call(t, "image-workspace", object{"action": "directories", "directory": host}, 200)
	if len(browse["archives"].([]any)) != 1 {
		t.Fatal(browse)
	}
	f.call(t, "image-workspace", object{"action": "import-archive", "path": dir}, 400)
	req := object{"action": "import-archive", "path": archive, "request_id": randomID()}
	out := workspaceJob(t, f, req)
	if item := child(out, "artifact"); item["sha256"] != fingerprint("a sample") || item["state"] != "ready" {
		t.Fatal(out)
	}
	if e := os.Remove(archive); e != nil {
		t.Fatal(e)
	}
	req["action"], req["archive_only"] = "import-status", true
	f.call(t, "image-workspace", req, 200)
	var calls atomic.Int32
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		calls.Add(1)
		if op != "prepare-directory" || q["directory_source"] != dir {
			t.Errorf("unverified source: %s", op)
		}
		return object{"artifact_sha256": child(q, "artifact")["sha256"], "root_path": dir, "files": []any{object{"name": "fastboot.yaml"}}}, nil
	}
	imported := f.call(t, "image-workspace", object{"action": "import", "directory": dir}, 202)
	if row := f.waitJob(t, text(child(imported, "preparation_task"), "id")); row["state"] != "completed" {
		t.Fatal(row)
	}
	if e := os.WriteFile(filepath.Join(dir, "note.txt"), []byte("changed"), 0600); e != nil {
		t.Fatal(e)
	}
	fake := f.stageNamed(t, "fake.directory", []byte(`{"directory":"mock"}`))
	for _, id := range []any{child(imported, "artifact")["id"], fake["id"]} {
		task := child(f.call(t, "image-prepare", object{"id": id, "request_id": randomID()}, 202), "task")
		if row := f.waitJob(t, text(task, "id")); row["state"] != "failed" || calls.Load() != 1 {
			t.Fatal(row)
		}
	}
}

func TestControllerScopedImageCopy(t *testing.T) {
	f := apiStation(t, false)
	dir := workSource(t)
	const actor = "shared-agent/0123456789abcdef"
	r := request{ctx: t.Context(), actor: actor, maintainLabel: true, data: object{"serial": "BOARD-1"}}
	result, e := f.s.registerDirectory(r, nil, dir, "host", nil, false)
	if e != nil {
		t.Fatal(e)
	}
	id := text(child(result, "artifact"), "id")
	do := func(action string, m object, want int) object {
		t.Helper()
		m["serial"], m["action"], m["id"] = "BOARD-1", action, id
		r.data = m
		status, v, e := f.s.imageWorkspace(r)
		if status != want {
			t.Fatalf("%s: status %d want %d: %v", action, status, want, e)
		}
		return v
	}
	do("import", object{"path": dir}, 403)
	do("directories", object{}, 403)
	do("read", object{"path": "note.txt"}, 409)
	list := do("list", object{}, 200)
	if list["editable"] != false || list["directory"] != "" {
		t.Fatal("scoped directory revealed")
	}
	if do("read", object{"path": "note.txt", "revision": list["revision"]}, 200)["text"] != "original" {
		t.Fatal("missing text")
	}
	if do("read", object{"path": "SHA256SUMS", "revision": list["revision"]}, 200)["text"] != fingerprint("original")+" *./note.txt\n" {
		t.Fatal("missing extensionless checksum list")
	}
	saved := do("save", object{"path": "note.txt", "text": "replacement", "revision": list["revision"], "request_id": randomID()}, 202)
	raw, _ := json.Marshal(saved)
	var m object
	json.Unmarshal(raw, &m)
	task := f.waitJob(t, text(child(m, "task"), "id"))
	if task["state"] != "completed" {
		t.Fatal(task)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "note.txt"))
	if string(before) != "original" {
		t.Fatal("edited host files as a maintainer")
	}
	id = text(child(child(task, "result"), "artifact"), "id")
	revision := do("list", object{}, 200)["revision"]
	if do("read", object{"path": "note.txt", "revision": revision}, 200)["text"] != "replacement" {
		t.Fatal("missing copy")
	}
	r.data = object{"action": "list", "id": id, "serial": "BOARD-2"}
	if _, _, e = f.s.imageWorkspace(r); e == nil {
		t.Fatal("scoped artifact access crossed serial")
	}
	r.maintainLabel, r.maintainerScope = false, "all"
	r.data = object{"action": "list", "id": id}
	if _, got, err := f.s.imageWorkspace(r); err != nil || got["directory"] != "" || got["revision"] != revision || got["editable"] != false {
		t.Fatalf("all-device access failed to preserve image scope: %v", err)
	}
	r.data = object{"action": "stage", "name": "new.txt", "size": json.Number("2")}
	if status, _, err := f.s.imageWorkspace(r); status != 400 || err == nil {
		t.Fatal("staged a replacement without an original image")
	}
	r.data["id"], r.data["serial"] = id, "BOARD-2"
	if status, _, err := f.s.imageWorkspace(r); status != 403 || err == nil {
		t.Fatal("staged a replacement for another board")
	}
	delete(r.data, "serial")
	_, staged, err := f.s.imageWorkspace(r)
	if err != nil || staged["artifact"].(*stationtask.Artifact).Serial != "BOARD-1" {
		t.Fatalf("lost replacement scope: %v", err)
	}
	do("import", object{"path": dir}, 403)
	do("directories", object{}, 403)
	r.actor = "shared-agent/1111111111111111"
	r.data = object{"action": "list", "id": id}
	if _, _, err := f.s.imageWorkspace(r); err == nil {
		t.Fatal("all-device grant used another actor's artifact")
	}
}

func TestOfflineControllerDirectory(t *testing.T) {
	program := os.Getenv("DECKLAB_TEST_FLASH_EXECUTOR")
	if program == "" {
		t.Skip("host image helper not selected")
	}
	f := apiStation(t, false)
	exe := stationflash.Executor(program, f.s.flashRoot())
	f.s.config.Flash = func(ctx context.Context, op string, q object, event stationflash.EventSink) (object, error) {
		if op != "prepare-directory" {
			panic("host-only fixture")
		}
		return exe(ctx, op, q, event)
	}
	dir := workSource(t)
	const regular = "partition_universal.json"
	const alternative = "partition_alternate.json"
	for name, b := range map[string]string{
		"fastboot.yaml": "version: 1.0\nsupport: [k3]\nactions:\n - multi_flash:\n     relate_partition: ['partition_{size1}.json']\n",
		regular:         "{\"format\":\"gpt\",\"partitions\":[{\"name\":\"rootfs\",\"offset\":\"1M\",\"size\":\"-\",\"image\":\"rootfs.ext4\"}]}",
		alternative:     "{\"format\":\"gpt\",\"partitions\":[{\"name\":\"rootfs\",\"offset\":\"2M\",\"size\":\"-\",\"image\":\"rootfs.ext4\"}]}",
		"rootfs.ext4":   "fixture root filesystem",
	} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte(b), 0600); e != nil {
			t.Fatal(e)
		}
	}
	verify := func(result object) object {
		sub := child(result, "preparation_task")
		if sub == nil {
			t.Fatal("missing follow-on preparation")
		}
		row := f.waitJob(t, text(sub, "id"))
		if row["state"] != "completed" {
			t.Fatalf("directory preparation: %s", row["error"])
		}
		prep := child(child(row, "result"), "preparation")
		if prep["layout_version"] != float64(2) {
			t.Fatalf("directory catalogue: %#v", prep)
		}
		return prep
	}
	in := workspaceJob(t, f, object{"action": "import", "path": dir, "request_id": randomID()})
	source := verify(in)
	if len(source["catalogue"].([]any)) != 2 {
		t.Fatal(source)
	}
	id := child(in, "artifact")["id"]
	original, _ := os.ReadFile(filepath.Join(dir, regular))
	altered := workspaceJob(t, f, object{"action": "select-table", "id": id, "path": regular, "table_id": id, "table": alternative, "request_id": randomID()})
	copy := verify(altered)
	if child(copy, "table_choice")["original_id"] != id {
		t.Fatal(copy)
	}
	after, _ := os.ReadFile(filepath.Join(dir, regular))
	if string(after) != string(original) {
		t.Fatal("original table changed")
	}
	current := f.call(t, "image-workspace", object{"id": child(altered, "artifact")["id"], "action": "read", "path": regular}, 200)
	alt, _ := os.ReadFile(filepath.Join(dir, alternative))
	if current["text"] != string(alt) {
		t.Fatal(current)
	}
}
