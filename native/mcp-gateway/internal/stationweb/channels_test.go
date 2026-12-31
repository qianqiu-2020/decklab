//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestExtensionChannelScope(t *testing.T) {
	var headers http.Header
	var data object
	var sends int
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if serveAccessFeatures(w, r) {
			return
		}
		sends++
		headers = r.Header.Clone()
		data = nil
		if r.URL.Path == "/api/channels" {
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&data) != nil || has(data, "client_id") {
				t.Fatal("unexpected channels payload")
			}
			reply(w, 200, object{"channels": []object{}})
			return
		}
		if r.URL.Path != "/api/devices" && r.URL.Path != "/api/usb-topology" {
			t.Fatal("unexpected route", r.URL.Path)
		}
		reply(w, 200, object{"devices": []object{}})
	}, nil)
	const route = "/api/channels"
	const list = `{"action":"list","actor":"web","client_id":"sample"}`
	board := issue(t, s, "device", "maintainer")
	all := issue(t, s, "all", "maintainer")
	for _, g := range [][2]string{{"device", "operator"}, {"connection", "maintainer"}, {"all", "observer"}, {"all", "operator"}, {"device", ""}, {"all", ""}} {
		call(t, s, bearer(request(route, list), issue(t, s, g[0], g[1])), 403)
	}
	for _, p := range []principal{
		{member: &stationaccess.Member{Role: "maintainer"}},
		{share: "sample"},
		{actor: "service"},
		{grant: &stationaccess.Grant{Scope: "device", Role: "maintainer", Serial: "ok", Fleet: &stationaccess.Maintenance{}}},
	} {
		if p.allows("POST", route, object{"action": "list"}) {
			t.Fatal("nonstation grant permitted")
		}
	}
	call(t, s, bearer(request(route, `{"action":"open","connection_id":"link"}`), board), 403)
	call(t, s, bearer(request(route, `{"action":"list","serial":"other"}`), board), 403)
	call(t, s, bearer(request(route, `{"action":"call","serial":"other"}`), board), 403)
	call(t, s, bearer(request(route+"?serial=ok", list), board), 400)
	for _, token := range []string{s.admin(), board, all} {
		call(t, s, bearer(request(route, `{"action":"status","request_id":"example-123"}`), token), 400)
		for _, body := range []string{`{"action":"bind"}`, `{"action":"recover"}`} {
			call(t, s, bearer(request(route, body), token), 403)
		}
	}
	if sends != 0 {
		t.Fatal("unauthorized request reached collector")
	}
	for _, scope := range []struct{ token, serial string }{{board, "ok"}, {all, ""}} {
		for _, body := range []string{list, `{"action":"open","serial":"ok"}`, `{"action":"close"}`, `{"action":"renew"}`, `{"action":"call"}`, `{"action":"status"}`} {
			r := bearer(request(route, body), scope.token)
			r.Header.Set("X-DeckLab-Client-Id", "sample")
			r.Header.Set("X-DeckLab-Channel-Agent", "0")
			r.Header.Set("X-DeckLab-Owner", "1")
			r.Header.Set("X-DeckLab-Recovery-Maintainer", `{"serial":"other","actor":"web"}`)
			r.Header.Set("X-DeckLab-Actor", "web")
			call(t, s, r, 200)
			var grant object
			actor := headers.Get("X-DeckLab-Actor")
			if !strings.HasPrefix(actor, "shared-agent/") || data["actor"] != actor || headers.Get("Authorization") != "" ||
				headers.Get("X-DeckLab-Owner") != "0" || headers.Get("X-DeckLab-Channel-Agent") != "1" ||
				headers.Get("X-DeckLab-Grant-Generation") == "" || !strings.HasPrefix(headers.Get("X-DeckLab-Client-Id"), "api-") ||
				json.Unmarshal([]byte(headers.Get("X-DeckLab-Recovery-Maintainer")), &grant) != nil ||
				grant["actor"] != actor || grant["serial"] != scope.serial {
				t.Fatal("incorrect grant", headers, data)
			}
			if scope.serial != "" {
				if data["serial"] != scope.serial || headers.Get("X-DeckLab-Device-Maintainer") != "1" {
					t.Fatal("lost board scope", data)
				}
			} else if headers.Get("X-DeckLab-Maintainer-Scope") != "all" || data["action"] != "open" && has(data, "serial") {
				t.Fatal("lost all scope", data)
			}
		}
	}
	admin, err := s.cfg.Store.OpenAdmin(t.Context(), s.admin())
	if err != nil {
		t.Fatal(err)
	}
	owner := func(path, body string) *http.Request {
		r := request(path, body)
		r.AddCookie(&http.Cookie{Name: s.cookieName(r, "admin"), Value: admin})
		r.Header.Set("Origin", "http://"+r.Host)
		return r
	}
	for _, path := range []string{"/api/devices", "/api/usb-topology"} {
		call(t, s, bearer(request(path, ""), s.admin()), 200)
		if headers.Get("X-DeckLab-Channel-Agent") != "1" {
			t.Fatal("owner bearer could read device channels", path)
		}
		call(t, s, owner(path, ""), 200)
		if headers.Get("X-DeckLab-Channel-Agent") != "" {
			t.Fatal("browser lost channel annotations", path)
		}
	}
	for _, body := range []string{list, `{"action":"bind","client_id":"sample"}`, `{"action":"recover","client_id":"sample"}`} {
		r := owner(route, body)
		r.Header.Set("X-DeckLab-Client-Id", "sample")
		call(t, s, r, 200)
		if headers.Get("X-DeckLab-Channel-Agent") != "" || !strings.HasPrefix(headers.Get("X-DeckLab-Client-Id"), "web-") ||
			headers.Get("X-DeckLab-Owner") != "1" || data["actor"] != "web" {
			t.Fatal("browser owner lost access", headers, data)
		}
	}
	bad := owner(route, list)
	bad.Header.Set("X-DeckLab-Client-Id", "other")
	call(t, s, bad, 400)
	if output(t, call(t, s, owner("/api/access", ""), 200))["extension_channels_authorized"] != true {
		t.Fatal("owner browser access missing")
	}
	for _, basic := range []bool{false, true} {
		token := func(path, body string) *http.Request {
			r := request(path, body)
			if basic {
				r.SetBasicAuth("decklab", s.admin())
			} else {
				bearer(r, s.admin())
			}
			return r
		}
		call(t, s, token(route, list), 200)
		if headers.Get("X-DeckLab-Owner") != "1" || headers.Get("X-DeckLab-Channel-Agent") != "1" ||
			!strings.HasPrefix(headers.Get("X-DeckLab-Client-Id"), "api-") || data["actor"] != "web" {
			t.Fatal("agent could reuse owner browser identity", headers)
		}
		call(t, s, token(route, `{"action":"bind"}`), 403)
		if output(t, call(t, s, token("/api/access", ""), 200))["extension_channels_authorized"] != false {
			t.Fatal("agent advertised browser access")
		}
	}
}

func TestExtensionChannelUnconfiguredAndDemo(t *testing.T) {
	cfg := func(c *Config) { c.Password = ""; c.RequireLogin = false }
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { reply(w, 200, object{"channels": []object{}}) }, cfg)
	const body = `{"action":"list"}`
	call(t, s, request("/api/channels", body), 200)
	remote := request("/api/channels", body)
	remote.RemoteAddr = "192.0.2.45:58321"
	call(t, s, remote, 403)
	demo := fixture(t, nil, func(c *Config) {
		cfg(c)
		c.Backend.transport = demoTransport{c.Backend.transport}
	})
	call(t, demo, request("/api/channels", body), 403)
	if output(t, call(t, demo, request("/api/access", ""), 200))["extension_channels_authorized"] != false {
		t.Fatal("demo advertised extension management")
	}
}
