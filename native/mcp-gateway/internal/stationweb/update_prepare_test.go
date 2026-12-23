//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationupdate"
)

func TestUpdatePrepareScopeAndPayload(t *testing.T) {
	s := fixture(t, nil, func(c *Config) {
		c.Updates = &stationupdate.Service{Platform: "linux"}
		c.ServiceTokens = map[string]string{"worker": "test-only-worker"}
	})
	post := func(path, data, token string) *http.Request {
		r := bearer(request("/api/"+path, data), token)
		r.Header.Set("Origin", "http://127.0.0.1:8898")
		return r
	}
	const payload = `{"prepare_version":"1.2.3"}`
	call(t, s, post("update-install", payload, "test-only-worker"), 403)
	for _, path := range []string{"components/desktop/install", "components/titanx/install"} {
		call(t, s, post(path, payload, s.admin()), 400)
	}
	for _, data := range []string{`{"prepare_version":"latest"}`, `{"version":"1.2.3","prepare_version":"1.2.3"}`, `{"version":"1.2.3","prepare":true}`} {
		call(t, s, post("update-install", data, s.admin()), 400)
	}
	for _, mode := range []string{"no-origin", "forwarded", "remote", "unavailable"} {
		r := post("update-install", payload, s.admin())
		switch mode {
		case "no-origin":
			r.Header.Del("Origin")
		case "forwarded":
			r.Header.Set("X-Forwarded-For", "192.0.2.10")
		case "remote":
			r.RemoteAddr = "192.0.2.10:10000"
		}
		call(t, s, r, 403)
	}
}

func TestUpdateUnknownReceiptAndLegacyWindows(t *testing.T) {
	w := httptest.NewRecorder()
	updateSubmissionError(w, stationupdate.ErrUnconfirmed)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatal("unknown outcome must trigger receipt reconciliation")
	}
	s := &Server{cfg: Config{Updates: &stationupdate.Service{Platform: "windows"}, Settings: &stationsettings.Service{Combined: true}}}
	if s.coordinatedUpdate() {
		t.Fatal("legacy Windows launcher has no stop lease")
	}
	s.cfg.Settings.Combined = false
	if !s.coordinatedUpdate() {
		t.Fatal("supervised Windows launcher was disabled")
	}
}

func TestUpdateReadyRequiresPositiveReadOnlyPreview(t *testing.T) {
	const id = "0123456789abcdef01234567"
	for _, tc := range []struct {
		status int
		data   object
		ready  bool
		task   string
	}{
		{200, object{"ok": true, "update_ready": true}, true, ""},
		{200, object{"ok": false, "update_ready": true}, false, ""},
		{200, object{"revision": "old"}, false, ""},
		{503, object{"update_ready": true}, false, ""},
		{423, object{"blocker": "board-holds", "blocking_task_id": id, "error": "private"}, false, id},
		{423, object{"blocker": "board-holds", "blocking_task_id": "invalid"}, false, ""},
		{423, object{"blocker": "terminal-session", "blocking_task_id": id}, false, ""},
	} {
		s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "GET" || r.URL.RequestURI() != "/api/settings-health?check_update=1" || r.Header.Get("X-DeckLab-Owner") != "1" {
				t.Fatal("unexpected preflight", r.URL)
			}
			reply(w, tc.status, tc.data)
		}, nil)
		w := httptest.NewRecorder()
		if s.updateReady(w, request("/api/update-install", "")) != tc.ready {
			t.Fatal("incorrect preview", tc)
		}
		if !tc.ready {
			m := output(t, w)
			if w.Code != 423 || str(m, "blocking_task_id") != tc.task || m["error"] == "private" {
				t.Fatal(tc, m)
			}
		}
	}
}
