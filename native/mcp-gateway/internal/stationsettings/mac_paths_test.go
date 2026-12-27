package stationsettings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacServicePathBoundaries(t *testing.T) {
	root, err := os.MkdirTemp("", "paths-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	// Use short absolute paths for the byte-limit cases even when a test
	// runner places its scratch directory under a long macOS home path.
	volume := filepath.VolumeName(root)
	base := filepath.Join(volume+string(filepath.Separator), "example")
	paths := MacServicePaths{Base: base}
	exact := filepath.Join(base, "通道")
	exact += strings.Repeat("a", MacSocketLimit-len(exact))
	check := func(socket string, valid bool) {
		t.Helper()
		err := paths.Validate(map[string]string{"BASE": paths.Base, "SOCKET": socket})
		if (err == nil) != valid {
			t.Fatalf("socket path %q: expected valid=%v, got %v", socket, valid, err)
		}
	}
	check(exact, true)
	check(exact+"a", false)
	check("relative", false)
	check(filepath.Join(base, "agent.sock"), false)
	check(filepath.Join(base, "AGENT.SOCK"), false)
	check(filepath.Join(base, "agent.sock.lock"), false)
	check(filepath.Join(base, "nested", "agent.sock"), true)
	if len(root)+32 > MacSocketLimit {
		return
	}
	paths.Base = root
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err == nil {
		check(filepath.Join(alias, "agent.sock"), false)
		check(filepath.Join(alias, "collector.sock"), true)
	}
}
