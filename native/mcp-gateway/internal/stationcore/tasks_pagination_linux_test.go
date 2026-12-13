//go:build decklab_registry_slice

package stationcore

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationweb"
)

func TestHTTPTasksPagination(t *testing.T) {
	f := apiStation(t, false)
	db, err := sql.Open("sqlite", filepath.Join(f.s.config.Base, "registry.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	insert := func(stmt string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(t.Context(), stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	id := func(n int) string { return fmt.Sprintf("%024x", n) }
	// Newest first: a mixed task, another board, an owner-only batch,
	// then 101 tasks visible to both roles on the requested board.
	other := randomID()
	for i := 1; i <= 104; i++ {
		kind, result := "identify", "{}"
		if i == 102 {
			kind, result = "hardware-enter-download", `{"operation":"identify-batch"}`
		}
		insert(`INSERT INTO tasks VALUES(?,?,'web','','completed','{}',?,'',?,?,0)`, id(i), kind, result, i, i)
		if i != 103 {
			insert("INSERT INTO task_targets VALUES(?,?,?)", id(i), "BOARD-1", f.a.id)
		}
		if i >= 103 {
			insert("INSERT INTO task_targets VALUES(?,?,?)", id(i), "BOARD-2", other)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	store, err := stationaccess.Open(t.Context(), filepath.Join(t.TempDir(), "access"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token, _, err := store.Invite(t.Context(), "observer", "observer", false, 300)
	if err != nil {
		t.Fatal(err)
	}
	link, stop := stationweb.DemoLink(t.Context(), f.s)
	defer stop()
	secret := randomID()
	web, err := stationweb.New(stationweb.Config{Store: store, Password: secret, RequireLogin: true, Backend: link, StaticRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(web)
	defer server.Close()
	scope := "&target_serial=BOARD-1&key=" + url.QueryEscape(f.a.key()) + "&serial=BOARD-1"
	page := func(owner bool, query string, status, first, count int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", server.URL+"/api/tasks?"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		if owner {
			req.Header.Set("Authorization", "Bearer "+secret)
		} else {
			req.AddCookie(&http.Cookie{Name: "decklab_share", Value: token})
			req.Header.Set("X-DeckLab-Owner", "1")
		}
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var payload struct{ Tasks []struct{ ID string } }
		if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil || resp.StatusCode != status {
			t.Fatalf("%s: got HTTP %d, want %d (%v)", query, resp.StatusCode, status, err)
		}
		if status != 200 {
			return
		}
		if payload.Tasks == nil || len(payload.Tasks) != count {
			t.Fatalf("%s: got %d tasks, want an array of %d", query, len(payload.Tasks), count)
		}
		for i, task := range payload.Tasks {
			if task.ID != id(first-i) {
				t.Fatalf("%s: task %d got %q, want %q", query, i, task.ID, id(first-i))
			}
		}
	}
	page(true, "limit=100&offset=0"+scope, 200, 102, 100)
	page(true, "limit=100&offset=100"+scope, 200, 2, 2)
	page(false, "limit=100&offset=0"+scope, 200, 101, 100)
	page(false, "limit=100&offset=100"+scope, 200, 1, 1)
	page(false, "offset=1"+scope, 200, 100, 20)
	page(false, "limit=1&offset=2147483648"+scope, 200, 0, 0)
	page(false, "limit=100&target_serial=BOARD-2&serial=BOARD-1", 200, 0, 0)
	page(true, "limit=100&offset=0&target_id="+randomID()+"&target_generation=1", 200, 0, 0)
	for _, query := range []string{"limit=101", "limit=0", "limit=x", "offset=-1", "offset=x"} {
		page(true, query+scope, 400, 0, 0)
	}
}
