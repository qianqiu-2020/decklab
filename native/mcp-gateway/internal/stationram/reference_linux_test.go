package stationram

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// Optional offline parity check against the existing payload builder.
// Compare every key, and the exact SHA-256 of each generated file.
func TestRAMReference(t *testing.T) {
	file, oracle := os.Getenv("DECKLAB_TEST_RAM_ARCHIVE"), os.Getenv("DECKLAB_TEST_RAM_ORACLE")
	if file == "" || oracle == "" {
		t.Skip("no reviewed RAM archive fixture")
	}
	raw, e := os.ReadFile(oracle)
	if e != nil {
		t.Fatal(e)
	}
	var want Document
	if e = json.Unmarshal(raw, &want); e != nil {
		t.Fatal(e)
	}
	f, e := os.Open(file)
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	v, e := Prepare(t.Context(), "/usr/lib/decklab", f, filepath.Base(file), want["image_sha256"].(string), want["board_model"].(string), int64(want["ram_bytes"].(float64)), filepath.Join(t.TempDir(), "ram-payload"))
	if e != nil {
		t.Fatal(e)
	}
	raw, e = json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var got Document
	if e = json.Unmarshal(raw, &got); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(got, want) {
		for k, val := range want {
			if !reflect.DeepEqual(got[k], val) {
				t.Errorf("mismatch in %s", k)
			}
		}
		if len(got) != len(want) {
			t.Errorf("unexpected field count %d instead of %d", len(got), len(want))
		}
	}
}
