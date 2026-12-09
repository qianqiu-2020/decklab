package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"decklab/fleet-center/internal/store"
)

func TestHTTPSBrowserSessionRefreshOriginAndRevocation(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	token, err := db.IssueProjectToken(ctx, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	const origin = "https://center.example.test"
	handler, err := New(db, Options{Port: "8900", NativeTLS: true, PublicOrigin: origin})
	if err != nil {
		t.Fatal(err)
	}
	const login = "/api/fleet/browser-session"
	const resources = "/api/fleet/resources"
	call := func(method, path, bearerToken, page, marker string, cookie *http.Cookie, expected int) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, origin+path, strings.NewReader("{}"))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Accept", "application/json, text/event-stream")
		if bearerToken != "" {
			request.Header.Set("Authorization", "Bearer "+bearerToken)
		}
		if page != "" {
			request.Header.Set("Origin", page)
		}
		if marker != "" {
			request.Header.Set(browserSessionHeader, marker)
		}
		if cookie != nil {
			request.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, request)
		if w.Code != expected {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, w.Code, expected, w.Body)
		}
		return w
	}
	reference := func(w *httptest.ResponseRecorder) string {
		t.Helper()
		var reply struct{ Session string }
		if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || len(reply.Session) != 32 {
			t.Fatalf("unexpected session response: %s (%v)", w.Body, err)
		}
		return reply.Session
	}

	call("GET", login, "", "", "", nil, 401)
	call("POST", login, token, "https://other.example.test", "", nil, 403)
	call("POST", login, token, "", "", nil, 403)
	reply := call("POST", login, token, origin, "", nil, 200)
	cookies := reply.Result().Cookies()
	if len(cookies) != 1 || !cookies[0].Secure || !cookies[0].HttpOnly || cookies[0].Domain != "" ||
		cookies[0].Path != "/" || cookies[0].SameSite != http.SameSiteStrictMode || cookies[0].Name != browserCookie {
		t.Fatalf("insecure browser cookie attributes: %v", reply.Header().Values("Set-Cookie"))
	}
	cookie := cookies[0]
	marker := reference(reply)
	if strings.Contains(reply.Body.String(), token) || strings.Contains(reply.Body.String(), cookie.Value) {
		t.Fatal("response body exposed a credential")
	}
	if restored := reference(call("GET", login, "", "", "", cookie, 200)); restored != marker {
		t.Fatal("refresh did not restore the same browser session")
	}
	call("GET", resources, "", "", "", cookie, 401)
	call("GET", resources, "", "", marker, cookie, 200)
	call("POST", "/api/fleet/allocations", "", "", marker, cookie, 403)
	call("GET", resources, cookie.Value, "", "", nil, 401)
	call("POST", "/mcp", "", origin, marker, cookie, 401)
	call("POST", "/api/fleet/sync", "", origin, marker, cookie, 401)

	next := call("POST", login, token, origin, "", cookie, 200)
	renewed := next.Result().Cookies()[0]
	nextMarker := reference(next)
	call("GET", login, "", "", "", cookie, 401)
	call("GET", resources, "", "", marker, renewed, 401)
	call("POST", login+"/logout", "", origin, marker, renewed, 401)
	loggedOut := call("POST", login+"/logout", "", origin, nextMarker, renewed, 200)
	if cleared := loggedOut.Result().Cookies(); len(cleared) != 1 || cleared[0].MaxAge != -1 {
		t.Fatal("logout did not clear the browser cookie")
	}
	call("GET", login, "", "", "", renewed, 401)

	last := call("POST", login, token, origin, "", nil, 200)
	ids, err := db.TokenIDs(ctx, "fixture")
	if err != nil || len(ids) != 1 {
		t.Fatalf("could not identify project credential: %v", err)
	}
	if err := db.RevokeToken(ctx, "fixture", ids[0]); err != nil {
		t.Fatal(err)
	}
	call("GET", resources, "", "", reference(last), last.Result().Cookies()[0], 401)
}
