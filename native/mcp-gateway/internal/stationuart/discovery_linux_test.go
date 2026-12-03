package stationuart

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxSnapshotKeepsAliasesAndDetectsReplacement(t *testing.T) {
	root := t.TempDir()
	link := func(key, target string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(root, key)); err != nil {
			t.Fatal(err)
		}
	}
	link("a-alias", "/dev/null")
	link("z-previous", "/dev/null")
	link("other-port", "/dev/zero")
	link("broken", filepath.Join(root, "missing"))
	if err := os.WriteFile(filepath.Join(root, "regular"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ports, err := linuxSnapshot(root, []string{"z-previous"})
	if err != nil || len(ports) != 2 || ports[0].Key != "z-previous" || ports[0].Device != "/dev/null" {
		t.Fatalf("snapshot = %v, %v", ports, err)
	}
	matched, err := linuxMatch(root, ports[0].Key, ports[0].Identity)
	if err != nil || !matched {
		t.Fatalf("existing attachment = %t, %v", matched, err)
	}
	if err := os.Remove(filepath.Join(root, "z-previous")); err != nil {
		t.Fatal(err)
	}
	link("z-previous", "/dev/zero")
	if matched, err := linuxMatch(root, ports[0].Key, ports[0].Identity); err != nil || matched {
		t.Fatalf("replacement attachment = %t, %v", matched, err)
	}
}
