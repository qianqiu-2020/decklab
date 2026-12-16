//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestLocalPCScriptRoute(t *testing.T) {
	for _, path := range []string{"/api/team-pc-script", "/api/team-pc-worker"} {
		t.Run(path, func(t *testing.T) { testLocalPCRoute(t, path) })
	}
}

func testLocalPCRoute(t *testing.T, path string) {
	script := path == "/api/team-pc-script"
	count := 0
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		count++
		var d object
		if err := json.NewDecoder(r.Body).Decode(&d); err != nil || !strings.HasPrefix(str(d, "actor"), "shared-agent/") ||
			r.Header.Get("X-DeckLab-Actor") != d["actor"] || r.Header.Get("X-DeckLab-Grant-Generation") == "" {
			t.Error("lost worker attribution or board identity")
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		if script {
			if d["key"] != "port" || d["serial"] != "ok" || d["connection_id"] != "link" {
				t.Error("lost board identity")
			}
			w.Write([]byte(`{"ok":true,"script":"fixture"}`))
		} else {
			if d["node_id"] != "pc-example" || d["capability"] != "pc-shell-compat-v1" || d["devices"] == nil {
				t.Error("lost worker report")
			}
			w.Write([]byte(`{"ok":true}`))
		}
	}, nil)
	body := `{"key":"port","serial":"ok","connection_id":"link","actor":"web"}`
	if !script {
		body = `{"node_id":"pc-example","capability":"pc-shell-compat-v1","devices":[],"actor":"web"}`
	}
	token := issue(t, s, "all", "maintainer")
	for _, denied := range []string{issue(t, s, "all", "operator"), issue(t, s, "device", "maintainer"), issue(t, s, "connection", "operator")} {
		call(t, s, bearer(request(path, body), denied), 403)
	}
	for _, change := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("X-Forwarded-For", "192.0.2.1") },
		func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.RemoteAddr = "192.0.2.1:1000" },
	} {
		r := bearer(request(path, body), token)
		change(r)
		call(t, s, r, 403)
	}
	if _, problem := s.plan(request(path, body), principal{owner: true}, object{}); problem == nil {
		t.Fatal("owner cannot redeem a script directly")
	}
	w := call(t, s, bearer(request(path, body), token), 200)
	out := output(t, w)
	if count != 1 || out["ok"] != true || script != (out["script"] == "fixture") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("unexpected local worker response")
	}
}
