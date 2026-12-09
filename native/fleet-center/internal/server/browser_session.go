package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"

	"decklab/fleet-center/internal/store"
)

const browserCookie = "__Host-decklab-center"
const browserSessionHeader = "X-DeckLab-Center-Session"

func browserCookieValue(r *http.Request) string {
	cookie, err := r.Cookie(browserCookie)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func browserSessionReference(session string) string {
	digest := sha256.Sum256([]byte(session))
	return hex.EncodeToString(digest[:16])
}

func sameBrowserSession(r *http.Request, session string) bool {
	values := r.Header.Values(browserSessionHeader)
	return session != "" && len(values) == 1 &&
		subtle.ConstantTimeCompare([]byte(values[0]), []byte(browserSessionReference(session))) == 1
}

func (s *Server) browserAllowed(w http.ResponseWriter, r *http.Request) bool {
	if r.TLS == nil {
		s.respond(w, nil, &store.Error{Status: 403, Code: "browser-session-requires-https"})
		return false
	}
	// requestOrigin already checked any Origin against the configured host.
	if r.Method != http.MethodGet && len(r.Header.Values("Origin")) != 1 {
		s.respond(w, nil, &store.Error{Status: 403, Code: "invalid-origin"})
		return false
	}
	return true
}

func browserSessionCookie(session string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: browserCookie, Value: session, Path: "/", Secure: true,
		HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: maxAge}
}

func (s *Server) browserSession(w http.ResponseWriter, r *http.Request) {
	if !s.browserAllowed(w, r) {
		return
	}
	session := browserCookieValue(r)
	_, err := s.store.Project(store.WithBrowserSession(r.Context(), session), "")
	s.respond(w, envelope{"session": browserSessionReference(session)}, err)
}

func (s *Server) startBrowserSession(w http.ResponseWriter, r *http.Request) {
	if !s.browserAllowed(w, r) {
		return
	}
	token, err := bearer(r)
	if err != nil {
		s.respond(w, nil, err)
		return
	}
	if _, err := decode[struct{}](w, r, 1024); err != nil {
		s.respond(w, nil, err)
		return
	}
	session, err := s.store.CreateBrowserSession(r.Context(), token, browserCookieValue(r))
	if err == nil {
		http.SetCookie(w, browserSessionCookie(session, int(store.BrowserSessionLifetime.Seconds())))
	}
	s.respond(w, envelope{"session": browserSessionReference(session)}, err)
}

func (s *Server) endBrowserSession(w http.ResponseWriter, r *http.Request) {
	if !s.browserAllowed(w, r) {
		return
	}
	session := browserCookieValue(r)
	if !sameBrowserSession(r, session) {
		s.respond(w, nil, &store.Error{Status: 401, Code: "browser-session-changed"})
		return
	}
	err := s.store.EndBrowserSession(r.Context(), session)
	if err == nil {
		http.SetCookie(w, browserSessionCookie("", -1))
	}
	s.respond(w, envelope{"ok": true}, err)
}

// Only browser-facing project routes accept this cookie. A stale browser tab
// must not submit an operation under a different project's replacement login.
func (s *Server) projectRequest(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		session := browserCookieValue(r)
		if len(r.Header.Values("Authorization")) > 0 || session == "" {
			next(w, r)
			return
		}
		if !s.browserAllowed(w, r) {
			return
		}
		if !sameBrowserSession(r, session) {
			s.respond(w, nil, &store.Error{Status: 401, Code: "browser-session-changed"})
			return
		}
		next(w, r.WithContext(store.WithBrowserSession(r.Context(), session)))
	}
}

func requestCredential(r *http.Request) (string, error) {
	if store.BrowserSession(r.Context()) != "" {
		return "", nil
	}
	return bearer(r)
}
