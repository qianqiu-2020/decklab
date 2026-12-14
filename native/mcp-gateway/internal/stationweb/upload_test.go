//go:build decklab_registry_slice

package stationweb

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestUploadTicketRestrictedToOneUpload(t *testing.T) {
	s := Server{password: "example", marker: "test"}
	secret := strings.Repeat("a1", 32)
	digest := sha256.Sum256([]byte(secret))
	ticket := &uploadTicket{id: strings.Repeat("b", 24), digest: digest[:],
		expires: time.Now().Unix() + 300, ownerProof: sign(s.marker, s.password)}
	prefix := s.uploads.issue(ticket)
	request := func() *http.Request {
		r := httptest.NewRequest("POST", "https://example.test/api/artifact-append", nil)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+prefix+secret)
		return r
	}
	r := request()
	p := s.resolve(r)
	if !p.owner || p.upload != ticket || !s.current(r, p) {
		t.Fatal("valid upload ticket rejected")
	}
	for name, change := range map[string]func(*http.Request){
		"no TLS":           func(r *http.Request) { r.TLS = nil; r.URL.Scheme = "http" },
		"query":            func(r *http.Request) { r.URL.RawQuery = "id=" + ticket.id },
		"cookie":           func(r *http.Request) { r.Header.Set("Cookie", "browser=value") },
		"method":           func(r *http.Request) { r.Method = "GET" },
		"delete":           func(r *http.Request) { r.URL.Path = "/api/artifact-delete" },
		"metadata":         func(r *http.Request) { r.URL.Path = "/api/artifact" },
		"new ticket":       func(r *http.Request) { r.URL.Path = "/api/artifact-upload-token" },
		"form":             func(r *http.Request) { r.Header.Set("Content-Type", "application/x-www-form-urlencoded") },
		"wrong secret":     func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+prefix+strings.Repeat("0", 64)) },
		"digest as secret": func(r *http.Request) { r.Header.Set("Authorization", fmt.Sprintf("Bearer %s%x", prefix, digest)) },
		"ambiguous":        func(r *http.Request) { r.Header.Add("Authorization", "Bearer "+s.password) },
	} {
		q := request()
		change(q)
		if s.resolve(q).valid() {
			t.Errorf("accepted %s", name)
		}
	}
	s.password = "changed"
	if s.current(r, p) {
		t.Fatal("password change did not invalidate an owner ticket")
	}
	s.password = "example"
	renewed := *ticket
	prefix = s.uploads.issue(&renewed)
	if s.current(r, p) || s.resolve(request()).upload != &renewed {
		t.Fatal("renewal failed to invalidate the original request")
	}
	renewed.expires = time.Now().Unix() - 1
	if s.resolve(request()).valid() {
		t.Fatal("expired ticket accepted")
	}
}

func TestUploadTicketBoundAndCleanup(t *testing.T) {
	var tickets uploadTickets
	issue := func(id string) string {
		return tickets.issue(&uploadTicket{id: id, expires: time.Now().Unix() + 300})
	}
	for i := 0; i < 256; i++ {
		if issue(fmt.Sprint(i)) == "" {
			t.Fatalf("unexpected limit at %d", i)
		}
	}
	if issue("extra") != "" || issue("0") == "" {
		t.Fatal("full pool must allow only renewal")
	}
	tickets.remove("1")
	if issue("extra") == "" || len(tickets.active) != 256 {
		t.Fatal("removal did not free a slot")
	}
}
