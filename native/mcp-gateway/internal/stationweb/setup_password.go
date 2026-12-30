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

	"decklab/mcp-gateway/internal/stationaccess"
)

// Only the original setup form can opt into a single fill. Keep its sealed
// input in the initiating browser and the one-use key in this process.
// Never read a stored administrator password to populate a browser form.
const (
	setupPasswordCookie = "decklab_setup_fill"
	setupPasswordTTL    = stationaccess.AdminSessionSeconds * time.Second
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
	// Keep the setup page local until the user chooses to switch, even
	// when they declined autofill. In that case there is no key or cookie.
	var sealed string
	if password != "" {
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
		sealed = base64.StdEncoding.EncodeToString(box.Seal(nil, nil, []byte(password), nil))
		f.proof = sha256.Sum256([]byte(sealed))
	}
	a.mu.Lock()
	if a.first != nil {
		a.forgetLocked()
	}
	a.first = f
	a.mu.Unlock()
	time.AfterFunc(setupPasswordTTL, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.first == f {
			a.forgetLocked()
		}
	})
	if sealed != "" {
		setSetupPasswordCookie(w, sealed, int(setupPasswordTTL/time.Second))
	}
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

// The local session can wait for DNS and retry a lost ticket. Neither
// polling nor issuing a ticket consumes the first-login input.
func (a *setupSessions) waiting(token string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.first
	return f != nil && !f.ready && f.session == sha256.Sum256([]byte(token)) && time.Now().Before(f.until)
}

// Only the first accepted top-level POST may claim the fill. The HTTPS
// page must also prove possession of the original Strict session cookie.
func (a *setupSessions) challenge(x setupSession) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	f := a.first
	if f == nil || f.ready || f.origin != x.source || f.session != sha256.Sum256([]byte(x.token)) {
		return ""
	}
	if x.sealed == "" || f.proof != sha256.Sum256([]byte(x.sealed)) || !setupPasswordDomain(x.target) ||
		!time.Now().Before(f.until) || !time.Now().Before(x.until) {
		a.forgetLocked()
		return ""
	}
	f.origin = x.target
	if x.until.Before(f.until) {
		f.until = x.until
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
