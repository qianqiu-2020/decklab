//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"testing"
)

func TestCaseLibraryManagersAndBoardBoundary(t *testing.T) {
	calls := 0
	var want string
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("X-DeckLab-Owner") != "0" || r.Header.Get("X-DeckLab-Case-Maintainer") != want {
			t.Errorf("wrong scope: %s %q", r.URL.Path, r.Header.Get("X-DeckLab-Case-Maintainer"))
		}
		if want == `{"serial":""}` && r.Header.Get("X-DeckLab-Collaborator") == "" {
			t.Error("missing collaborator")
		}
		if want == `{"serial":"ok"}` && (r.Header.Get("X-DeckLab-Device-Maintainer") != "1" || r.Header.Get("X-DeckLab-Grant-Generation") == "") {
			t.Error("missing board scope")
		}
		if want == "" && r.Header.Get("X-DeckLab-Maintainer-Scope") != "all" {
			t.Error("missing all scope")
		}
		reply(w, 200, object{"ok": true})
	}, nil)
	const team = "/api/team-test-cases"
	const local = "/api/board-test-cases"
	const intro = team + "?view=authoring&action=options"
	const body = `{"action":"create","name":"example"}`
	member := func(role string) func(*http.Request) {
		token, _, e := s.cfg.Store.Invite(t.Context(), role, role, false, 3600)
		if e != nil {
			t.Fatal(e)
		}
		return func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "decklab_share", Value: token}) }
	}
	grant := func(scope, role string) func(*http.Request) {
		token := issue(t, s, scope, role)
		return func(r *http.Request) { bearer(r, token) }
	}
	board := grant("device", "maintainer")
	for _, tc := range []struct {
		name, scope string
		auth        func(*http.Request)
	}{
		{"named", `{"serial":""}`, member("maintainer")},
		{"board", `{"serial":"ok"}`, board},
		{"all", "", grant("all", "maintainer")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want = tc.scope
			for _, item := range [][2]string{{intro, ""}, {team + "?view=groups", ""}, {team, body}, {local, ""}, {local, `{"name":"demo","script":"true"}`}} {
				r := request(item[0], item[1])
				tc.auth(r)
				r.Header.Set("X-DeckLab-Case-Maintainer", `{"serial":"other"}`)
				call(t, s, r, 200)
			}
		})
	}
	want = `{"serial":"ok"}`
	post := func(sn string) *http.Request {
		r := request(team, `{"action":"submit_script","board_sn":"`+sn+`"}`)
		board(r)
		return r
	}
	call(t, s, post("ok"), 200)
	count := calls
	for _, sn := range []string{"", "other"} {
		call(t, s, post(sn), 403)
	}
	r := post("ok")
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	call(t, s, r, 403)
	for _, auth := range []func(*http.Request){member("operator"), grant("connection", "maintainer"), grant("device", "operator")} {
		for _, item := range [][2]string{{intro, ""}, {team, body}, {local, body}} {
			r := request(item[0], item[1])
			auth(r)
			r.Header.Set("X-DeckLab-Case-Maintainer", `{"serial":"ok"}`)
			call(t, s, r, 403)
		}
	}
	if calls != count || count != 16 {
		t.Fatalf("unexpected requests: %d then %d", count, calls)
	}
}
