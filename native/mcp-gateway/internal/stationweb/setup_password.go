//go:build decklab_registry_slice

package stationweb

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Only the original setup form can opt into a single fill. Keep its sealed
// input in the initiating browser and the short-lived key in this process.
// Never read a stored administrator password to populate a browser form.
const (
	setupPasswordCookie = "decklab_setup_fill"
	setupPasswordTTL    = 5 * time.Minute
)

type setupPassword struct {
	session, proof [32]byte
	origin         string
	ready          bool
	until          time.Time
	key            [32]byte
}

func setupPasswordDomain(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" {
		return false
	}
	host := u.Hostname()
	return host != "" && net.ParseIP(host) == nil && host != "localhost" && !strings.HasSuffix(host, ".localhost")
}

func setSetupPasswordCookie(w http.ResponseWriter, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: setupPasswordCookie, Value: value, Path: "/setup/https",
		MaxAge: seconds, SameSite: http.SameSiteStrictMode, HttpOnly: true})
}

func (a *setupSessions) remember(w http.ResponseWriter, source, token, password string) {
	f := &setupPassword{session: sha256.Sum256([]byte(token)), origin: source, until: time.Now().Add(setupPasswordTTL)}
	rand.Read(f.key[:])
	block, err := aes.NewCipher(f.key[:])
	if err != nil {
		return
	}
	// The first 12 bytes are the nonce, followed by ciphertext and tag.
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return
	}
	sealed := base64.StdEncoding.EncodeToString(box.Seal(nil, nil, []byte(password), nil))
	f.proof = sha256.Sum256([]byte(sealed))
	a.mu.Lock()
	a.first = f
	a.mu.Unlock()
	time.AfterFunc(setupPasswordTTL, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.first == f {
			a.forgetLocked()
		}
	})
	setSetupPasswordCookie(w, sealed, int(setupPasswordTTL/time.Second))
}

func (a *setupSessions) forgetLocked() {
	clear(a.first.key[:])
	a.first = nil
}

func (a *setupSessions) forget(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.first != nil && a.first.session == sha256.Sum256([]byte(token)) {
		a.forgetLocked()
	}
}

// Bind to exactly one ticket. A lost switch may still continue the session,
// but a reissued ticket, IP fallback or a later login cannot repeat the fill.
func (a *setupSessions) bindLocked(x *setupSession, sealed string, ticket [32]byte) {
	f := a.first
	if f == nil || f.origin != x.source || f.session != sha256.Sum256([]byte(x.token)) {
		return
	}
	if !time.Now().Before(f.until) || !setupPasswordDomain(x.target) || sealed == "" || f.proof != sha256.Sum256([]byte(sealed)) {
		a.forgetLocked()
		return
	}
	f.origin, f.proof = x.target, ticket
	if x.until.Before(f.until) {
		f.until = x.until
	}
	x.sealed = sealed
}

// After the top-level POST, only the HTTPS document has the fresh challenge.
// It also needs the Strict session cookie, which is unavailable on the
// original cross-site navigation. Do not put the key in the landing HTML.
func (a *setupSessions) challenge(x setupSession, ticket string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.first
	if x.sealed == "" || f == nil || f.origin != x.target || !time.Now().Before(f.until) ||
		f.session != sha256.Sum256([]byte(x.token)) || f.proof != sha256.Sum256([]byte(ticket)) {
		return ""
	}
	var nonce [32]byte
	rand.Read(nonce[:])
	value := base64.RawURLEncoding.EncodeToString(nonce[:])
	f.proof = sha256.Sum256([]byte(value))
	f.ready = true
	return value
}

func (a *setupSessions) unlock(origin, token, challenge string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.first
	if f == nil || !f.ready || !setupPasswordDomain(origin) || f.origin != origin || !time.Now().Before(f.until) ||
		f.session != sha256.Sum256([]byte(token)) || f.proof != sha256.Sum256([]byte(challenge)) {
		return ""
	}
	value := base64.StdEncoding.EncodeToString(f.key[:])
	a.forgetLocked()
	return value
}
