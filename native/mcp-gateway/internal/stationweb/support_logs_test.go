//go:build decklab_registry_slice

package stationweb

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	logTaskID    = "1234567890abcdef12345678"
	logHandle    = "aaaaaaaaaaaaaaaaaaaaaaaa"
	shareBoth    = `{"action":"share","logs":{"task_id":"` + logTaskID + `","serial":"DEMO"}}`
	shareFlash   = `{"action":"share","logs":{"task_id":"` + logTaskID + `"}}`
	shareArchive = `{"action":"share","logs":{"file":"serial-20260105.log","connection_id":"bbbbbbbbbbbbbbbbbbbbbbbb"}}`
)

func logRequest(token, kind, cursor string) *http.Request {
	r := supportRemote(token)
	r.Header.Set(supportLogHeader, kind)
	r.Header.Set(supportAfterHeader, cursor)
	return r
}

func shareToken(t *testing.T, state object) string {
	t.Helper()
	u, err := url.Parse(str(state, "link"))
	if err != nil || u.Fragment == "" || u.Path != "/support" || u.RawQuery != "" {
		t.Fatal("no private fragment")
	}
	return u.Fragment
}

func supportLogFixture(t *testing.T, intercept func(http.ResponseWriter, *http.Request) bool) (*Server, func(string) *http.Request, *atomic.Int32) {
	s, owner, _ := supportFixture(t)
	old := s.cfg.Backend.transport
	var calls atomic.Int32
	s.cfg.Backend.transport = backendFn(func(r *http.Request) (*http.Response, error) {
		if !one(r.URL.Path, "/api/flash-events", "/api/support-serial") {
			return old.RoundTrip(r)
		}
		calls.Add(1)
		if r.Method != "GET" || r.Header.Get("X-DeckLab-Actor") != "web" ||
			r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" ||
			(r.URL.Path == "/api/support-serial") != (r.Header.Get("X-DeckLab-Owner") == "1") {
			t.Error("unexpected collector scope")
		}
		w := httptest.NewRecorder()
		if intercept != nil && intercept(w, r) {
			return w.Result(), nil
		}
		switch r.URL.RequestURI() {
		case "/api/flash-events?after=0&id=" + logTaskID + "&include_task=1":
			reply(w, 200, object{"task_id": logTaskID, "state": "failed", "gap": true, "next_cursor": 5, "has_more": true,
				"events": []object{{"cursor": 5, "event": "command", "command": "getvar:version-IC", "reply": "token=PRIVATE", "received_ms": 1736103600123,
					"executor_sha256": strings.Repeat("ac", 32), "unfiltered": "PRIVATE", "selector": object{"port_path": []any{2, 4}, "args": "PRIVATE"}}},
				"details": object{"source_url": "PRIVATE", "error_code": "image-invalid", "component_results": object{"nor": object{"write_result": "completed", "credentials": "PRIVATE"}}}})
		case "/api/flash-events?after=5&id=" + logTaskID + "&include_task=1":
			reply(w, 200, object{"task_id": logTaskID, "state": "failed", "error": "fixture", "gap": false, "next_cursor": 6, "has_more": false,
				"events": []object{{"cursor": 6, "event": "executor-error", "diagnostic_id": "012345abcdef", "code": "image-invalid", "boundary": "checking-layout"}}})
		case "/api/support-serial?serial=DEMO&task=" + logTaskID, "/api/support-serial?connection_id=bbbbbbbbbbbbbbbbbbbbbbbb&file=serial-20260105.log":
			reply(w, 200, object{"handle": logHandle, "path": "PRIVATE"})
		case "/api/support-serial?after=0&handle=" + logHandle:
			reply(w, 200, object{"data": "first\n", "more": true, "next": 6, "extra": "PRIVATE"})
		case "/api/support-serial?after=6&handle=" + logHandle:
			reply(w, 200, object{"data": "last\n", "more": false, "next": 11})
		default:
			t.Errorf("unexpected log selector %v", r.URL)
			reply(w, 500, object{})
		}
		return w.Result(), nil
	})
	return s, owner, &calls
}

func TestSupportLogProjectionAndRevocation(t *testing.T) {
	s, owner, calls := supportLogFixture(t, nil)
	first := output(t, call(t, s, owner(shareBoth), 200))
	token := shareToken(t, first)
	if calls.Load() != 2 || first["logs"].(object)["task_id"] != logTaskID {
		t.Fatal("missing verification")
	}
	for _, body := range []string{shareBoth, `{"action":"share","id":"` + str(first, "id") + `"}`} {
		again := output(t, call(t, s, owner(body), 200))
		if again["link"] != first["link"] || again["expires"] != first["expires"] {
			t.Fatal("link rotated on retry")
		}
	}
	for _, body := range []string{startSupport, shareFlash, shareArchive, `{"action":"share","id":"obsolete"}`} {
		call(t, s, owner(body), 409)
	}
	if calls.Load() != 2 {
		t.Fatal("scope changed")
	}
	for _, req := range []*http.Request{owner(""), supportRemote(token)} {
		resp := call(t, s, req, 200)
		if strings.Contains(resp.Body.String(), token) || strings.Contains(resp.Body.String(), logHandle) ||
			strings.Contains(resp.Body.String(), "PRIVATE") || strings.Contains(resp.Body.String(), "getvar:") {
			t.Fatal("leaked log into summary")
		}
		if _, ok := output(t, resp)["report"].(object)["logs"]; ok {
			t.Fatal("logs in clipboard report")
		}
	}
	for _, tc := range []struct {
		kind, after, want string
		more              bool
	}{
		{"flash", "0", "getvar:version-IC", true}, {"flash", "5", "checking-layout", false},
		{"serial", "0", "first", true}, {"serial", "6", "last", false},
	} {
		w := call(t, s, logRequest(token, tc.kind, tc.after), 200)
		page := output(t, w)
		raw := w.Body.String()
		if !strings.Contains(raw, tc.want) || page["kind"] != tc.kind || page["more"] != tc.more ||
			strings.Contains(raw, "PRIVATE") || strings.Contains(raw, logHandle) || strings.Contains(raw, token) ||
			!strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("wrong log projection", raw, w.Header())
		}
		if tc.kind == "flash" && tc.after == "0" {
			local := time.UnixMilli(1736103600123).Format(time.DateTime + ".000 -07:00")
			if !strings.Contains(raw, local) || !strings.Contains(raw, "1736103600123") ||
				page["gap"] != true || !strings.Contains(raw, strings.Repeat("ac", 32)) || !strings.Contains(raw, "completed") {
				t.Fatal("missing original time, station time, gap, checksums, or media results")
			}
		}
	}
	stop := `{"action":"stop","id":"` + str(first, "id") + `"}`
	call(t, s, owner(stop), 200)
	call(t, s, logRequest(token, "serial", "6"), 403)
	archive := output(t, call(t, s, owner(shareArchive), 200))
	call(t, s, logRequest(shareToken(t, archive), "flash", "0"), 403)
	call(t, s, logRequest(shareToken(t, archive), "serial", "0"), 200)
	call(t, s, owner(stop), 409)
	call(t, s, logRequest(token, "flash", "0"), 403)
}

func TestSupportLogsFailClosed(t *testing.T) {
	s, owner, calls := supportLogFixture(t, nil)
	for _, invalid := range []string{`null`, `{}`, `{"task_id":"bad"}`, `{"serial":"DEMO"}`, `{"file":"serial-20260101.log"}`,
		`{"serial":"DEMO","file":"ssh-20260105.log"}`, `{"serial":"DEMO","file":"../serial-20260105.log"}`,
		`{"serial":"DEMO","file":"serial-20260105.log","extra":"x"}`, `{"serial":"DEMO","connection_id":"` + logTaskID + `","file":"serial-20260105.log"}`} {
		call(t, s, owner(`{"action":"share","logs":`+invalid+`}`), 400)
	}
	blocked := owner("")
	blocked.URL.Path = "/api/support-serial"
	call(t, s, blocked, 404)
	summary := output(t, call(t, s, owner(startSupport), 200))
	call(t, s, owner(shareBoth), 409)
	call(t, s, logRequest(shareToken(t, summary), "flash", "0"), 403)
	call(t, s, logRequest(shareToken(t, summary), "serial", "0"), 403)
	if calls.Load() != 0 {
		t.Fatal("reached collector without grant")
	}
	call(t, s, owner(`{"action":"stop","id":"`+str(summary, "id")+`"}`), 200)
	token := shareToken(t, output(t, call(t, s, owner(shareFlash), 200)))
	for _, modify := range []func(*http.Request){
		func(r *http.Request) { r.URL.RawQuery = "file=another.log" },
		func(r *http.Request) { r.Header.Add(supportAfterHeader, "1") },
		func(r *http.Request) { r.Header.Add(supportLogHeader, "serial") },
		func(r *http.Request) { r.Header.Del(supportAfterHeader) },
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.example.test") },
		func(r *http.Request) { r.Method = "POST" },
	} {
		r := logRequest(token, "flash", "0")
		modify(r)
		call(t, s, r, 403)
	}
	for _, after := range []string{"-1", "+1", "01", "9007199254740992", ""} {
		call(t, s, logRequest(token, "flash", after), 403)
	}
	for _, kind := range []string{"serial", "ssh", "adb", "task", ""} {
		call(t, s, logRequest(token, kind, "0"), 403)
	}
	if calls.Load() != 1 {
		t.Fatal("invalid request forwarded")
	}
}

func TestSupportLogNoFallbackOrLateDisclosure(t *testing.T) {
	for _, status := range []int{200, 404, 503} {
		s, owner, _ := supportLogFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/api/support-serial" {
				return false
			}
			reply(w, status, object{"error": "PRIVATE"})
			return true
		})
		want := status
		if want == 200 {
			want = 503
		}
		if w := call(t, s, owner(shareBoth), want); strings.Contains(w.Body.String(), "PRIVATE") || s.support.active != nil || s.support.pending != nil {
			t.Fatal("silent downgrade or private response")
		}
	}
	var stop func()
	s, owner, _ := supportLogFixture(t, func(w http.ResponseWriter, r *http.Request) bool {
		if stop != nil {
			stop()
		}
		return false
	})
	state := output(t, call(t, s, owner(shareBoth), 200))
	stop = func() { call(t, s, owner(`{"action":"stop","id":"`+str(state, "id")+`"}`), 200) }
	if w := call(t, s, logRequest(shareToken(t, state), "flash", "5"), 403); strings.Contains(w.Body.String(), "checking-layout") {
		t.Fatal("log delivered after stop")
	}
	stop = func() { s.support.logout(owner("").Cookies()[0].Value) }
	call(t, s, owner(shareArchive), 409)
	if s.support.active != nil || s.support.pending != nil {
		t.Fatal("share activated after logout")
	}
}
