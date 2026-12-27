package stationdesktop

import (
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestMacExecutableRequiresBundledAppleSiliconPair(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows files do not have POSIX execute bits")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "desktop-worker")
	sdk := filepath.Join(dir, "_internal", "desktop-runtime", "freerdp")
	if err := os.MkdirAll(sdk, 0700); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "decklab-mcp-worker")
	wrapper := filepath.Join(sdk, "libdecklab-freerdp.dylib")
	write := func(path string, cpu macho.Cpu, kind macho.Type) {
		t.Helper()
		var header [64]byte
		binary.LittleEndian.PutUint32(header[:], macho.Magic64)
		binary.LittleEndian.PutUint32(header[4:], uint32(cpu))
		binary.LittleEndian.PutUint32(header[12:], uint32(kind))
		if err := os.WriteFile(path, header[:], 0700); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		if got := MacExecutable(root); got != want {
			t.Fatalf("component path %q, want %q", got, want)
		}
	}
	check("")
	write(exe, macho.CpuArm64, macho.TypeExec)
	check("")
	write(wrapper, macho.CpuArm64, macho.TypeDylib)
	check("")
	for _, folder := range []string{dir, sdk} {
		if err := os.WriteFile(filepath.Join(folder, "runtime-manifest.json"), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check(exe)
	write(wrapper, macho.CpuAmd64, macho.TypeDylib)
	check("")
	write(wrapper, macho.CpuArm64, macho.TypeExec)
	check("")
	write(wrapper, macho.CpuArm64, macho.TypeDylib)
	write(exe, macho.CpuAmd64, macho.TypeExec)
	check("")
	write(exe, macho.CpuArm64, macho.TypeExec)
	if err := os.Chmod(exe, 0600); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := os.Chmod(exe, 0700); err != nil {
		t.Fatal(err)
	}
	check(exe)
	if err := os.Rename(dir, dir+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+"-moved", dir); err != nil {
		t.Fatal(err)
	}
	check("")
}
