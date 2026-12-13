//go:build decklab_registry_slice

package stationaccess

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// v1.19.185 stored SHA256 token digests and an administrator password
// proof. Seed those records independently of the current token issuer.
func TestGrantFileRoundTrip(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file.db")
	s := openFixture(t, file)
	ctx := t.Context()
	dummy := strings.Repeat("a", 43)
	member, agent, admin := "member-"+dummy, "decklab-ag-"+dummy, dummy
	password := "example password"
	digest := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	proof := func(value string) string {
		h := hmac.New(sha256.New, []byte(password))
		h.Write([]byte(value))
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	expires := time.Now().Add(time.Hour).Unix()
	seed := func(q string, args ...any) {
		if _, e := s.db.ExecContext(ctx, q, args...); e != nil {
			t.Fatal(e)
		}
	}
	seed("INSERT INTO collaborators VALUES('0000000000000001', ?, 'Member', 'operator', 1, 1, ?, NULL)", digest(member), expires)
	seed("INSERT INTO grants(id,actor,token_hash,scope,serial,created,issuer,role) VALUES('g','shared-agent/g',?,'device','sample',1,'0000000000000001','operator')", digest(agent))
	seed("INSERT INTO administrator_sessions VALUES(?,?,?)", digest(admin), proof(admin), expires)
	s.Close()
	s = openFixture(t, file)
	m, e := s.Member(ctx, member)
	if e != nil || m.Name != "Member" || !m.Delegate || !s.Admin(ctx, admin, password) {
		t.Fatal("member/admin mismatch", e)
	}
	grant, e := s.Lookup(ctx, agent, "mcp", nil)
	if e != nil || grant.Issuer != m.ID || grant.Serial != "sample" || grant.Role != "operator" {
		t.Fatal(e)
	}
	m.Role = "observer"
	if changed, e := s.Change(ctx, m, false); e != nil || !changed {
		t.Fatal("change", e)
	}
	token, g, e := s.Issue(ctx, GrantRequest{Scope: "all", Issuer: m.ID})
	if e != nil {
		t.Fatal(e)
	}
	session, e := s.OpenAdmin(ctx, password)
	if e != nil {
		t.Fatal(e)
	}
	s.Close()
	s = openFixture(t, file)
	for _, check := range []struct {
		query string
		args  []any
	}{
		{"SELECT count(*) FROM collaborators WHERE token_hash=? AND role='observer'", []any{digest(member)}},
		{"SELECT count(*) FROM grants WHERE token_hash=? AND revoked IS NOT NULL", []any{digest(agent)}},
		{"SELECT count(*) FROM grants WHERE token_hash=? AND role='observer' AND revoked IS NULL", []any{digest(token)}},
		{"SELECT count(*) FROM administrator_sessions WHERE token_hash=? AND password_proof=?", []any{digest(session), proof(session)}},
	} {
		var count int
		if e = s.db.QueryRowContext(ctx, check.query, check.args...).Scan(&count); e != nil || count != 1 {
			t.Fatal(check.query, e, count)
		}
	}
	if !s.Admin(ctx, session, password) || !s.Admin(ctx, admin, password) {
		t.Fatal("lost admin session")
	}
	if _, e = s.Revoke(ctx, g.ID, false, nil); e != nil {
		t.Fatal(e)
	}
	s.Close()
	s = openFixture(t, file)
	pending, e := s.Pending(ctx)
	if e != nil || len(pending) != 2 {
		t.Fatalf("lost notification: %v, %d", e, len(pending))
	}
}

// Each v1.19.185 admission vector encodes twelve results, in the nested
// role, delegation and caller order below. Keep API and MCP decisions distinct.
func TestAdmissionCompatibility(t *testing.T) {
	var cases []struct {
		Method, Path, OK string
		P                map[string]any
	}
	raw, e := os.ReadFile(filepath.Join("testdata", "permissions-v185.json"))
	if e != nil || json.Unmarshal(raw, &cases) != nil || len(cases) != 394 {
		t.Fatal("missing cases")
	}
	for _, tc := range cases {
		index := 0
		if len(tc.OK) != 12 {
			t.Fatal("missing decisions", tc.Path)
		}
		for _, role := range []string{"observer", "operator", "maintainer"} {
			for _, delegate := range []bool{true, false} {
				m := Member{Role: role, Delegate: delegate}
				for _, agent := range []bool{true, false} {
					if m.Allows(tc.Method, tc.Path, tc.P, agent) != (tc.OK[index] == '1') {
						t.Fatalf("permission mismatch: %+v, role=%s delegate=%v agent=%v", tc, role, delegate, agent)
					}
					index++
				}
			}
		}
	}
}

func TestBatchFiltering(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want bool
	}{
		{`{"kind":"flash-inspect","flash":{"parent_task_id":"x"},"request_id":"identify-usb-x-slot3"}`, true},
		{`{"kind":"flash-inspect","flash":{"parent_task_id":"x"},"request_id":"identify-usb-y-slot0"}`, false},
		{`{"kind":"hardware-enter-download","result":{"operation":"identify-batch"}}`, true},
		{`{"kind":"hardware-enter-download","flash":{"identify_batch":{}}}`, true},
		{`{"kind":"hardware-enter-download","flash":{"identify_batch":null}}`, false},
	} {
		var task map[string]any
		if json.Unmarshal([]byte(tc.raw), &task) != nil || IdentificationBatch(task) != tc.want {
			t.Fatal(tc.raw)
		}
	}
}
