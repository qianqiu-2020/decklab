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
	ticket := &artifactTicket{id: strings.Repeat("b", 24), digest: digest[:],
		expires: time.Now().Unix() + 300, ownerProof: sign(s.marker, s.password)}
	prefix := s.tickets.issue(ticket)
	request := func() *http.Request {
		r := httptest.NewRequest("POST", "https://example.test/api/artifact-append", nil)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+prefix+secret)
		return r
	}
	r := request()
	p := s.resolve(r)
	if !p.owner || p.ticket != ticket || !s.current(r, p) {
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
	prefix = s.tickets.issue(&renewed)
	if s.current(r, p) || s.resolve(request()).ticket != &renewed {
		t.Fatal("renewal failed to invalidate the original request")
	}
	renewed.expires = time.Now().Unix() - 1
	if s.resolve(request()).valid() {
		t.Fatal("expired ticket accepted")
	}
}

func TestUploadTicketBoundAndCleanup(t *testing.T) {
	var tickets artifactTickets
	issue := func(id string) string {
		return tickets.issue(&artifactTicket{id: id, expires: time.Now().Unix() + 300})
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

func TestDownloadTicketIsBoundToOneFileAndCurrentGrant(t *testing.T) {
	s := Server{password: "example", marker: "test"}
	secret := strings.Repeat("a1", 32)
	digest := sha256.Sum256([]byte(secret))
	ticket := &artifactTicket{id: strings.Repeat("b", 24), digest: digest[:], download: true,
		expires: time.Now().Unix() + 300, ownerProof: sign(s.marker, s.password)}
	prefix := s.tickets.issue(ticket)
	request := func() *http.Request {
		r := httptest.NewRequest("GET", "https://example.test/api/artifact-download?id="+ticket.id, nil)
		r.Header.Set("Authorization", "Bearer "+prefix+secret)
		return r
	}
	r := request()
	r.Header.Set("Range", "bytes=10-99")
	p := s.resolve(r)
	if !p.owner || p.ticket != ticket || !s.current(r, p) {
		t.Fatal("download ticket not recognized")
	}
	inv, problem := s.plan(r, p, nil)
	if problem != nil || inv.headers.Get("Range") != "bytes=10-99" || inv.headers.Get("X-DeckLab-Actor") != "web" {
		t.Fatal("lost actor or range")
	}
	for label, change := range map[string]func(*http.Request){
		"plaintext":   func(r *http.Request) { r.TLS = nil; r.URL.Scheme = "http" },
		"cookies":     func(r *http.Request) { r.Header.Set("Cookie", "test=yes") },
		"extra file":  func(r *http.Request) { r.URL.RawQuery += "&id=" + ticket.id },
		"wrong file":  func(r *http.Request) { r.URL.RawQuery = "id=" + strings.Repeat("c", 24) },
		"other scope": func(r *http.Request) { r.URL.RawQuery += "&serial=other" },
		"metadata":    func(r *http.Request) { r.URL.Path = "/api/artifact" },
		"write": func(r *http.Request) {
			r.Method = "POST"
			r.URL.Path = "/api/artifact-append"
			r.URL.RawQuery = ""
			r.Header.Set("Content-Type", "application/json")
		},
		"ambiguous range":  func(r *http.Request) { r.Header.Add("Range", "bytes=0-9"); r.Header.Add("Range", "bytes=10-19") },
		"digest as secret": func(r *http.Request) { r.Header.Set("Authorization", fmt.Sprintf("Bearer %s%x", prefix, digest)) },
		"wrong method":     func(r *http.Request) { r.Method = "POST" },
	} {
		q := request()
		change(q)
		if s.resolve(q).valid() {
			t.Errorf("accepted %s", label)
		}
	}
	s.password = "changed"
	if s.current(r, p) {
		t.Fatal("ticket survived credential change")
	}
	s.password = "example"
	replacement := *ticket
	prefix = s.tickets.issue(&replacement)
	if s.current(r, p) || s.resolve(request()).ticket != &replacement {
		t.Fatal("replacement failed")
	}
	replacement.expires = time.Now().Unix() - 1
	if s.resolve(request()).valid() {
		t.Fatal("expired ticket accepted")
	}
}
