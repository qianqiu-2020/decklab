//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
)

func TestMCPAllowedHosts(t *testing.T) {
	settings := stationsettings.NewDemo(t.TempDir())
	settings.OverrideDefaults(map[string]string{"MCP_ALLOWED_HOSTS": " alias.example.test:8443 ,plain.example.test, default.example.test:443,http.example.test:80, any.example.test:*, [2001:db8::1]:*, [2001:db8::2]:8443, *,*:**, *.example.test:*, user@other.example.test:*, https://other.example.test,other.example.test/, other.example.test:8443:*, invalid.example.test:0,invalid.example.test:65536"})
	count := 0
	s := fixture(t, nil, func(c *Config) {
		c.Settings = settings
		c.MCP = func(w http.ResponseWriter, r *http.Request, who Caller) {
			count++
			if who.Owner || who.Scope != "device:maintainer" || r.Header.Get("X-DeckLab-MCP-Owner") != "" || r.Header.Get("X-Forwarded-Proto") != "" {
				t.Error("alias changed credential or proxy authority")
			}
			reply(w, 200, object{})
		}
	})
	token := issue(t, s, "device", "maintainer")
	post := func(host, credential string) *http.Request {
		r := bearer(request("/mcp", `{"method":"tools/list","id":1}`), credential)
		r.Host = host
		r.Header.Set("X-DeckLab-MCP-Owner", "1")
		r.Header.Set("X-Forwarded-Proto", "https")
		return r
	}
	valid := []string{"ALIAS.example.test:8443", "plain.example.test", "default.example.test", "default.example.test:443", "http.example.test", "http.example.test:80", "any.example.test", "any.example.test:1", "any.example.test:65535", "[2001:db8::1]", "[2001:db8::1]:8443", "[2001:db8::2]:8443"}
	for _, host := range valid {
		r := post(host, token)
		r.Header.Set("Origin", "https://"+host)
		call(t, s, r, 200)
	}
	for _, host := range []string{"", "*", "alias.example.test", "alias.example.test:443", "plain.example.test:443", "default.example.test:80", "other.example.test", "other.example.test:8443", "invalid.example.test", "any.example.test:*", "any.example.test:0", "any.example.test:65536", "any.example.test:443/", "user@any.example.test:8443", "any.example.test.invalid:443", "[2001:db8::2]", "2001:db8::1", "[2001:db8::1]:foo"} {
		call(t, s, post(host, token), 403)
	}
	const alias = "alias.example.test:8443"
	cross := post(alias, token)
	cross.Header.Set("Origin", "https://alias.example.test")
	call(t, s, cross, 403)
	call(t, s, post(alias, "bad-token"), 401)
	call(t, s, post(alias, s.admin()), 401)
	if count != len(valid) {
		t.Fatal("misrouted MCP request")
	}
	// The alias is not a public Web address, trusted proxy or direct origin.
	r := bearer(request("/api/access", ""), s.admin())
	r.Host = alias
	if direct(r) || s.secure(r) || s.hostAllowed(r) || output(t, call(t, s, r, 200))["share_host_allowed"] != false {
		t.Fatal("MCP alias broadened Web authority")
	}
	d := bearer(request("/api/desktop/stream", ""), s.admin())
	d.Host = alias
	d.Header.Set("Origin", "http://"+alias)
	call(t, s, d, 403)
}
