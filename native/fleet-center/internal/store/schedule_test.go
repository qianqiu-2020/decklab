package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConcurrentRequestsTakeOneBoardAndCancelUnsentClaim(t *testing.T) {
	ctx := context.Background()
	storage, err := Open(ctx, filepath.Join(t.TempDir(), "center.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer storage.Close()
	project, err := storage.IssueProjectToken(ctx, "firmware")
	if err != nil {
		t.Fatal(err)
	}
	station := enrollStation(t, storage, "fixture rack", "rack")
	ready := stationInventory("Pico", "serial")
	if _, err := storage.Sync(ctx, station, "", ready); err != nil {
		t.Fatal(err)
	}

	type attempt struct {
		allocation Allocation
		err        error
	}
	const clients = 8
	replies := make(chan attempt, clients)
	for i := range clients {
		go func() {
			allocation, err := storage.Allocate(ctx, project, AllocationRequest{
				RequestID: fmt.Sprintf("simultaneous-job-%d", i), Capabilities: []string{"serial"},
			})
			replies <- attempt{allocation, err}
		}()
	}
	var winners []Allocation
	for range clients {
		reply := <-replies
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		switch reply.allocation.State {
		case "claiming":
			winners = append(winners, reply.allocation)
		case "queued":
		default:
			t.Fatalf("unexpected allocation: %+v", reply.allocation)
		}
	}
	if len(winners) != 1 {
		t.Fatalf("got %d claims on one board", len(winners))
	}
	winner := winners[0]
	released, err := storage.Submit(ctx, project, winner.ID, CommandRequest{
		RequestID: "cancel-before-delivery", Kind: "release", Args: map[string]any{},
	})
	if err != nil || released.Status != "ok" {
		t.Fatalf("cancel unsent claim: %+v (%v)", released, err)
	}
	delivery, err := storage.Sync(ctx, station, "", ready)
	if err != nil || len(delivery) != 1 || delivery[0].Kind != "claim" || delivery[0].AllocationID == winner.ID {
		t.Fatalf("expected the next claim: %+v (%v)", delivery, err)
	}
}

func TestUnsentClaimRechecksStationAndInventory(t *testing.T) {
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
	rack := enrollStation(t, storage, "fixture rack", "rack")
	desk := enrollStation(t, storage, "fixture desk", "personal")
	ready := stationInventory("Pico", "serial")
	if _, err := storage.Sync(ctx, rack, "", ready); err != nil {
		t.Fatal(err)
	}
	claim, err := storage.Allocate(ctx, project, AllocationRequest{
		RequestID: "allocate-original", Model: "Pico", Capabilities: []string{"serial"},
	})
	if err != nil || claim.State != "claiming" {
		t.Fatalf("expected pending claim: %+v (%v)", claim, err)
	}
	for _, changed := range []SyncRequest{stationInventory("Pico", "flash"), stationInventory("Different", "serial")} {
		delivery, err := storage.Sync(ctx, rack, "", changed)
		if err != nil || len(delivery) != 0 {
			t.Fatalf("incompatible resource received work: %+v (%v)", delivery, err)
		}
		current, err := storage.Allocation(ctx, project, claim.ID)
		if err != nil || current.State != "queued" {
			t.Fatalf("expected same request back in queue: %+v (%v)", current, err)
		}
	}

	retry, err := storage.Allocate(ctx, project, AllocationRequest{
		RequestID: "second-job", Model: "Different", Capabilities: []string{"serial"},
	})
	if err != nil || retry.State != "claiming" {
		t.Fatalf("expected another unsent claim: %+v (%v)", retry, err)
	}
	now = now.Add(2 * time.Minute)
	replacement := stationInventory("Different", "serial")
	replacement.Resources[0].Serial = "TEST-REPLACEMENT"
	delivery, err := storage.Sync(ctx, desk, "", replacement)
	if err != nil || len(delivery) != 1 || delivery[0].AllocationID != retry.ID {
		t.Fatalf("expected same allocation on a fresh station: %+v (%v)", delivery, err)
	}
}

func enrollStation(t *testing.T, storage *Store, name, pool string) string {
	t.Helper()
	ctx := context.Background()
	invite, err := storage.Invite(ctx, "firmware", pool)
	if err != nil {
		t.Fatal(err)
	}
	token := "test-station-" + name + strings.Repeat("x", 32)
	if _, err := storage.Enroll(ctx, invite, Enrollment{Name: name, Token: token}); err != nil {
		t.Fatal(err)
	}
	return token
}

func stationInventory(model, capability string) SyncRequest {
	available, paused, connection := true, false, "fixture-uart"
	return SyncRequest{Paused: &paused, Receipts: []Receipt{}, Resources: []ResourceInput{{
		ID: "fixture-board", Serial: "TEST-BOARD", Model: &model, Capabilities: []string{capability},
		Available: &available, Connection: &connection,
	}}}
}
