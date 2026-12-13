//go:build decklab_registry_slice

package stationcore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestHTTPBatchVisibility(t *testing.T) {
	f := apiStation(t, false)
	db, err := sql.Open("sqlite", filepath.Join(f.s.config.Base, "registry.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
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

	store, err := stationaccess.Open(t.Context(), filepath.Join(t.TempDir(), "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	link, stop := stationweb.DemoLink(t.Context(), f.s)
	defer stop()
	secret := randomID()
	web, err := stationweb.New(stationweb.Config{Store: store, Password: secret, RequireLogin: true, Backend: link, StaticRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(web)
	defer server.Close()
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
