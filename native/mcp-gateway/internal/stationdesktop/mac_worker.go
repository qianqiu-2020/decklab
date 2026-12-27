package stationdesktop

import (
	"debug/macho"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runtime"
)

// MacAvailable uses the same resolution as Open. A serial-only installation
// must not pick up a worker left on PATH or in a neighbouring installation.
func MacAvailable() bool {
	return runtime.GOOS == "darwin" && executable("") != ""
}

// MacExecutable checks the two native entry points without running them.
// The package builder verifies the complete inventories and source locks.
func MacExecutable(root string) string {
	if !filepath.IsAbs(root) {
		return ""
	}
	dir := filepath.Join(root, "desktop-worker")
	sdk := dir
	for _, part := range []string{"", "_internal", "desktop-runtime", "freerdp"} {
		sdk = filepath.Join(sdk, part)
		if st, err := os.Lstat(sdk); err != nil || !st.IsDir() {
			return ""
		}
	}
	for _, folder := range []string{dir, sdk} {
		st, err := os.Lstat(filepath.Join(folder, "runtime-manifest.json"))
		if err != nil || !st.Mode().IsRegular() || st.Size() == 0 {
			return ""
		}
	}
	exe := filepath.Join(dir, "decklab-mcp-worker")
	if !macBinary(exe, macho.TypeExec) || !macBinary(filepath.Join(sdk, "libdecklab-freerdp.dylib"), macho.TypeDylib) {
		return ""
	}
	return exe
}

func macBinary(path string, kind macho.Type) bool {
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || kind == macho.TypeExec && st.Mode().Perm()&0111 == 0 {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	var header [64]byte
	_, err = io.ReadFull(file, header[:])
	return err == nil && binary.LittleEndian.Uint32(header[:4]) == macho.Magic64 &&
		macho.Cpu(binary.LittleEndian.Uint32(header[4:8])) == macho.CpuArm64 &&
		macho.Type(binary.LittleEndian.Uint32(header[12:16])) == kind
}
