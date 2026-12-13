//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationboard"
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
	if calls != 3 { // list, probe, install
		t.Fatal("private plugin policy failed")
	}
}

func TestBoardPluginCompatibility(t *testing.T) {
	const path = "/api/plugins/board-control"
	const body = `{"id":"modbus-driver"}`
	missing := object{"error": "not found", "code": "not-found"}
	for _, tc := range []struct {
		name              string
		reply             object
		status, get, post int
	}{
		{"missing", missing, 404, 200, 409},
		{"business", object{"code": "not-found", "error": "plugin not found"}, 404, 404, 404},
		{"with-details", object{"error": "not found", "code": "not-found", "plugin": "modbus-driver"}, 404, 404, 404},
		{"denied", object{"error": "denied"}, 401, 503, 503},
		{"unsupported", object{"available": false, "plugins": []object{}}, 200, 200, 409},
		{"invalid", object{}, 200, 503, 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gets := 0
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" {
					t.Fatal("unexpected backend write")
				}
				gets++
				reply(w, tc.status, tc.reply)
			}, nil)
			s.cfg.Backend.token = strings.Repeat("x", 36)
			for _, v := range []struct {
				body string
				want int
			}{{"", tc.get}, {body, tc.post}} {
				m := output(t, call(t, s, bearer(request(path, v.body), s.admin()), v.want))
				if v.want == 200 && (m["available"] != false || str(m, "unavailable_reason") == "") {
					t.Fatal("missing unavailable reason")
				}
				if tc.name == "denied" && (m["code"] != "backend-unavailable" || !strings.Contains(str(m, "error"), "认证失败")) {
					t.Fatal("missing backend auth diagnosis")
				}
				if v.want == 404 && m["error"] != tc.reply["error"] {
					t.Fatal("lost business response")
				}
			}
			if gets != 2 {
				t.Fatal(gets)
			}
		})
	}
}

func TestBoardPluginLostInstallReceipt(t *testing.T) {
	calls := 0
	s := fixture(t, nil, nil)
	s.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 && r.Method == "GET" {
			w := httptest.NewRecorder()
			reply(w, 200, object{"available": true, "plugins": []object{}})
			return w.Result(), nil
		}
		if calls != 2 || r.Method != "POST" {
			t.Fatal("retried ambiguous installation")
		}
		return nil, io.ErrUnexpectedEOF
	})
	call(t, s, bearer(request("/api/plugins/board-control", `{"id":"modbus-driver"}`), s.admin()), 503)
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestBoardPluginLegacyLocal(t *testing.T) {
	const path = "/api/plugins/board-control"
	base := t.TempDir()
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Fatal("unexpected install")
		}
		reply(w, 404, object{"error": "not found", "code": "not-found"})
	}, func(c *Config) { c.Agent.Base = base; c.PackageVersion = "1.2.3" })
	stop := s.plugins.serve(t.Context())
	defer stop()
	list := output(t, call(t, s, bearer(request(path, ""), s.admin()), 200))
	if !stationboard.Supported() {
		if list["available"] != false || str(list, "unavailable_reason") == "" {
			t.Fatal(list)
		}
		return
	}
	if list["available"] != true || len(list["plugins"].([]any)) != 2 {
		t.Fatal(list)
	}
	for _, data := range []string{`{"id":"unknown"}`, `{"id":"modbus-driver","path":"/other"}`} {
		call(t, s, bearer(request(path, data), s.admin()), 400)
	}
	// A known local installation lets Queue return without fetching a release.
	dir := filepath.Join(base, "board-drivers", "modbus-driver", "1.2.3")
	if e := os.MkdirAll(dir, 0700); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"manifest.json", "receipt.json"} {
		if e := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	got := output(t, call(t, s, bearer(request(path, `{"id":"modbus-driver"}`), s.admin()), 202))
	if got["state"] != "installed" {
		t.Fatal(got)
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
