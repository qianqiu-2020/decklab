package stationrelease

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStationDefaults(t *testing.T) {
	root := t.TempDir()
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, file), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const source = "https://catalog.example.test/"
	const valid = `{"DECKLAB_IMAGE_INTERNAL_BROWSE":"https://catalog.example.test/","DECKLAB_DEVICE_AGENT_URL":"https://model.example.test","DECKLAB_TITANX_API_URL":"https://cases.example.test","DECKLAB_TITANX_BROKER":"ssl://mqtt.example.test:8883"}`
	const name = "station-defaults.json"
	write(name, "\uFEFF"+valid)
	for _, edition := range []string{"community", "unknown"} {
		write("release-edition.txt", edition)
		if len(StationDefaults(root)) != 0 {
			t.Fatalf("defaults applied for %s", edition)
		}
	}
	write("release-edition.txt", "internal\n")
	got := StationDefaults(root)
	if got["DECKLAB_TITANX_API_URL"] != "https://cases.example.test" || got["DECKLAB_TITANX_BROKER"] != "ssl://mqtt.example.test:8883" {
		t.Fatal("missing station endpoints")
	}
	if got["DECKLAB_IMAGE_INTERNAL_BROWSE"] != source || got["DECKLAB_DEVICE_AGENT_URL"] != "https://model.example.test" {
		t.Fatal("missing internal defaults")
	}
	for _, body := range []string{
		`[]`, `{"DECKLAB_IMAGE_INTERNAL_BROWSE":null}`, `{"DECKLAB_IMAGE_INTERNAL_BROWSE":"\u0000"}`,
		`{"DECKLAB_IMAGE_INTERNAL_BROWSE":"one","DECKLAB_IMAGE_INTERNAL_BROWSE":"two"}`,
		valid[:len(valid)-1] + `,"DECKLAB_BIND":"127.0.0.1"}`, valid + strings.Repeat(" ", 32<<10),
	} {
		write(name, body)
		if len(StationDefaults(root)) != 0 {
			t.Fatal("malformed defaults applied")
		}
	}
	write("other.json", valid)
	if err := os.Remove(filepath.Join(root, name)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.json", filepath.Join(root, name)); err == nil && len(StationDefaults(root)) != 0 {
		t.Fatal("followed a link outside the packaged defaults")
	}
}
