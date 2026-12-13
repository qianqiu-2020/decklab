//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"testing"
)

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
