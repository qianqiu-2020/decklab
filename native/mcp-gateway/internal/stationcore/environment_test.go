//go:build decklab_registry_slice

package stationcore

import (
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
)

func TestCollectorAuditEnvironment(t *testing.T) {
	const key = "DECKLAB_TERMINAL_AUDIT_PER_BOARD"
	t.Setenv(key, "")
	load := func(base, value string, version int, writing bool) {
		t.Helper()
		if value == "unset" {
			if err := os.Unsetenv(key); err != nil {
				t.Fatal(err)
			}
		} else {
			t.Setenv(key, value)
		}
		o := Options{Base: base}
		o.AuditPolicy.FreshDefault = true
		if err := o.LoadSettings(); err != nil {
			t.Fatal(err)
		}
		db, err := stationdb.OpenRegistry(t.Context(), filepath.Join(base, "registry.sqlite3"), o.AuditPolicy)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if db.Version != version || db.WriteAudit != writing {
			t.Fatalf("override %q: schema %d, per-board writes %v", value, db.Version, db.WriteAudit)
		}
	}

	fresh := t.TempDir()
	load(fresh, "unset", 17, true)
	load(fresh, "0", 17, false)
	load(fresh, "unset", 17, true)
	for _, disabled := range []string{"0", "", "true"} {
		base := t.TempDir()
		load(base, disabled, 16, false)
		load(base, "unset", 16, false)
		load(base, "1", 17, true)
		load(base, "unset", 17, false)
	}
}

func TestCollectorWorkerEnvironment(t *testing.T) {
	base := t.TempDir()
	packaged := filepath.Join(base, "terminal-worker", "decklab-terminal-worker")
	custom := filepath.Join(base, "reviewed worker")
	for _, value := range []string{"", custom} {
		t.Setenv("DECKLAB_TERMINAL_GO_WORKER", value)
		o := Options{Base: base, TerminalWorker: packaged}
		if err := o.LoadSettings(); err != nil {
			t.Fatal(err)
		}
		if value == "" && o.TerminalWorker != packaged || value != "" && o.TerminalWorker != custom {
			t.Fatal("wrong terminal worker")
		}
	}
}

func TestCollectorEnvironmentWebScope(t *testing.T) {
	for _, key := range []string{"TERMINAL_GO_WORKER", "TERMINAL_AUDIT_PER_BOARD"} {
		base := t.TempDir()
		doc := `{"version":1,"environment":{"` + key + `":"1"},"documents":{}}`
		if err := os.WriteFile(filepath.Join(base, "web-settings.json"), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		if svc := NewSettings(base, "backend"); svc.Err() == nil {
			t.Fatalf("startup accepted process-only option %q from Web settings", key)
		}
	}
}
