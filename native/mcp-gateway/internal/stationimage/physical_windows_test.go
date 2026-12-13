package stationimage

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"decklab/mcp-gateway/internal/stationpath"
)

func TestPhysicalWindowsPaths(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "Image workspace with long name")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "Firmware.bin")
	if err := os.WriteFile(file, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, dir, file, strings.ToLower(file[:1]) + file[1:]} {
		if !stationpath.Physical(path) {
			t.Errorf("rejected ordinary path %q", path)
		}
	}
	if alt := filepath.Join(dir, "FIRMWARE.BIN"); !stationpath.Physical(alt) {
		if _, err := os.Stat(alt); err == nil {
			t.Error("rejected existing case variant")
		}
	}
	for _, path := range []string{"Firmware.bin", file + ".", file + " ", file + "::$DATA",
		dir + "\\.\\Firmware.bin", dir + "\\..\\" + filepath.Base(dir), dir + "\\\\Firmware.bin",
		file + "\\child", dir + "\\missing", dir + "\\NUL", dir + "\\*", dir + "\\bad\x00name"} {
		if stationpath.Physical(path) {
			t.Errorf("accepted nonphysical path %q", path)
		}
	}
	t.Run("short name", func(t *testing.T) {
		p, err := syscall.UTF16PtrFromString(dir)
		if err != nil {
			t.Fatal(err)
		}
		buf := make([]uint16, 32768)
		n, err := syscall.GetShortPathName(p, &buf[0], uint32(len(buf)))
		if err != nil || n == 0 || n >= uint32(len(buf)) {
			t.Fatalf("GetShortPathName: %v (%d)", err, n)
		}
		short := syscall.UTF16ToString(buf[:n])
		if strings.EqualFold(short, dir) {
			t.Skip("filesystem did not generate an 8.3 alias")
		}
		if !stationpath.Physical(short) || !stationpath.Physical(filepath.Join(short, filepath.Base(file))) {
			t.Fatal("rejected Windows short path")
		}
		if _, err := ScanTree(t.Context(), short); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPhysicalWindowsReparse(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "member"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, link string) {
		t.Helper()
		member := filepath.Join(link, "member")
		if _, err := os.Stat(member); err != nil {
			t.Fatal(err)
		}
		if stationpath.Physical(link) || stationpath.Physical(member) {
			t.Fatal("accepted reparse point or descendant")
		}
		if _, err := ScanTree(t.Context(), link); !errors.Is(err, ErrDirectory) {
			t.Fatal("reparse root not rejected", err)
		}
	}
	t.Run("junction", func(t *testing.T) {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "junction", "target")
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("create junction: %v %s", err, out)
		}
		check(t, filepath.Join(root, "junction"))
	})
	t.Run("symlink", func(t *testing.T) {
		link := filepath.Join(root, "symlink")
		if err := os.Symlink(target, link); err != nil {
			if errors.Is(err, syscall.ERROR_PRIVILEGE_NOT_HELD) {
				t.Skip("symlink creation requires Windows Developer Mode or the symlink privilege")
			}
			t.Fatal(err)
		}
		check(t, link)
	})
}
