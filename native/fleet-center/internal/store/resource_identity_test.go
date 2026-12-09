package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestBoardMovesToTheLatestStationAndWarnsOnRepeatedOverlap(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "center.sqlite")
	storage, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storage.Close() })
	now := time.Now()
	storage.now = func() time.Time { return now }
	project, err := storage.IssueProjectToken(ctx, "firmware")
	if err != nil {
		t.Fatal(err)
	}
	windows := enrollStation(t, storage, "Windows", "rack")
	ubuntu := enrollStation(t, storage, "Ubuntu", "personal")
	previous := stationInventory("Pico", "serial")
	next := stationInventory("Pico", "serial")
	nextConnection := "ubuntu-uart"
	next.Resources[0].Connection = &nextConnection
	sync := func(token string, status SyncRequest) []Delivery {
		t.Helper()
		deliveries, err := storage.Sync(ctx, token, "", status)
		if err != nil {
			t.Fatal(err)
		}
		return deliveries
	}
	states := func(windowsStatus, ubuntuStatus string, available bool) {
		t.Helper()
		rows, err := storage.Resources(ctx, project)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].NodeName != "Windows" || rows[1].NodeName != "Ubuntu" {
			t.Fatalf("unexpected inventory: %+v", rows)
		}
		if rows[0].Identity != windowsStatus || rows[1].Identity != ubuntuStatus ||
			rows[0].Available || rows[1].Available != available {
			t.Fatalf("wrong identity or availability: %+v", rows)
		}
	}

	// Windows last saw the board before it was plugged into Ubuntu.
	sync(windows, previous)
	now = now.Add(10 * time.Second)
	sync(ubuntu, next)
	states(identityPrevious, identityCurrent, true)
	nodes, err := storage.ProjectNodes(ctx, "firmware")
	if err != nil || len(nodes) != 2 {
		t.Fatalf("expected two maintenance targets: %+v (%v)", nodes, err)
	}
	checkBlockedMaintenance := func(index int, code string) {
		t.Helper()
		_, err := storage.MaintenanceTarget(ctx, project, nodes[index].ID, previous.Resources[0].ID, "")
		var failure *Error
		if !errors.As(err, &failure) || failure.Code != code {
			t.Fatalf("maintenance returned %v, want %s", err, code)
		}
	}
	checkBlockedMaintenance(1, "maintenance-board-moved")

	now = now.Add(10 * time.Second)
	sync(windows, previous)
	states(identityDuplicate, identityDuplicate, false)
	checkBlockedMaintenance(0, "maintenance-board-possibly-duplicate")
	checkBlockedMaintenance(1, "maintenance-board-possibly-duplicate")
	lease, err := storage.Allocate(ctx, project, AllocationRequest{RequestID: "overlapping-board", Model: "Pico"})
	if err != nil || lease.State != "queued" {
		t.Fatalf("duplicate identity received a claim: %+v (%v)", lease, err)
	}

	// The warning survives a restart. Disconnecting the other board clears it.
	if err := storage.Close(); err != nil {
		t.Fatal(err)
	}
	storage, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	storage.now = func() time.Time { return now }
	states(identityDuplicate, identityDuplicate, false)

	// An older workstation keeps a historical row and reports it unavailable.
	offline, online := false, true
	previous.Resources[0].Available = &offline
	previous.Resources[0].Capabilities = []string{}
	next.Resources[0].Present = &online
	now = now.Add(time.Second)
	sync(windows, previous)
	states(identityPrevious, identityCurrent, false)
	claim := sync(ubuntu, next)
	if len(claim) != 1 || claim[0].AllocationID != lease.ID || *claim[0].ConnectionID != nextConnection {
		t.Fatalf("expected the original request on the current attachment: %+v", claim)
	}

	// An older Ubuntu station reports unavailable after taking the lease.
	// Both historical rows are now unavailable, but the lease stays on Ubuntu.
	next.Resources[0].Present = nil
	next.Resources[0].Available = &offline
	next.Receipts = []Receipt{{CommandID: claim[0].CommandID, Status: "ok", Result: map[string]any{}}}
	now = now.Add(time.Second)
	sync(ubuntu, next)
	next.Receipts = []Receipt{}
	for range 5 {
		now = now.Add(20 * time.Second)
		sync(ubuntu, next)
	}
	states(identityPrevious, identityCurrent, false)
	active, err := storage.Allocation(ctx, project, lease.ID)
	if err != nil || active.State != "active" || active.Node == nil || *active.Node != nodes[0].ID {
		t.Fatalf("the original lease did not stay on Ubuntu: %+v (%v)", active, err)
	}

	// An older station can also report an archived attachment it has never
	// confirmed since this center started tracking presence.
	historical := next.Resources[0]
	historical.ID, historical.Serial = "historical-board", "TEST-HISTORICAL"
	historical.Capabilities = []string{}
	next.Receipts = []Receipt{}
	next.Resources = append(next.Resources, historical)
	sync(ubuntu, next)
	_, err = storage.MaintenanceTarget(ctx, project, nodes[0].ID, historical.ID, "")
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "maintenance-target-unavailable" {
		t.Fatalf("maintenance on unobserved board returned %v", err)
	}
}

func TestPresentBusyBoardWinsOverHistoricalCopy(t *testing.T) {
	ctx := context.Background()
	storage, err := Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	now := time.Now()
	storage.now = func() time.Time { return now }
	project, err := storage.IssueProjectToken(ctx, "firmware")
	if err != nil {
		t.Fatal(err)
	}
	old := enrollStation(t, storage, "Windows", "rack")
	nextProject, err := storage.IssueProjectToken(ctx, "another-project")
	if err != nil {
		t.Fatal(err)
	}
	invite, err := storage.Invite(ctx, "another-project", "personal")
	if err != nil {
		t.Fatal(err)
	}
	newStation := "ubuntu-station-fixture-token-not-a-secret"
	if _, err := storage.Enroll(ctx, invite, Enrollment{Name: "Ubuntu", Token: newStation}); err != nil {
		t.Fatal(err)
	}
	previous := stationInventory("Pico", "serial")
	next := stationInventory("Pico", "serial")
	online, busy := true, false
	next.Resources[0].Present, next.Resources[0].Available = &online, &busy
	if _, err := storage.Sync(ctx, old, "", previous); err != nil {
		t.Fatal(err)
	}
	// The old station's claim has been scheduled but has yet to reach it.
	request, err := storage.Allocate(ctx, project, AllocationRequest{RequestID: "unsent-before-move", Model: "Pico"})
	if err != nil || request.State != "claiming" {
		t.Fatalf("expected original queued command: %+v (%v)", request, err)
	}
	now = now.Add(10 * time.Second)
	if deliveries, err := storage.Sync(ctx, newStation, "", next); err != nil || len(deliveries) != 0 {
		t.Fatalf("busy board must not receive claim: %+v (%v)", deliveries, err)
	}
	rows, err := storage.Resources(ctx, project)
	if err != nil || len(rows) != 1 || rows[0].Identity != identityPrevious || rows[0].Available {
		t.Fatalf("former attachment must not be allocatable: %+v (%v)", rows, err)
	}
	rows, err = storage.Resources(ctx, nextProject)
	if err != nil || len(rows) != 1 || rows[0].Identity != identityCurrent || rows[0].Available {
		t.Fatalf("busy board must be current but not allocatable: %+v (%v)", rows, err)
	}
	request, err = storage.Allocation(ctx, project, request.ID)
	if err != nil || request.State != "queued" {
		t.Fatalf("stale claim remained assigned: %+v (%v)", request, err)
	}
}
