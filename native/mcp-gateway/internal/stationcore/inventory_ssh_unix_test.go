//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationtask"
)

func TestInventorySSHLinkEvidence(t *testing.T) {
	for _, tc := range []struct {
		service       string
		address       bool
		before, saved string
	}{
		{"running", true, "observed", "observed"},
		{"active", true, "observed", "observed"},
		{"inactive", true, "last_seen", "configured"},
		{"running", false, "unknown", "configured"},
	} {
		t.Run(tc.service+"-"+tc.before, func(t *testing.T) {
			s, p := readerFixture(t)
			info := s.boards["BOARD-1"].info
			info["sshd"] = tc.service
			if tc.address {
				info["ips"] = []any{"eth0 192.0.2.5/24"}
			}
			a := assertReader(t, s, p, "BOARD-1")
			check := func(r request, want string, saved bool) {
				t.Helper()
				r.ctx = t.Context()
				data, err := json.Marshal(s.serialDirectory(r)["devices"])
				var rows []object
				if err != nil || json.Unmarshal(data, &rows) != nil || len(rows) != 1 {
					t.Fatal("invalid serialized devices")
				}
				ssh := child(child(rows[0], "links"), "ssh")
				settings := child(rows[0], "ssh_settings")
				if want == "" {
					if ssh != nil || len(settings) != 0 {
						t.Fatal("connection-only view exposed SSH")
					}
					return
				}
				if ssh["state"] != want || (settings["saved"] == true) != saved {
					t.Fatalf("wrong SSH evidence: got %v, want %s saved=%t", ssh["state"], want, saved)
				}
				names, ok := ssh["capabilities"].([]any)
				if !ok || want == "observed" && (len(names) != 1 || names[0] != "ssh") || want != "observed" && len(names) != 0 {
					t.Fatalf("wrong advertised capabilities for %s: %v", want, names)
				}
			}
			owner := request{actor: "web", owner: true}
			agent := request{actor: "agent"}
			check(agent, tc.before, false)
			reply, err := s.registry.Terminal(t.Context(), stationtask.TerminalRequest{
				Action: "save-login", Serial: a.serial(), ConnectionID: a.id,
				User: "operator", Password: "sample", Revision: new(int64),
			})
			if err != nil || reply.Changed == nil || !*reply.Changed {
				t.Fatal("could not save temporary login", err)
			}
			check(owner, tc.saved, true)
			check(agent, tc.saved, true)
			check(request{actor: "agent", connection: a.id}, "", false)
			if err := os.Remove(filepath.Join(s.config.Directory, p.port.Key)); err != nil {
				t.Fatal(err)
			}
			if err := s.Scan(t.Context()); err != nil {
				t.Fatal(err)
			}
			// The directory could have fetched settings just before disconnect.
			stale := s.snapshotWithSSH(view{a, a.board}, false, false, object{"saved": true, "user": "operator"})
			if len(child(stale, "ssh_settings")) != 0 {
				t.Fatal("login metadata survived a disconnect outside owner scope")
			}
			check(owner, "configured", true)
			if tc.address {
				check(agent, "last_seen", false)
			} else {
				check(agent, "unknown", false)
			}
		})
	}
}
