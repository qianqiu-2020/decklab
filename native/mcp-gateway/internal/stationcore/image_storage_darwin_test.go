//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestControllerImageSystemAlias(t *testing.T) {
	f := apiStation(t, false)
	dir, err := os.MkdirTemp("/tmp", "station-image-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	const route = "image-workspace"
	source := filepath.Join(dir, "镜像.tgz")
	if err := os.WriteFile(source, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	browse := f.call(t, route, object{"action": "directories", "directory": dir}, 200)
	if browse["directory"] != "/private"+dir || len(browse["archives"].([]any)) != 1 {
		t.Fatal(browse)
	}
	q := object{"action": "import-archive", "path": source, "request_id": randomID()}
	result := workspaceJob(t, f, q)
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	q["action"], q["archive_only"] = "import-status", true
	task := child(f.call(t, route, q, 200), "task")
	if id := child(result, "artifact")["id"]; id == nil || child(child(task, "result"), "artifact")["id"] != id {
		t.Fatal("lost the original import")
	}
	// Request identity includes the exact path originally supplied.
	q["path"] = "/private" + source
	f.call(t, route, q, 409)
	link := filepath.Join(dir, "nested")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	f.call(t, route, object{"action": "directories", "directory": link}, 400)
}
