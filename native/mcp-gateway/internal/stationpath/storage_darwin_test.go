package stationpath

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDarwinStoragePath(t *testing.T) {
	for _, path := range []string{"/tmp", "/var", "/tmp/新镜像", "/var/folders/test"} {
		if got := StoragePath(path); got != "/private"+path {
			t.Fatalf("StoragePath(%q) = %q", path, got)
		}
	}
	for _, path := range []string{"/tmpfile", "/variable", "tmp", "/etc", "/private/tmp", "/tmp/../var", "/tmp/./file", "/tmp//file", "/data/tmp"} {
		if got := StoragePath(path); got != path {
			t.Fatalf("rewrote %q to %q", path, got)
		}
	}
	dir, err := os.MkdirTemp("/private/tmp", "storage-path-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	alias := strings.TrimPrefix(dir, "/private")
	if Physical(alias) || !Physical(StoragePath(alias)) {
		t.Fatal("only expanded storage paths may be used for execution")
	}
	if err := os.Symlink(dir, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"link", "link/file"} {
		if Physical(StoragePath(filepath.Join(alias, name))) {
			t.Fatalf("accepted a nested link in %s", name)
		}
	}
}
