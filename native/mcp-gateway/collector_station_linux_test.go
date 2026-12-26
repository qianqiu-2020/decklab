//go:build decklab_registry_slice

package main

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
	"golang.org/x/sys/unix"
)

func TestCollectorCheckpointDirectory(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "runtime")
	if err := os.Mkdir(dir, 0750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "relative", link, dir + ":" + root, filepath.Join(root, "missing")} {
		if collectorCheckpoint(invalid) != "" {
			t.Fatal("accepted unsuitable runtime directory", invalid)
		}
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		t.Fatal(err)
	}
	if (collectorCheckpoint(dir) != "") != (fs.Type == unix.TMPFS_MAGIC) {
		t.Fatal("expected observations on tmpfs only")
	}
	if err := os.Chmod(dir, 0770); err != nil || collectorCheckpoint(dir) != "" {
		t.Fatal("accepted group-writable directory", err)
	}
}

func TestCollectorSocketOwnership(t *testing.T) {
	// Keep the Unix address within the kernel limit even under a long TMPDIR.
	base, err := os.MkdirTemp("", "sock-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	lock, err := stationowner.Acquire(base)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	path := filepath.Join(base, "new", "c.sock")
	_, cleanup, err := listenCollector(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	original, err := os.Lstat(path)
	if err != nil || original.Mode()&os.ModeSocket == 0 || original.Mode().Perm() != 0660 {
		t.Fatal("missing or incorrectly permissioned collector socket", err)
	}
	if _, closeSecond, err := listenCollector(path); err == nil {
		closeSecond()
		t.Fatal("replaced a live listener")
	}
	if fi, err := os.Lstat(path); err != nil || !os.SameFile(original, fi) {
		t.Fatal("removed live socket", err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	_, closeReplacement, err := listenCollector(path)
	if err != nil {
		t.Fatal(err)
	}
	defer closeReplacement()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	cleanup()
	if now, err := os.Lstat(path); err != nil || !os.SameFile(now, fi) {
		t.Fatal("cleanup removed a different service's socket", err)
	}
	closeReplacement()
	if err := os.Symlink(path+".old", path); err != nil {
		t.Fatal(err)
	}
	if _, closeLink, err := listenCollector(path); err == nil {
		closeLink()
		t.Fatal("replaced symlink")
	}
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("removed symlink", err)
	}
}
