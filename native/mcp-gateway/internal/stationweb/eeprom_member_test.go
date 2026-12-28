//go:build decklab_registry_slice

package stationweb

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

type memberEEPROMBody struct {
	io.Reader
	beforeRead func()
}

func (b *memberEEPROMBody) Read(p []byte) (int, error) {
	if b.beforeRead != nil {
		b.beforeRead()
		b.beforeRead = nil
	}
	return b.Reader.Read(p)
}

func TestEEPROMMemberDowngradedDuringRequest(t *testing.T) {
	s := fixture(t, nil, nil)
	token, m, err := s.cfg.Store.Invite(t.Context(), "Demo", "maintainer", false, 3600)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"action":"eeprom-read","target_id":"usb"}`
	r := request("/api/flash-target", body)
	r.AddCookie(call(t, s, request("/share/"+token, ""), 303).Result().Cookies()[0])
	r.Body = io.NopCloser(&memberEEPROMBody{strings.NewReader(body), func() {
		m.Role = "operator"
		if ok, err := s.cfg.Store.Change(t.Context(), m, false); err != nil || !ok {
			t.Fatal(err)
		}
	}})
	call(t, s, r, 401)
}

func TestEEPROMMemberPolicy(t *testing.T) {
	const route = "/api/flash-target"
	const read = `{"action":"eeprom-read","actor":"forged","target_id":"usb","target_generation":"generation"}`
	var calls int
	var sent http.Header
	var payload object
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		sent = r.Header.Clone()
		payload = nil
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Fatal(err)
		}
		reply(w, 202, object{})
	}, nil)
	token, member, err := s.cfg.Store.Invite(t.Context(), "Demo", "maintainer", false, 3600)
	if err != nil {
		t.Fatal(err)
	}
	cookie := call(t, s, request("/share/"+token, ""), 303).Result().Cookies()[0]
	asMember := func(body string) *http.Request {
		r := request(route, body)
		r.AddCookie(cookie)
		r.Header.Set("X-DeckLab-Owner", "1")
		r.Header.Set("X-DeckLab-Flash-Maintainer", "1")
		r.Header.Set("X-DeckLab-Flash-All", "1")
		r.Header.Set("X-DeckLab-Collaborator", "ignored")
		return r
	}
	call(t, s, asMember(read), 202)
	if payload["actor"] != "web" || payload["serial"] != nil || sent.Get("X-DeckLab-Owner") != "0" ||
		sent.Get("X-DeckLab-Flash-All") != "1" || sent.Get("X-DeckLab-Flash-Maintainer") != "1" ||
		sent.Get("X-DeckLab-Collaborator") != headerJSON(object{"id": member.ID, "name": member.Name}) {
		t.Fatal("missing trusted attribution")
	}
	for _, body := range []string{`{"action":"eeprom-save"}`, `{"action":"eeprom-read","expected_serial":"BOARD-1"}`, `{"action":"eeprom-read","serial":"BOARD-1"}`} {
		call(t, s, asMember(body), 403)
	}
	cross := asMember(read)
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	call(t, s, cross, 403)
	call(t, s, bearer(request(route, read), newShare(s.admin(), 600)), 403)
	for _, role := range []string{"operator", "observer"} {
		member.Role = role
		if ok, err := s.cfg.Store.Change(t.Context(), member, false); !ok || err != nil {
			t.Fatal("downgrade", err)
		}
		call(t, s, asMember(read), 403)
	}
	member.Role = "maintainer"
	if ok, err := s.cfg.Store.Change(t.Context(), member, false); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := s.cfg.Store.Change(t.Context(), member, true); !ok || err != nil {
		t.Fatal(err)
	}
	call(t, s, asMember(read), 401)
	for _, denied := range []string{issue(t, s, "connection", "maintainer"), issue(t, s, "all", "operator")} {
		call(t, s, bearer(request(route, read), denied), 403)
	}
	if calls != 1 {
		t.Fatal("forbidden request reached the collector")
	}
	device := issue(t, s, "device", "maintainer")
	call(t, s, bearer(request(route, `{"action":"eeprom-save","target_id":"usb"}`), device), 403)
	call(t, s, bearer(request(route, read), device), 202)
	if calls != 2 || payload["serial"] != "ok" || payload["actor"] == "web" || sent.Get("X-DeckLab-Collaborator") != "" {
		t.Fatal("device grant lost its original scope")
	}
	all := issue(t, s, "all", "maintainer")
	call(t, s, bearer(request(route, `{"action":"eeprom-read","serial":"ok"}`), all), 202)
	if calls != 3 || payload["serial"] != "ok" || sent.Get("X-DeckLab-Maintainer-Scope") != "all" || sent.Get("X-DeckLab-Device-Maintainer") != "" {
		t.Fatal("station-wide read lost the explicit serial constraint")
	}
	call(t, s, bearer(request(route, read), all), 202)
	if calls != 4 || payload["serial"] != nil || payload["actor"] != sent.Get("X-DeckLab-Actor") ||
		sent.Get("X-DeckLab-Actor") == "web" || sent.Get("X-DeckLab-Maintainer-Scope") != "all" ||
		sent.Get("X-DeckLab-Flash-All") != "1" || sent.Get("X-DeckLab-Owner") == "1" {
		t.Fatal("unbound read must retain the all-device maintainer identity")
	}
	for _, bad := range []string{
		`{"action":"eeprom-save","serial":"ok"}`, `{"action":"eeprom-save"}`,
		`{"action":"eeprom-read","expected_serial":"ok"}`, `{"action":"eeprom-read","serial":""}`,
		`{"action":"eeprom-read","target_id":"usb"}`, `{"action":"eeprom-read","target_id":"usb","target_generation":"generation","execution_lease":{}}`,
	} {
		call(t, s, bearer(request(route, bad), all), 403)
	}
}
