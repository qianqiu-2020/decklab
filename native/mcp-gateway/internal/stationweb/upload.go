//go:build decklab_registry_slice

package stationweb

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
)

const uploadPrefix = "decklab-up-"

var uploadHex = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Only the local uploader knows the random suffix. The MCP conversation
// contains a digest and a public handle, neither of which authorizes a write.
type uploadTicket struct {
	id, ownerProof string
	digest         []byte
	expires        int64
	grant          stationaccess.GrantReference
}

type uploadTickets struct {
	mu     sync.Mutex
	active map[string]*uploadTicket
}

func (u *uploadTickets) remove(id string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.prune(id)
}

func (u *uploadTickets) prune(id string) {
	now := time.Now().Unix()
	for handle, ticket := range u.active {
		if ticket.id == id || ticket.expires <= now {
			delete(u.active, handle)
		}
	}
}

func (u *uploadTickets) issue(ticket *uploadTicket) string {
	var random [16]byte
	rand.Read(random[:])
	handle := uploadPrefix + hex.EncodeToString(random[:])
	u.mu.Lock()
	defer u.mu.Unlock()
	u.prune(ticket.id)
	if len(u.active) >= 256 {
		return ""
	}
	if u.active == nil {
		u.active = make(map[string]*uploadTicket)
	}
	u.active[handle] = ticket
	return handle + "."
}

func (u *uploadTickets) lookup(token string) *uploadTicket {
	handle, secret, ok := strings.Cut(token, ".")
	if !ok || len(handle) != len(uploadPrefix)+32 || !uploadHex.MatchString(secret) {
		return nil
	}
	u.mu.Lock()
	t := u.active[handle]
	u.mu.Unlock()
	digest := sha256.Sum256([]byte(secret))
	if t == nil || t.expires <= time.Now().Unix() || !hmac.Equal(digest[:], t.digest) {
		return nil
	}
	return t
}

func (t *uploadTicket) accepts(name string, m object) bool {
	if str(m, "id") != t.id {
		return false
	}
	// In particular, sealing cannot trigger image preparation.
	return name == "artifact-seal" && len(m) == 1 ||
		name == "artifact-append" && len(m) == 3 && has(m, "offset") && has(m, "data_b64")
}

func (s *Server) resolveUpload(r *http.Request, token string) principal {
	if r.Method != "POST" || !one(r.URL.Path, "/api/artifact-append", "/api/artifact-seal") ||
		r.URL.RawQuery != "" || !s.secure(r) || !mediaJSON(r) || len(r.Header.Values("Cookie")) != 0 {
		return principal{}
	}
	t := s.uploads.lookup(token)
	if t == nil {
		return principal{}
	}
	if t.ownerProof != "" {
		password := s.admin()
		if password == "" || !hmac.Equal([]byte(t.ownerProof), []byte(sign(s.marker, password))) {
			return principal{}
		}
		return principal{owner: true, upload: t}
	}
	g, err := s.cfg.Store.LookupReference(r.Context(), t.grant, "mcp", s.cfg.Allowed)
	if err != nil || g.Scope == "connection" {
		return principal{}
	}
	return principal{actor: g.Actor, grant: &g, upload: t}
}

func (s *Server) prepareUpload(w http.ResponseWriter, r *http.Request, p principal, body object) {
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !bearer || !s.secure(r) || r.Method != "POST" || !mediaJSON(r) || r.URL.RawQuery != "" ||
		len(r.Header.Values("Cookie")) != 0 || p.session || p.fleet || p.upload != nil ||
		!p.owner && (p.grant == nil || p.grant.Scope == "connection") ||
		!p.allows("POST", "/api/artifact-append", nil) || !p.allows("POST", "/api/artifact-seal", nil) {
		failure(w, 403, "Use an HTTPS owner or board upload grant", "")
		return
	}
	id, digest := str(body, "id"), str(body, "token_sha256")
	if !taskID.MatchString(id) || !uploadHex.MatchString(digest) || len(body) != 2 && !(len(body) == 3 && has(body, "actor")) {
		failure(w, 400, "Expected an artifact ID and SHA-256 of the local upload secret", "")
		return
	}
	t := &uploadTicket{id: id, expires: time.Now().Add(15 * time.Minute).Unix()}
	t.digest, _ = hex.DecodeString(digest)
	actor := p.actor
	if p.owner {
		if token == "" || !hmac.Equal([]byte(token), []byte(s.admin())) {
			s.unauthorized(w, r)
			return
		}
		t.ownerProof, actor = sign(s.marker, token), "web"
	} else {
		t.grant = stationaccess.Reference(token)
		if p.grant.Expires != nil {
			t.expires = min(t.expires, *p.grant.Expires)
		}
	}

	// Use the same actor and serial binding as a normal metadata read. An
	// owner may inspect other actors' files, but cannot delegate them here.
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	get := r.Clone(ctx)
	get.Method = "GET"
	get.URL = &url.URL{Path: "/api/artifact", RawQuery: "id=" + id}
	c, problem := s.plan(get, p, nil)
	if problem != nil {
		failure(w, problem.status, problem.message, problem.code)
		return
	}
	data, status, err := s.cfg.Backend.query(ctx, get.URL.Path, c.q, c.headers)
	if err != nil || status >= 500 {
		backendError(w)
		return
	}
	if !s.current(r, p) {
		s.unauthorized(w, r)
		return
	}
	file, _ := data["artifact"].(object)
	if status != 200 || str(file, "id") != id || str(file, "actor") != actor {
		failure(w, 404, "Upload not found", "")
		return
	}
	if file["direction"] != "upload" || file["state"] != "receiving" || file["task_id"] != nil {
		failure(w, 409, "Select an unfinished upload owned by this caller", "")
		return
	}
	prefix := s.uploads.issue(t)
	if prefix == "" {
		failure(w, 429, "Too many active upload tickets", "")
		return
	}
	reply(w, 200, object{"ok": true, "artifact_id": id, "token_prefix": prefix, "expires_at": t.expires,
		"received": file["received"], "size": file["size"]})
}
