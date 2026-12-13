//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"io"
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
	if calls != 2 { // one list, one install
		t.Fatal("private plugin policy failed")
	}
}

func TestBoardPluginCollectorReplies(t *testing.T) {
	const path = "/api/plugins/board-control"
	const body = `{"id":"modbus-driver"}`
	for _, tc := range []struct {
		name             string
		status, expected int
		reply            object
	}{
		{"missing", 404, 404, object{"error": "not found", "code": "not-found"}},
		{"not-installed", 404, 404, object{"error": "plugin not found", "code": "not-found"}},
		{"unavailable", 409, 409, object{"error": "unsupported", "code": "conflict"}},
		{"denied", 401, 503, object{"error": "denied"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			methods := []string{}
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.Method)
				reply(w, tc.status, tc.reply)
			}, func(c *Config) { c.Agent.Base = t.TempDir(); c.PackageVersion = "1.2.3" })
			if tc.status == 401 {
				s.cfg.Backend.token = strings.Repeat("x", 36)
			}
			for _, data := range []string{"", body} {
				result := output(t, call(t, s, bearer(request(path, data), s.admin()), tc.expected))
				if tc.status != 401 && result["error"] != tc.reply["error"] {
					t.Fatal("lost collector error")
				}
			}
			if strings.Join(methods, ",") != "GET,POST" {
				t.Fatalf("unexpected plugin calls: %v", methods)
			}
		})
	}
}

func TestBoardPluginLostInstallReceipt(t *testing.T) {
	calls := 0
	s := fixture(t, nil, nil)
	s.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls != 1 || r.Method != "POST" {
			t.Fatal("extra request during plugin installation")
		}
		return nil, io.ErrUnexpectedEOF
	})
	call(t, s, bearer(request("/api/plugins/board-control", `{"id":"modbus-driver"}`), s.admin()), 503)
	if calls != 1 {
		t.Fatal(calls)
	}
}

func TestBoardPluginOpenRemote(t *testing.T) {
	s := fixture(t, nil, func(c *Config) { c.RequireLogin = false; c.Password = "" })
	for _, key := range []string{"Forwarded", "X-Real-IP", "X-Forwarded-For", "Tailscale-User-Login", "Origin"} {
		r := request("/api/plugins/board-control", "")
		if key == "Origin" {
			r.Header.Add(key, "http://"+r.Host)
		}
		r.Header.Add(key, "example.test")
		if m := output(t, call(t, s, r, 403)); m["code"] != "owner-password-required" {
			t.Fatal(key, m)
		}
	}
}
