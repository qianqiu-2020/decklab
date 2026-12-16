//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestSSHKeySetupRequiresStationOwner(t *testing.T) {
	var admissions int
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		var data object
		if r.URL.Path != "/api/task-start" || r.Header.Get("X-DeckLab-Owner") != "1" ||
			json.NewDecoder(r.Body).Decode(&data) != nil || data["kind"] != "ssh-enable" ||
			data["ssh_key_action"] != "install" || data["ssh_user"] != "lab" || data["ssh_key_fingerprint"] != "" {
			t.Error("incorrect key enrollment request")
		}
		admissions++
		reply(w, 202, object{"ok": true})
	}, nil)
	invoke := func(token string, status int) {
		r := bearer(request("/api/task-start", `{"kind":"ssh-enable","actor":"web","key":"port","serial":"ok","connection_id":"link","request_id":"key-setup-1","ssh_key_action":"install","ssh_user":"lab","ssh_key_fingerprint":""}`), token)
		r.Header.Set("X-DeckLab-Owner", "1")
		call(t, s, r, status)
	}
	invoke("test password only", 202)
	for _, scope := range []string{"connection", "device", "all"} {
		invoke(issue(t, s, scope, "operator"), 403)
		if scope != "connection" {
			invoke(issue(t, s, scope, "maintainer"), 403)
		}
	}
	if admissions != 1 {
		t.Fatal("unexpected number of key setup requests", admissions)
	}
}

func TestSSHConnectUsesAuthenticatedOwnerOnly(t *testing.T) {
	var observed []string
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ssh-connect" {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
		observed = append(observed, r.Header.Get("X-DeckLab-Owner"))
		reply(w, 200, object{"sid": "ssh-fixture"})
	}, nil)
	invoke := func(token, forged string, status int) {
		r := bearer(request("/api/ssh-connect", `{"key":"port","serial":"ok","connection_id":"link","client_id":"tab"}`), token)
		r.Header.Set("X-DeckLab-Owner", forged)
		r.Header.Set("X-Seriald-Owner", forged)
		r.Header.Set("X-DeckLab-Actor", "web")
		call(t, s, r, status)
	}
	invoke("test password only", "0", 200)
	for _, role := range []string{"operator", "maintainer"} {
		invoke(issue(t, s, "device", role), "1", 200)
	}
	invoke(issue(t, s, "connection", "operator"), "1", 403)
	if len(observed) != 3 || observed[0] != "1" || observed[1] != "0" || observed[2] != "0" {
		t.Fatal(observed)
	}
}
