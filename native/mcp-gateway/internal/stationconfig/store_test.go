package stationconfig

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func clean(t *testing.T) string {
	t.Helper()
	for _, v := range documents {
		t.Setenv("DECKLAB_"+v.env, "")
	}
	return Path(t.TempDir())
}

func TestScopeProjection(t *testing.T) {
	path := clean(t)
	tx, e := Begin(path, "")
	if e != nil {
		t.Fatal(e)
	}
	record := Clone(tx.Saved)
	conns := Object{}
	ObjectAt(record, "documents")["hardware"] = Object{"home_assistant": conns}
	for _, key := range []string{"https://example.test", "https://first.example.test"} {
		conns[key] = Object{"slots": Object{}, "controller_tokens": Object{"one": "synthetic-value"}}
	}
	if e = tx.Commit(record, nil); e != nil {
		t.Fatal(e)
	}
	tx.Close()
	before, _ := os.ReadFile(path)
	if bytes.Contains(before, []byte("synthetic-value")) || !bytes.Contains(before, []byte(scopePrefix)) {
		t.Fatal("inline scoped credentials")
	}
	saved, e := Load(path)
	if e != nil || len(ObjectAt(saved.Documents, "hardware", "home_assistant")) != 2 {
		t.Fatal(e)
	}
	tx, e = Begin(path, saved.Revision)
	if e != nil {
		t.Fatal(e)
	}
	edited := Clone(saved.Saved)
	ObjectAt(edited, "documents", "hardware", "home_assistant", "https://example.test", "controller_tokens")["one"] = "changed"
	if e = tx.Commit(edited, nil); e != nil {
		t.Fatal(e)
	}
	after, e := Load(path)
	if e != nil || after.Revision == saved.Revision {
		t.Fatal("missing credential change", e)
	}
	if e = tx.Restore(); e != nil {
		t.Fatal(e)
	}
	tx.Close()
	restored, e := Load(path)
	if e != nil || restored.Revision != saved.Revision {
		t.Fatal("could not undo rejected slot operation", e)
	}
	if _, e = Begin(path, after.Revision); !errors.Is(e, ErrRevision) {
		t.Fatal(e)
	}
	if e = os.Remove(path + ".ha-scopes"); e != nil {
		t.Fatal(e)
	}
	if _, e = Load(path); !errors.Is(e, ErrScope) {
		t.Fatal("absent scope", e)
	}
}

func TestConfigExternalChange(t *testing.T) {
	path := clean(t)
	ext := filepath.Join(filepath.Dir(path), "device.json")
	t.Setenv("DECKLAB_HARDWARE", ext)
	if e := os.WriteFile(ext, []byte("\ufeff{}"), 0600); e != nil {
		t.Fatal(e)
	}
	tx, e := Begin(path, "")
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Close()
	if ObjectAt(tx.Documents, "hardware") == nil || ObjectAt(tx.Saved, "documents", "hardware") != nil {
		t.Fatal("external settings imported")
	}
	if e = os.WriteFile(ext, []byte(`{"version":1}`), 0600); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(tx.Saved, nil); !errors.Is(e, ErrRevision) {
		t.Fatal("accepted stale file", e)
	}
	if _, e = os.Stat(path); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("wrote settings on conflict")
	}
}

func TestLegacySettingsWithOmittedSections(t *testing.T) {
	// These are the revisions returned by the previous Web settings API.
	for _, tc := range []struct{ saved, revision, restart string }{
		{`{"version":1}`, "096a8ff251348c54481a6068fbfb394a4cd6fbcf923f62a260efc0a0a6ae1805", ""},
		{`{"version":1,"documents":{"hardware":{}}}`, "31dc4ebd54eaa0d08fe7c524da3238f7859f02a3542a94577377100901f86d4c", ""},
		{`{"version":1,"environment":{"PORT":"8080","FLASH_K3_USB_SPEED":"usb2"}}`,
			"90d2faaf9d3dc7b41268ab3a3a00f11fc5e8cb4285d9ea2406f0f477dda1c139", "c909491d501dc11c67315f8d404f9477d0c4134408f3bf2dc457d655dd0bb92d"},
	} {
		t.Run(tc.saved, func(t *testing.T) {
			path := clean(t)
			if err := os.WriteFile(path, []byte(tc.saved), 0600); err != nil {
				t.Fatal(err)
			}
			tx, err := Begin(path, tc.revision)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Close()
			if !valid(tx.Saved) || tx.Documents == nil {
				t.Fatal("missing mutable settings section")
			}
			want := tc.restart
			if want == "" {
				want = tc.revision
			}
			if tx.RevisionWithout(map[string]bool{"FLASH_K3_USB_SPEED": true}) != want {
				t.Fatal("restart revision changed")
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != tc.saved {
				t.Fatal("read changed original settings")
			}
			next := Clone(tx.Saved)
			ObjectAt(next, "environment")["PORT"] = "9090"
			if err := tx.Commit(next, nil); err != nil {
				t.Fatal(err)
			}
			if now, err := Load(path); err != nil || now.Get("PORT") != "9090" || now.Revision == tc.revision {
				t.Fatal("edit not saved", err)
			}
			if err := tx.Restore(); err != nil {
				t.Fatal(err)
			}
			if b, err := os.ReadFile(path); err != nil || string(b) != tc.saved {
				t.Fatal("rollback changed original settings")
			}
		})
	}
}

func TestConfigMalformed(t *testing.T) {
	path := clean(t)
	for _, v := range []string{
		`{"version":1,"version":1,"environment":{},"documents":{}}`,
		`{"version":1,"environment":null}`,
		`{"version":1,"documents":null}`,
		`{"version":1,"unknown":{}}`,
		`{"environment":{}}`,
		`{}`,
		`{"version":1,"environment":{"PORT":"1\n"},"documents":{}}`,
		`{"version":1,"environment":{},"documents":{"hardware":{"home_assistant":{"a":{"secret_token":"` + scopePrefix + strings.Repeat("0", 32) + `","slots":{"x":{}}}}}}}`,
	} {
		if err := os.WriteFile(path, []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
		if _, e := Load(path); e == nil {
			t.Fatal("invalid record accepted")
		}
	}
}
