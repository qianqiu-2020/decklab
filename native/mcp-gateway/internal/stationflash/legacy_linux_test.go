package stationflash

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyStreamV2(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	path := filepath.Join(dir, "executor")
	manifest := filepath.Join(root, "legacy-components.json")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	install := func(reply string) string {
		t.Helper()
		source := "#!/bin/sh\ntest \"$1\" = --capabilities || exit 1\nprintf x >> \"$0.calls\"\necho '" + reply + "'\n"
		write(path+".ready", source)
		if err := os.Rename(path+".ready", path); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf(`{"stream_v2_executors":[%q],"login_actions":{"CASE-1":"sign-in"}}`, checksum([]byte(source)))
	}
	check := func(probe Capabilities, want bool) {
		t.Helper()
		got := probe(t.Context())
		if got["stream_flash_v2"] != want || !got["eeprom_identity"] {
			t.Fatalf("expected stream v2=%v and EEPROM, got %v", want, got)
		}
	}

	const legacy = `{"eeprom_identity":true}`
	reviewed := install(legacy)
	write(manifest, reviewed)
	probe := Features(path, root)
	check(probe, true)
	check(probe, true)
	if calls, err := os.ReadFile(path + ".calls"); err != nil || string(calls) != "x" {
		t.Fatal("expected one capability query")
	}
	install(legacy + " ")
	check(probe, false)
	write(manifest, install(`{"eeprom_identity":true,"stream_flash_v2":false}`))
	check(probe, false)
	write(manifest, "invalid")
	install(`{"eeprom_identity":true,"stream_flash_v2":true}`)
	check(probe, true)

	// A helper override must never supply its own list of reviewed hashes.
	write(filepath.Join(dir, "legacy-components.json"), install(legacy))
	check(Features(path, t.TempDir()), false)
	check(probe, false)
	write(manifest, reviewed[:len(reviewed)-1]+`,"unknown":true}`)
	check(Features(path, root), false)
}
