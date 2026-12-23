//go:build decklab_registry_slice

package stationaccess

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func openFixture(t *testing.T, p string) *Store {
	t.Helper()
	s, e := Open(t.Context(), p)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestCaseGrantLifetimeAndSeparation(t *testing.T) {
	s := openFixture(t, filepath.Join(t.TempDir(), "grants"))
	ctx := t.Context()
	now := time.Unix(1234, 0)
	s.now = func() time.Time { return now }
	ttl, over := int64(CaseTTL), int64(CaseTTL+1)
	for _, req := range []GrantRequest{
		{Scope: CaseScope, Role: CaseRole}, {Scope: CaseScope, Role: CaseRole, TTL: &over},
		{Scope: CaseScope, Role: CaseRole, TTL: &ttl, Issuer: "delegate"}, {Scope: CaseScope, Role: CaseRole, TTL: &ttl, Fleet: &Ticket{}},
		{Scope: CaseScope, Role: CaseRole, TTL: &ttl, Serial: "board"}, {Scope: CaseScope, Role: CaseRole, TTL: &ttl, Connection: "port"},
		{Scope: CaseScope, Role: "maintainer", TTL: &ttl}, {Scope: "all", Role: CaseRole, TTL: &ttl},
	} {
		if _, _, err := s.Issue(ctx, req); err == nil {
			t.Fatalf("issued disallowed grant %+v", req)
		}
	}
	token, g, err := s.Issue(ctx, GrantRequest{Scope: CaseScope, Role: CaseRole, TTL: &ttl})
	if err != nil || g.Expires == nil || *g.Expires != now.Unix()+ttl {
		t.Fatal("missing expiry", err)
	}
	if _, err := s.Lookup(ctx, token, "web", nil); err == nil {
		t.Fatal("unexpected web grant")
	}
	if _, err := s.Lookup(ctx, token, "mcp", nil); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second * CaseTTL)
	if _, err := s.Lookup(ctx, token, "mcp", nil); !errors.Is(err, ErrDenied) {
		t.Fatal("grant did not expire", err)
	}
}

func TestDelegationAndRevocation(t *testing.T) {
	s := openFixture(t, filepath.Join(t.TempDir(), "grants.sqlite3"))
	ctx := t.Context()
	now := time.Unix(100, 0)
	s.now = func() time.Time { return now }
	member, m, err := s.Invite(ctx, " name ", "operator", true, 60)
	if err != nil || m.Name != "name" {
		t.Fatal(m, err)
	}
	if got, err := s.Member(ctx, member); err != nil || got != m {
		t.Fatal(got, err)
	}
	if _, _, err = s.Issue(ctx, GrantRequest{Issuer: m.ID, Role: "maintainer", Scope: "all"}); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	// An explicit lower role stays valid when the issuer is downgraded.
	token, g, err := s.Issue(ctx, GrantRequest{Issuer: m.ID, Scope: "device", Serial: "card"})
	if err != nil || g.Role != "operator" || g.Expires == nil || *g.Expires != 160 {
		t.Fatal(g, err)
	}
	other, g2, err := s.Issue(ctx, GrantRequest{Issuer: m.ID, Scope: "connection", Connection: "live", Key: "path", Role: "observer"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.List(ctx, &m.ID)
	if err != nil || len(rows) != 2 || *rows[0].IssuerName != m.Name {
		t.Fatal(rows, err)
	}
	for _, v := range []string{member, token, other} {
		b, _ := json.Marshal(rows)
		if strings.Contains(string(b), v) || strings.Contains(string(b), hash(v)) {
			t.Fatal("credential in grant summary")
		}
	}
	if _, err = s.Lookup(ctx, token, "mcp", nil); err != nil {
		t.Fatal(err)
	}
	m.Role = "observer"
	if ok, err := s.Change(ctx, m, false); !ok || err != nil {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, token, "mcp", nil); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, other, "mcp", nil); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, other, "web", nil); !errors.Is(err, ErrDenied) {
		t.Fatal("local token became a browser session")
	}
	pending, err := s.Pending(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != g.ID || pending[0].Generation != 1 {
		t.Fatal(pending, err)
	}
	if repeat, err := s.Revoke(ctx, g.ID, false, &m.ID); err != nil || repeat.Generation != 1 {
		t.Fatal(repeat, err)
	}
	if _, err = s.Revoke(ctx, g.ID, true, &m.ID); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	foreign := "unrelated"
	if _, err = s.Revoke(ctx, g2.ID, true, &foreign); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	for _, bad := range []StopReceipt{{g2.Actor, 1, true}, {g.Actor, 2, true}, {g.Actor, 1, false}} {
		if ok, e := s.Confirm(ctx, pending[0], bad); ok || e != nil {
			t.Fatal(e)
		}
	}
	if ok, e := s.Confirm(ctx, pending[0], StopReceipt{g.Actor, 1, true}); !ok || e != nil {
		t.Fatal(e)
	}
	now = time.Unix(160, 0)
	if _, err = s.Lookup(ctx, other, "mcp", nil); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err = s.Member(ctx, member); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if pending, e := s.Pending(ctx); e != nil || len(pending) != 1 || pending[0].ID != g2.ID {
		t.Fatal(pending, e)
	}
}

func TestFenceOutlivesCollectorAndChecksBothSidesOfActiveRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "access.sqlite3")
	ctx := t.Context()
	actor := "shared-agent/" + id()
	s := openFixture(t, path)
	finish, err := s.Begin(ctx, actor, 0)
	if err != nil || s.Idle(actor) {
		t.Fatal(err)
	}
	if n, err := s.Block(ctx, actor, 3); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if s.Idle(actor) {
		t.Fatal("active request incorrectly reported stopped")
	}
	if !errors.Is(finish(), ErrDenied) || !s.Idle(actor) || !errors.Is(finish(), ErrDenied) {
		t.Fatal("late completion after revocation")
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openFixture(t, path)
	if n, err := s.Block(ctx, actor, 1); err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if _, err = s.Begin(ctx, actor, 0); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err = s.Begin(ctx, "shared-agent/"+id(), 1); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
}

func TestAdminSessionExpires48HoursAfterLogin(t *testing.T) {
	s := openFixture(t, ":memory:")
	start := time.Unix(100, 0)
	now := start
	s.now = func() time.Time { return now }
	key := secret()
	token, err := s.OpenAdmin(t.Context(), key)
	if err != nil {
		t.Fatal(err)
	}
	for _, elapsed := range []time.Duration{8 * time.Hour, 48*time.Hour - time.Second, 48 * time.Hour} {
		now = start.Add(elapsed)
		if remaining := s.AdminRemaining(t.Context(), token, key); remaining != AdminSessionSeconds-int(elapsed/time.Second) {
			t.Fatalf("browser continuation extended the login: %d seconds remaining after %v", remaining, elapsed)
		}
		if got := s.Admin(t.Context(), token, key); got != (elapsed < 48*time.Hour) {
			t.Fatalf("admin session after %v: accepted=%v", elapsed, got)
		}
	}
}

func TestPasswordAndRevocationReconciler(t *testing.T) {
	s := openFixture(t, ":memory:")
	ctx := t.Context()
	key := secret()
	token, err := s.OpenAdmin(ctx, key)
	if err != nil || !s.Admin(ctx, token, key) || s.Admin(ctx, token, secret()) {
		t.Fatal("password binding", err)
	}
	if err = s.Logout(ctx, token); err != nil || s.Admin(ctx, token, key) {
		t.Fatal("session still active", err)
	}
	_, g, err := s.Issue(ctx, GrantRequest{Scope: "all"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Revoke(ctx, g.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	notify := make(chan struct{}, 1)
	stopCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	receipt := make(chan Grant, 4)
	done := make(chan struct{})
	go func() {
		tries := 0
		defer close(done)
		s.Reconcile(stopCtx, func(ctx context.Context, x Grant) (StopReceipt, error) {
			tries++
			receipt <- x
			return StopReceipt{x.Actor, x.Generation, tries > 1}, nil
		}, notify)
	}()
	for i := range 2 {
		select {
		case got := <-receipt:
			if got.ID != g.ID || got.Generation != 1 {
				t.Fatal(got)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("no stop attempt")
		}
		if i == 0 {
			notify <- struct{}{}
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for {
		pending, e := s.Pending(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if len(pending) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("did not observe receipt")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestRedeemOnceAcrossConcurrentStores(t *testing.T) {
	path := filepath.Join(t.TempDir(), "grants.sqlite3")
	ctx := t.Context()
	stores := []*Store{openFixture(t, path), openFixture(t, path)}
	ttl := int64(900)
	ticket := &Ticket{Maintenance: Maintenance{Node: id(), Purpose: "mcp", Allocation: id(), Resource: "board", Connection: "first"}, Nonce: secret(), Expires: time.Now().Unix() + 120, Serial: "card"}
	req := GrantRequest{Scope: "device", Serial: "card", Role: "maintainer", TTL: &ttl, Fleet: ticket}
	tokens := make(chan string, 2)
	var wg sync.WaitGroup
	for _, s := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			token, _, err := s.Issue(ctx, req)
			if err == nil {
				tokens <- token
			} else if !errors.Is(err, ErrDenied) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if len(tokens) != 1 {
		t.Fatal("unexpected redemption count", len(tokens))
	}
	token := <-tokens
	allow := func(node, serial string) bool { return node == ticket.Node && serial == "card" }
	s := stores[0]
	g, err := s.Lookup(ctx, token, "mcp", allow)
	if err != nil || g.Fleet == nil || *g.Fleet != ticket.Maintenance {
		t.Fatal(err)
	}
	if ok, err := s.CenterActor(ctx, g.Actor); !ok || err != nil {
		t.Fatal(err)
	}
	for _, purpose := range []string{"web", "invalid"} {
		if _, err = s.Lookup(ctx, token, purpose, allow); !errors.Is(err, ErrDenied) {
			t.Fatal(err)
		}
	}
	if _, err = s.Lookup(ctx, token, "mcp", nil); !errors.Is(err, ErrDenied) {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DELETE FROM fleet_maintenance_allocations"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Lookup(ctx, token, "mcp", allow); !errors.Is(err, ErrDenied) {
		t.Fatal("lost allocation accepted")
	}
}

func TestCaseDebugGrantBinding(t *testing.T) {
	s := openFixture(t, filepath.Join(t.TempDir(), "grants"))
	ctx := t.Context()
	now := time.Unix(200, 0)
	s.now = func() time.Time { return now }
	ttl := int64(CaseTTL)
	digest := strings.Repeat("d", 64)
	valid := GrantRequest{Scope: CaseScope, Role: CaseDebugRole, Serial: "board", CaseCode: "DEMO_1", PCScriptSHA256: digest, TTL: &ttl}
	for _, change := range []func(*GrantRequest){
		func(r *GrantRequest) { r.Serial = "" }, func(r *GrantRequest) { r.Serial = "  " }, func(r *GrantRequest) { r.Issuer = "other" }, func(r *GrantRequest) { r.Key = "port" },
		func(r *GrantRequest) { r.CaseCode = "" }, func(r *GrantRequest) { r.CaseCode = "other/case" }, func(r *GrantRequest) { r.PCScriptSHA256 = "short" },
		func(r *GrantRequest) { r.Scope = "device"; r.Role = "maintainer" }, func(r *GrantRequest) { r.Role = CaseRole; r.Serial = "" }, func(r *GrantRequest) { r.TTL = nil },
	} {
		bad := valid
		change(&bad)
		if _, _, err := s.Issue(ctx, bad); err == nil {
			t.Fatal("issued invalid debugger", bad)
		}
	}
	token, g, err := s.Issue(ctx, valid)
	if err != nil || !g.DebugBinding().AllowsPC("DEMO_1", digest) {
		t.Fatal(err, g)
	}
	got, err := s.Lookup(ctx, token, "mcp", nil)
	if err != nil || got.Actor != g.Actor || (got.Serial != "board" || got.CaseCode != "DEMO_1" || got.PCScriptSHA256 != digest || got.Role != CaseDebugRole) {
		t.Fatal(err, got)
	}
	list, err := s.List(ctx, nil)
	if err != nil || len(list) != 1 || list[0].DebugBinding() == nil || list[0].CaseCode != "DEMO_1" || list[0].PCScriptSHA256 != digest {
		t.Fatal(err, list)
	}
	if _, err := s.Revoke(ctx, g.ID, true, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lookup(ctx, token, "mcp", nil); err == nil {
		t.Fatal("revoked debugger allowed")
	}
	valid.CaseCode, valid.PCScriptSHA256 = "", ""
	other, _, err := s.Issue(ctx, valid)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	if _, err := s.Lookup(ctx, other, "mcp", nil); err == nil {
		t.Fatal("expired debugger allowed")
	}
}
