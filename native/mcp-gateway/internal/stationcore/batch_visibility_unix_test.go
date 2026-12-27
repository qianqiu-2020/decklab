//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationweb"
)

func taskWeb(t *testing.T, f *apiFixture) (*stationaccess.Store, *httptest.Server, string, func(string, ...any)) {
	t.Helper()
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	store, err := stationaccess.Open(t.Context(), filepath.Join(t.TempDir(), "access"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	link, stop := stationweb.DemoLink(t.Context(), f.s)
	t.Cleanup(func() { stop() })
	secret := randomID()
	web, err := stationweb.New(stationweb.Config{Store: store, Password: secret, RequireLogin: true, Backend: link, StaticRoot: t.TempDir(), Agent: stationweb.AgentOptions{Base: f.s.config.Base, Root: f.s.config.BundleRoot}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(web)
	t.Cleanup(server.Close)
	return store, server, secret, exec
}

func TestTaskGrantLookup(t *testing.T) {
	f := apiStation(t, false)
	store, server, secret, exec := taskWeb(t, f)
	api, err := stationapi.Local(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
	const request = "same-request"
	type client struct{ token, actor, id string }
	var clients []client
	for _, scope := range []string{"all", "device", "connection"} {
		token, g, err := store.Issue(t.Context(), stationaccess.GrantRequest{
			Name: scope, Role: "maintainer", Scope: scope, Serial: a.Serial, Key: a.Key, Connection: a.Connection,
		})
		if err != nil {
			t.Fatal(err)
		}
		id := randomID()
		exec("INSERT INTO tasks VALUES(?,'serial-command',?,'','completed','{}','{}','',1,1,0)", id, g.Actor)
		exec("INSERT INTO flash_requests VALUES(?,?,?,?)", g.Actor, request, strings.Repeat("0", 64), id)
		exec("INSERT INTO task_targets VALUES(?,?,?)", id, a.Serial, a.Connection)
		exec("INSERT INTO task_board_targets VALUES(?,?)", id, a.Serial)
		clients = append(clients, client{token, g.Actor, id})
	}
	for i, c := range clients {
		other := clients[(i+1)%len(clients)]
		// MCP sends a generic actor. The Web service resolves the grant.
		mcp := api.Session("Bearer "+c.token, "decklab-mcp", "mcpc-0123456789abcdef")
		check := func(m object, err error) {
			t.Helper()
			task := child(m, "task")
			if err != nil || task["id"] != c.id || task["actor"] != c.actor {
				t.Fatalf("wrong receipt for grant %d: %v", i, err)
			}
		}
		check(mcp.GetTask(t.Context(), a, object{"request_id": request}))
		check(mcp.Original(t.Context(), a, request))
		check(api.Session("Bearer "+c.token, other.actor, "").Original(t.Context(), a, request))
		check(api.Session("Bearer "+secret, c.actor, "").Original(t.Context(), a, request))
		if _, err := mcp.GetTask(t.Context(), a, object{"task_id": other.id}); err == nil {
			t.Fatal("another grant's task was visible")
		}
	}
}

func TestHTTPBatchVisibility(t *testing.T) {
	f := apiStation(t, false)
	store, server, secret, exec := taskWeb(t, f)
	// A single-board inspection also references a parent, but has no slot suffix.
	batch, single := randomID(), randomID()
	rows := []struct {
		id, request, kind, result, details string
		private                            bool
	}{
		{batch, "batch-request", "hardware-enter-download", "{}", `{"identify_batch":{}}`, true},
		{randomID(), "legacy-request", "hardware-enter-download", `{"operation":"identify-batch"}`, "{}", true},
		{single, "single-request", "hardware-enter-download", "{}", `{"slot_control":{"slot_number":0}}`, false},
		{randomID(), "identify-usb-" + batch + "-slot0", "flash-inspect", "{}", fmt.Sprintf(`{"operation":"eeprom-read","parent_task_id":%q}`, batch), true},
		{randomID(), "identify-usb-" + single, "flash-inspect", "{}", fmt.Sprintf(`{"operation":"eeprom-read","parent_task_id":%q}`, single), false},
	}
	for _, row := range rows {
		exec(`INSERT INTO tasks VALUES(?,?,'web','','completed','{}',?,'',1,1,0)`, row.id, row.kind, row.result)
		exec("INSERT INTO flash_requests VALUES('web',?,?,?)", row.request, strings.Repeat("0", 64), row.id)
		exec("INSERT INTO flash_details VALUES(?,?,1)", row.id, row.details)
		if row.kind == "flash-inspect" {
			exec(`INSERT INTO flash_events VALUES(?,1,'{"stage":"inspect"}')`, row.id)
		}
	}

	for _, role := range []string{"owner", "observer", "operator", "maintainer"} {
		t.Run(role, func(t *testing.T) {
			var token string
			if role != "owner" {
				var err error
				token, _, err = store.Invite(t.Context(), role, role, false, 300)
				if err != nil {
					t.Fatal(err)
				}
			}
			get := func(path string, want int) object {
				t.Helper()
				req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/"+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				if role == "owner" {
					req.Header.Set("Authorization", "Bearer "+secret)
				} else {
					req.AddCookie(&http.Cookie{Name: "decklab_share", Value: token})
					req.Header.Set("X-DeckLab-Owner", "1") // Must not override the authenticated role.
				}
				resp, err := f.client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				var payload object
				if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil || resp.StatusCode != want {
					t.Fatalf("%s: got %d, want %d (%v)", path, resp.StatusCode, want, err)
				}
				return payload
			}
			for _, row := range rows {
				want := 200
				if row.private && role != "owner" {
					want = 404
				}
				for _, path := range []string{"task?id=" + row.id, "task?request_id=" + row.request + "&lookup_actor=web"} {
					task := child(get(path, want), "task")
					if want == 200 && (task["id"] != row.id || task["request_id"] != row.request) {
						t.Fatalf("%s: wrong receipt", path)
					}
				}
				if row.kind == "flash-inspect" {
					// Only maintainers can reach the event lookup among collaborators.
					if role == "observer" || role == "operator" {
						want = 403
					}
					page := get("flash-events?id="+row.id, want)
					if want == 200 && (child(page, "details")["request_id"] != row.request || page["next_cursor"] != float64(1)) {
						t.Fatalf("%s: wrong event page", row.request)
					}
				}
			}
		})
	}
}
