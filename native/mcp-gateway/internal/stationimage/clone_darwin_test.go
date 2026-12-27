package stationimage

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestAppleCloneAndSparseFallback(t *testing.T) {
	root := t.TempDir()
	src, err := os.Create(filepath.Join(root, "original"))
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	if _, err = src.WriteAt([]byte("payload"), 64<<20); err != nil {
		t.Fatal(err)
	}
	dest, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dest.Close()
	if err = dest.Mkdir("nested", 0700); err != nil {
		t.Fatal(err)
	}
	if err = unix.Fclonefileat(int(src.Fd()), unix.AT_FDCWD, filepath.Join(root, "probe"), unix.CLONE_NOOWNERCOPY); err != nil {
		t.Skipf("Temporary volume lacks clone support: %v", err)
	}
	check := func(name string, wantClone bool) {
		t.Helper()
		dst, cloned, err := forkFile(src, dest, name)
		if err != nil {
			t.Fatal(err)
		}
		defer dst.Close()
		if cloned != wantClone {
			t.Fatalf("clone %s = %v", name, cloned)
		}
		if cloned {
			var data [7]byte
			if _, err := dst.ReadAt(data[:], 64<<20); err != nil || string(data[:]) != "payload" {
				t.Fatalf("clone lost data: %q %v", data, err)
			}
		}
	}
	check("nested/image", true)
	if err := unix.Fsetxattr(int(src.Fd()), "com.example.fixture", []byte("fixture"), 0); err != nil {
		t.Fatal(err)
	}
	check("nested/plain", false)
	if err := dest.Symlink("../original", "nested/existing"); err != nil {
		t.Fatal(err)
	}
	if result, _, err := forkFile(src, dest, "nested/existing"); err == nil {
		result.Close()
		t.Fatal("opened existing destination")
	}
}
