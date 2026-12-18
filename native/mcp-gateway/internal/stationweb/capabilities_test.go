//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"strings"
	"testing"
)

func TestDesktopDiagnosisGrant(t *testing.T) {
	var sent http.Header
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Clone()
		reply(w, 200, object{})
	}, nil)
	for _, scope := range []string{"device", "all", "connection"} {
		for _, role := range []string{"observer", "operator", "maintainer"} {
			sent = nil
			r := bearer(request("/api/desktop/open", `{"key":"port","serial":"ok","connection_id":"link"}`), issue(t, s, scope, role))
			r.Header.Set("X-DeckLab-Desktop-Maintainer", "1")
			if scope == "connection" || role == "observer" {
				call(t, s, r, 403)
				if sent != nil {
					t.Fatal("unauthorized grant reached the desktop worker")
				}
				continue
			}
			call(t, s, r, 200)
			if (sent.Get("X-DeckLab-Desktop-Maintainer") == "1") != (role == "maintainer") ||
				(sent.Get("X-DeckLab-Device-Maintainer") == "1") != (role == "maintainer" && scope == "device") ||
				sent.Get("X-DeckLab-Owner") != "0" {
				t.Fatal("incorrect desktop access", scope, role)
			}
		}
	}
}

func TestCapabilitiesFlashBrowserRole(t *testing.T) {
	var sent http.Header
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Clone()
		reply(w, 200, object{})
	}, nil)
	for _, role := range []string{"observer", "operator", "maintainer"} {
		token, _, e := s.cfg.Store.Invite(t.Context(), "Test", role, false, 3600)
		if e != nil {
			t.Fatal(e)
		}
		member := call(t, s, request("/share/"+token, ""), 303).Result().Cookies()[0]
		for _, tc := range []struct {
			path, body string
			allowed    bool
		}{
			{"flash-capabilities?target_id=a&serial=ok", "", true},
			{"flash-plan", `{"target_id":"a"}`, true},
			{"flash-stream", `{"target_id":"a"}`, true},
			{"flash-selection", `{"target_id":"a","action":"boot-priority"}`, true},
			{"flash-selection", `{"target_id":"a","action":"skip-verification"}`, true},
			{"task-start", `{"target_id":"a","kind":"flash"}`, true},
			{"task-start", `{"target_id":"a","kind":"ram-boot"}`, true},
			{"task-start", `{"target_id":"a","kind":"nor-backup","serial":"ok"}`, true},
			{"flash-calibrate", `{"target_id":"a"}`, false},
			{"flash-target", `{"target_id":"a","action":"eeprom-save"}`, false},
		} {
			sent = nil
			r := request("/api/"+tc.path, tc.body)
			r.AddCookie(member)
			r.Header.Set("X-DeckLab-Owner", "1")
			r.Header.Set("X-DeckLab-Collaborator", "ignored")
			r.Header.Set("X-DeckLab-Flash-Maintainer", "1")
			r.Header.Set("X-DeckLab-Flash-All", "1")
			if !tc.allowed || role != "maintainer" {
				call(t, s, r, 403)
				if sent != nil {
					t.Fatal(role, tc.path)
				}
				continue
			}
			call(t, s, r, 200)
			if sent.Get("X-DeckLab-Owner") != "0" || sent.Get("X-DeckLab-Flash-Maintainer") != "1" ||
				sent.Get("X-DeckLab-Flash-All") != "1" || !strings.Contains(sent.Get("X-DeckLab-Collaborator"), "Test") {
				t.Fatal("private attribution", tc.path)
			}
		}
	}
	for _, scope := range []string{"device", "connection", "all"} {
		for _, role := range []string{"operator", "maintainer"} {
			token := issue(t, s, scope, role)
			r := bearer(request("/api/task-start", `{"kind":"nor-backup","target_id":"a"}`), token)
			if scope == "connection" || role == "operator" {
				call(t, s, r, 403)
				continue
			}
			call(t, s, r, 200)
			if sent.Get("X-DeckLab-Collaborator") != "" || sent.Get("X-DeckLab-Flash-Maintainer") != "1" ||
				(sent.Get("X-DeckLab-Flash-All") == "1") != (scope == "all") {
				t.Fatal(scope, role)
			}
		}
	}
}
