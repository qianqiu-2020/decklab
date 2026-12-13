//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestBoardPluginPolicy(t *testing.T) {
	const path = "/api/plugins/board-control"
	const body = `{"id":"modbus-driver"}`
	calls := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != path || r.Header.Get("X-DeckLab-Owner") != "1" || r.Header.Get("Authorization") != "" {
			t.Error("invalid collector context")
		}
		if r.Method == "POST" {
			var m object
			if json.NewDecoder(r.Body).Decode(&m) != nil || len(m) != 1 || m["id"] != "modbus-driver" {
				t.Error("unexpected plugin payload")
			}
			reply(w, 202, object{"state": "installing"})
		} else {
			reply(w, 200, object{"available": true, "plugins": []object{}})
		}
	}, func(c *Config) { c.ServiceTokens = map[string]string{"agent": "fixture-agent"} })
	for _, data := range []string{"", body} {
		r := bearer(request(path, data), "fixture-agent")
		r.Header.Set("X-DeckLab-Owner", "1")
		call(t, s, r, 403)
	}
	owner := func(body string) *http.Request { return bearer(request(path, body), s.admin()) }
	call(t, s, owner(""), 200)
	call(t, s, owner(body), 202)
	bad := owner(body)
	bad.Header.Set("Content-Type", "text/plain")
	call(t, s, bad, 400)
	call(t, s, owner(strings.Repeat(" ", 512)+body), 413)
	if calls != 2 {
		t.Fatal("private plugin policy failed")
	}
}
