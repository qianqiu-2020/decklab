//go:build linux || darwin

package stationadb

import (
	"os"
	"path/filepath"
	"testing"
)

func TestBundledToolsRequirePair(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "platform-tools")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if Bundled(root) || Bundled(".") {
		t.Fatal("accepted empty or relative bundle")
	}
	adb, fastboot := filepath.Join(dir, "adb"), filepath.Join(dir, "fastboot")
	if err := os.WriteFile(adb, []byte("placeholder"), 0755); err != nil || Bundled(root) {
		t.Fatal("missing fastboot", err)
	}
	if err := os.Symlink(adb, fastboot); err != nil || Bundled(root) {
		t.Fatal("redirected fastboot", err)
	}
	if err := os.Remove(fastboot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fastboot, nil, 0755); err != nil || Bundled(root) {
		t.Fatal("empty fastboot", err)
	}
	if err := os.Chmod(fastboot, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fastboot, []byte("placeholder"), 0644); err != nil || Bundled(root) {
		t.Fatal("non-executable fastboot", err)
	}
	if err := os.Chmod(fastboot, 0755); err != nil || !Bundled(root) {
		t.Fatal("executable pair", err)
	}
	if err := os.Rename(dir, dir+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir+".moved", dir); err != nil || Bundled(root) {
		t.Fatal("redirected directory", err)
	}
}
