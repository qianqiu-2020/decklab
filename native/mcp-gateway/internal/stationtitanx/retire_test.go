//go:build decklab_registry_slice

package stationtitanx

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
)

func TestRetireOnlyOriginalIdleGrants(t *testing.T) {
	ctx := t.Context()
	s, f, _ := personalSetup(t)
	path := filepath.Join(s.Base, "titanx-worker.json")
	if err := s.RetireLab(ctx, nil); err != nil {
		t.Fatal("missing legacy state", err)
	}
	db, err := stationaccess.Open(ctx, filepath.Join(s.Base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	issue := func(req stationaccess.GrantRequest) string {
		t.Helper()
		token, _, err := db.Issue(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	one := issue(stationaccess.GrantRequest{Scope: "device", Serial: "ONE"})
	two := issue(stationaccess.GrantRequest{Scope: "device", Serial: "TWO"})
	other := issue(stationaccess.GrantRequest{Scope: "device", Serial: "TWO"})
	worker := issue(stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	_, member, err := db.Invite(ctx, "fixture", "maintainer", true, 600)
	if err != nil {
		t.Fatal(err)
	}
	delegated := issue(stationaccess.GrantRequest{Scope: "device", Serial: "TWO", Issuer: member.ID})
	named := issue(stationaccess.GrantRequest{Scope: "device", Serial: "TWO", Name: "other"})
	check := func(want error, keys ...string) {
		t.Helper()
		for _, token := range keys {
			if _, err := db.Lookup(ctx, token, "", nil); !errors.Is(err, want) {
				t.Fatalf("unexpected grant state: %v", err)
			}
		}
	}
	slots := object{"1": "ONE", "2": "TWO"}
	tokens := object{"ONE": one, "TWO": two}
	record := func(state object) {
		t.Helper()
		if err := save(path, state, 2<<20); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []object{
		{"slots": slots, "tokens": tokens, "station_token": worker},
		{"slots": slots, "tokens": object{"ONE": one}},
		{"slots": object{"1": "ONE"}, "tokens": tokens},
		{"slots": slots, "tokens": object{"ONE": two, "TWO": one}},
		{"slots": slots, "tokens": object{"ONE": one, "TWO": "invalid"}},
		{"slots": slots, "tokens": object{"ONE": one, "TWO": worker}},
		{"slots": slots, "tokens": object{"ONE": one, "TWO": delegated}},
		{"slots": slots, "tokens": object{"ONE": one, "TWO": named}},
	} {
		record(state)
		if s.WorkerWarning(ctx, db) == "" {
			t.Fatal("no warning for ambiguous worker state")
		}
		if err := s.RetireLab(ctx, db); !errors.Is(err, invalidState) {
			t.Fatal("accepted ambiguous worker state", err)
		}
		check(nil, one, two, other, worker, delegated, named)
	}
	record(object{"slots": slots, "tokens": tokens})
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	busy := func() {
		t.Helper()
		if err := s.RetireLab(ctx, db); !errors.Is(err, ErrWorkerBusy) {
			t.Fatal("retired without idle evidence", err)
		}
		check(nil, one, two)
	}
	devices := s.Devices
	s.Devices = func(context.Context) ([]object, error) { return nil, errors.New("degraded") }
	busy()
	s.Devices = devices
	idle := object{"busy": false, "session_active": false, "task_busy": false, "input_owner": nil, "operation": nil}
	for _, row := range f.devices {
		for key, value := range idle {
			row[key] = value
		}
	}
	// Even one incomplete or busy offline board must preserve both grants.
	for key, value := range idle {
		delete(f.devices[1], key)
		busy()
		f.devices[1][key] = true
		busy()
		f.devices[1][key] = value
	}
	f.devices[1]["task_busy"] = "false"
	busy()
	f.devices[1]["task_busy"] = false
	f.devices = append(f.devices, f.devices[1])
	busy()
	f.devices = f.devices[:2]
	obj(f.devices[1]["info"])["identity_status"] = "unknown"
	busy()
	// A previous attempt can be interrupted between two database commits.
	// Recheck only the outstanding grant and never replay the first revoke.
	g, err := db.Lookup(ctx, one, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Revoke(ctx, g.ID, false, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.RetireLab(ctx, db); !errors.Is(err, ErrWorkerBusy) {
		t.Fatal("ignored missing identity during partial retirement", err)
	}
	check(nil, two)
	f.devices[0]["task_busy"] = true
	obj(f.devices[1]["info"])["identity_status"] = "confirmed"
	f.devices = append(f.devices, object{"serial": "UNRELATED", "task_busy": true, "info": object{"identity_status": "confirmed"}})
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- s.RetireLab(ctx, db) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	s.Devices = nil
	if err := s.RetireLab(ctx, db); err != nil {
		t.Fatal("already retired worker", err)
	}
	check(stationaccess.ErrDenied, one, two)
	check(nil, other, worker, delegated, named)
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatal("legacy record changed")
	}
}
