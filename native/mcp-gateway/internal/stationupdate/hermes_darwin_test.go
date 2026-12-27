package stationupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMacHermesClientLocation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	app := filepath.Join(home, "Applications/Docker.app/Contents/Resources/bin/docker")
	if err := os.MkdirAll(filepath.Dir(app), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(app, []byte("test fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if dockerBinary() == app {
		t.Fatal("accepted a non-executable entry")
	}
	if err := os.Chmod(app, 0700); err != nil {
		t.Fatal(err)
	}
	if dockerBinary() != app {
		t.Fatal("did not locate Docker in the user's Applications folder")
	}
	t.Setenv("PATH", home)
	manual := filepath.Join(home, "docker")
	if err := os.WriteFile(manual, []byte("test fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	if dockerBinary() != manual {
		t.Fatal("ignored explicit PATH")
	}
}
