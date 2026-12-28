//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestSerialDriverPreviewOwnerOnly(t *testing.T) {
	const path = "/api/plugins/serial-preview"
	const body = `{"profile_json":"{}","slot":0,"unit":1,"action_id":"read-v","reply_hex":"5631"}`
	calls := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var m object
		if r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("X-DeckLab-Owner") != "1" ||
			json.NewDecoder(r.Body).Decode(&m) != nil || m["profile_json"] != "{}" || m["slot"] != float64(0) || m["unit"] != float64(1) ||
			m["action_id"] != "read-v" || m["reply_hex"] != "5631" {
			t.Errorf("unexpected preview request %s %s %v", r.Method, r.URL.Path, m)
		}
		reply(w, 200, object{"profile": object{"id": "meter"}, "frames": []object{{"id": "read-v", "send_hex": "56", "example_hex": "5631"}}, "matched": true, "reading": object{"value": "1.00", "unit": "V"}})
	}, nil)
	for _, scope := range []string{"device", "all", "connection"} {
		call(t, s, bearer(request(path, body), issue(t, s, scope, "maintainer")), 403)
	}
	if _, why := s.plan(request(path, body), principal{share: "fixture"}, object{}); why == nil || why.status != 403 {
		t.Fatal("anonymous link could preview profiles")
	}
	malformed := bearer(request(path, body), s.admin())
	malformed.Header.Set("Content-Type", "text/plain")
	call(t, s, malformed, 400)
	got := output(t, call(t, s, bearer(request(path, body), s.admin()), 200))
	if calls != 1 || got["matched"] != true || got["reading"].(object)["value"] != "1.00" || got["frames"].([]any)[0].(object)["send_hex"] != "56" {
		t.Fatal("missing owner preview response", calls, got)
	}
}

func TestSerialDriverScopeAndConnection(t *testing.T) {
	const path = "/api/task-start"
	const query = "/api/hardware?key=port&serial=ok&connection_id=link"
	posts := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/hardware":
			if r.URL.Query().Get("connection_id") != "link" {
				t.Error("lost connection pin")
			}
			reply(w, 200, object{"actions": []string{"reset"}, "serial_drivers": []object{{"id": "meter"}}})
		case path:
			posts++
			var body object
			if json.NewDecoder(r.Body).Decode(&body) != nil || body["kind"] != "hardware-driver" || body["serial"] != "ok" || body["connection_id"] != "link" || body["driver_action"] != "read-v" || body["wiring_revision"] != strings.Repeat("a", 64) {
				t.Error("changed hardware target or action")
			}
			reply(w, 200, object{"ok": true})
		default:
			t.Error("unexpected backend route", r.URL.Path)
		}
	}, nil)
	body := object{"key": "port", "kind": "hardware-driver", "serial": "ok", "connection_id": "link", "request_id": "custom-1", "driver_action": "read-v", "wiring_revision": strings.Repeat("a", 64)}
	run := func(token string, want int) {
		t.Helper()
		raw, _ := json.Marshal(body)
		call(t, s, bearer(request(path, string(raw)), token), want)
	}
	for _, tc := range []struct {
		scope, role string
		allowed     bool
	}{
		{"device", "operator", true}, {"device", "maintainer", true}, {"device", "", true}, {"all", "operator", true}, {"all", "maintainer", true},
		{"device", "observer", false}, {"all", "observer", false}, {"connection", "operator", false}, {"connection", "maintainer", false},
	} {
		tok := issue(t, s, tc.scope, tc.role)
		got := output(t, call(t, s, bearer(request(query, ""), tok), 200))
		if has(got, "serial_drivers") != tc.allowed || !has(got, "actions") {
			t.Fatal(tc, got)
		}
		if tc.allowed {
			run(tok, 200)
		} else {
			run(tok, 403)
		}
	}
	run(s.admin(), 200)
	tok := issue(t, s, "device", "operator")
	body["serial"] = "sibling"
	run(tok, 403)
	body["serial"] = "ok"
	for _, key := range []string{"connection_id", "request_id", "serial"} {
		old := body[key]
		delete(body, key)
		run(s.admin(), 400)
		body[key] = old
	}
	for _, p := range []principal{
		{share: "fixture"},
		{actor: "service"},
		{actor: "fleet", fleet: true, grant: &stationaccess.Grant{Scope: "device", Role: "maintainer", Serial: "ok", Fleet: &stationaccess.Maintenance{Allocation: "fixture"}}},
		{actor: "agent", grant: &stationaccess.Grant{Scope: "device", Serial: "ok", Issuer: "member"}},
		{member: &stationaccess.Member{Role: "observer"}},
	} {
		if _, why := s.plan(request(path, "{}"), p, body); why == nil || why.status != 403 {
			t.Fatalf("unexpected custom action access: %+v", p)
		}
	}
	for _, role := range []string{"maintainer", "operator"} {
		c, why := s.plan(request(path, "{}"), principal{member: &stationaccess.Member{Role: role}}, body)
		if why != nil || c.headers.Get("X-DeckLab-Owner") != "0" {
			t.Fatal("wrong collaborator access", role, why)
		}
	}
	if posts != 6 {
		t.Fatalf("expected six admissions, got %d", posts)
	}
}
