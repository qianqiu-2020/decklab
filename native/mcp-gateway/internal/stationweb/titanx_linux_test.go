//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtitanx"
)

func TestTitanXRetireBeforeStartingWorker(t *testing.T) {
	for _, action := range []string{"prepare", "wait-idle", "supervisor", "supervisor-no-loopback", "prepare-no-loopback", "missing", "incompatible"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			base := t.TempDir()
			paths := stationcases.LocalPaths(base)
			if err := os.Mkdir(paths.GUI, 0700); err != nil {
				t.Fatal(err)
			}
			db, err := stationaccess.Open(ctx, filepath.Join(base, "agent-grants.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			token, _, err := db.Issue(ctx, stationaccess.GrantRequest{Scope: "device", Serial: "demo"})
			if err != nil {
				t.Fatal(err)
			}
			record, _ := json.Marshal(object{"slots": object{"1": "demo"}, "tokens": object{"demo": token}})
			config := filepath.Join(paths.GUI, "edge.yaml")
			for path, data := range map[string][]byte{config: []byte("backend: decklab\n"), filepath.Join(base, "titanx-worker.json"): record} {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			s := stationtitanx.Station{Workbench: paths}
			if s.WorkerWarning(ctx, db) == "" {
				t.Fatal("owner cannot see pending retirement")
			}
			s.Devices = func(context.Context) ([]object, error) {
				return []object{{"serial": "demo", "info": object{"identity_status": "confirmed"},
					"busy": false, "session_active": false, "task_busy": false, "input_owner": nil, "operation": nil}}, nil
			}
			origin := titanXLoopback("0.0.0.0", "8080")
			const profile = `{"mode":"personal","node_id":"pc-demo","api_url":"https://example.test","broker":"ssl://mqtt.example.test:8883","agent_key":"example-node","mcp_token":"example-key","slots":{"1":"demo"}}`
			noLoopback := action == "supervisor-no-loopback" || action == "prepare-no-loopback"
			withProfile := noLoopback || action == "missing" || action == "incompatible"
			if noLoopback {
				origin = titanXLoopback("192.0.2.1", "8080")
				if origin != "" {
					t.Fatal("non-loopback listener selected")
				}
			}
			if withProfile {
				if err := os.WriteFile(paths.PersonalPath(), []byte(profile), 0600); err != nil {
					t.Fatal(err)
				}
				if cfg, err := s.Read(); err != nil || cfg == nil {
					t.Fatal("invalid test profile", err)
				}
			}
			if action == "supervisor" || action == "supervisor-no-loopback" {
				// Test the Windows supervisor with a missing component. It
				// must never launch anything to retire old credentials.
				w := NewTitanXWorker(base, base, "1.2.3", nil)
				w.station = s
				defer w.Close()
				if w.Tick(origin) != "activating" {
					t.Fatal("retirement did not start")
				}
				select {
				case <-w.done:
				case <-time.After(3 * time.Second):
					t.Fatal("waiting for missing component")
				}
				if w.Tick(origin) != "inactive" {
					t.Fatal("component activated")
				}
			} else if withProfile {
				worker := ""
				if action == "incompatible" {
					worker = filepath.Join(base, "old-edge")
					if err := os.WriteFile(worker, []byte("decklab"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if err := applyTitanX(ctx, s, db, "prepare", origin, config, worker); err == nil {
					t.Fatal("allowed worker without compatible component or loopback")
				}
			} else {
				if err := applyTitanX(ctx, s, db, action, origin, config, ""); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Lookup(ctx, token, "", nil); !errors.Is(err, stationaccess.ErrDenied) {
				t.Fatal("old grant remains valid", err)
			}
			if s.WorkerWarning(ctx, db) != "" {
				t.Fatal("completed retirement still blocks the owner")
			}
			if _, err := os.Lstat(config); !os.IsNotExist(err) {
				t.Fatal("left usable worker configuration", err)
			}
			data, err := os.ReadFile(paths.PersonalPath())
			if !withProfile && !os.IsNotExist(err) || withProfile && string(data) != profile {
				t.Fatal("changed personal profile")
			}
			if _, err := os.Lstat(filepath.Join(base, "titanx-personal-worker.json")); !os.IsNotExist(err) {
				t.Fatal("created personal grant without compatible component", err)
			}
		})
	}
	if err := TitanXCommand([]string{"enroll"}); err == nil {
		t.Fatal("lab enrollment retained")
	}
}
