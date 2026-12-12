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

func TestConfigMalformed(t *testing.T) {
	path := clean(t)
	for _, v := range []string{
		`{"version":1,"version":1,"environment":{},"documents":{}}`,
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
