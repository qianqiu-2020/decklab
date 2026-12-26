//go:build decklab_registry_slice

package stationaccess

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestMCPJournal(t *testing.T) {
	ctx := t.Context()
	now := time.UnixMilli(10000)
	s := openFixture(t, filepath.Join(t.TempDir(), "journal"))
	j := s.MCPTasks()
	task := MCPTask{Actor: "first", Tool: "start_task", Created: now.UnixMilli(), Updated: now.UnixMilli(), Expires: now.Add(time.Minute).UnixMilli(), Status: "working", Replay: "one-admission", Receipts: "[]"}
	// Concurrent retries of the same admission can only publish one ID.
	var group sync.WaitGroup
	ids := make(chan string, 6)
	for range cap(ids) {
		group.Go(func() {
			copy := task
			copy.ID = id()
			bound, err := j.Bind(ctx, &copy)
			if err != nil {
				t.Error(err)
				return
			}
			ids <- bound.ID
		})
	}
	group.Wait()
	close(ids)
	item, err := j.Replay(ctx, task.Actor, task.Replay, now)
	if err != nil {
		t.Fatal(err)
	}
	for id := range ids {
		if id != item.ID {
			t.Fatal("binding replaced")
		}
	}
	if _, err = j.Lookup(ctx, "second", item.ID, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("principal mismatch", err)
	}
	item.Status = "completed"
	item.Updated++
	ok, err := j.Save(ctx, item, task.Updated)
	if err != nil || !ok {
		t.Fatal(err)
	}
	item.Status = "working"
	for _, previous := range []int64{task.Updated, item.Updated} {
		if ok, err = j.Save(ctx, item, previous); ok || err != nil {
			t.Fatal("regressed terminal status", ok, err)
		}
	}
	if _, err = j.Lookup(ctx, task.Actor, item.ID, now.Add(time.Minute)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("expired handle still visible", err)
	}
	if e := j.Expire(ctx, now); e != nil {
		t.Fatal(e)
	}
	if _, err = j.Lookup(ctx, task.Actor, item.ID, now); err != nil {
		t.Fatal("early sweep", err)
	}
	if e := j.Expire(ctx, now.Add(time.Minute)); e != nil {
		t.Fatal(e)
	}
	if _, err = j.Lookup(ctx, task.Actor, item.ID, now); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("sweep did not physically delete expired task", err)
	}
	task.ID = id()
	task.Created += time.Minute.Milliseconds()
	task.Updated = task.Created
	task.Expires = task.Created + 100
	if _, err = j.Bind(ctx, &task); err != nil {
		t.Fatal("key not released", err)
	}
	aborted, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = j.Lookup(aborted, task.Actor, task.ID, now); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
