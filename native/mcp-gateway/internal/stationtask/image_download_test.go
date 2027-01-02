//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestImageLibraryKeepsInterruptedPreparationReachable(t *testing.T) {
	ctx := t.Context()
	conn, _ := boardJournalFixture(t)
	if _, err := conn.ExecContext(ctx, testArtifactSchema+`;
		INSERT INTO tasks(id,kind,state) VALUES ('held','image-prepare','interrupted');
		INSERT INTO flash_resource_holds VALUES ('flash-image:abc','held','recovery',1);
		INSERT INTO transfer_artifacts VALUES ('old','agent','one','upload','old.img',1,1,'abc','claimed','held',1,1);
		WITH RECURSIVE recent(n) AS (VALUES(2) UNION ALL SELECT n+1 FROM recent WHERE n<101)
		INSERT INTO transfer_artifacts SELECT CAST(n AS TEXT),'agent','two','upload','new.img',1,1,'def','ready',NULL,n,n FROM recent`); err != nil {
		t.Fatal(err)
	}
	other := "two"
	for _, q := range []imageDownloadRequest{{Actor: "web"}, {Actor: "agent", Serial: &other}} {
		reply, err := imageLibraryRows(ctx, conn, q)
		if err != nil {
			t.Fatal(err)
		}
		rows := *reply.Artifacts
		if len(rows) != 100 || q.Actor == "web" && (rows[0] != "old" || rows[1] != "101") ||
			q.Serial != nil && (rows[0] != "101" || rows[99] != "2") {
			t.Fatalf("unexpected recovery priority or board filter for %s: %d entries starting with %v", q.Actor, len(rows), rows[:min(2, len(rows))])
		}
	}
}

func TestImageDownloadAliasFollowsOriginalTaskWithoutSecondWorker(t *testing.T) {
	conn, _ := boardJournalFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, testArtifactSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "ALTER TABLE task_flash_targets ADD COLUMN generation TEXT"); err != nil {
		t.Fatal(err)
	}
	serial, digest := "", strings.Repeat("a", 64)
	first := imageDownloadRequest{Action: "accept", Actor: "web", Serial: &serial, RequestID: "mirror-request-1",
		InputDigest: digest, Limit: 1}
	created, err := imageDownloadJournal(ctx, conn, first)
	if err != nil || created.TaskID == nil || created.Replayed {
		t.Fatalf("accept: %+v %v", created, err)
	}
	id := *created.TaskID
	started, err := Schedule(ctx, conn, QueueRequest{TaskID: id, Operation: "claim"})
	if err != nil || !started {
		t.Fatalf("claim: %v %v", started, err)
	}
	alias := imageDownloadRequest{Action: "bind", Actor: first.Actor, RequestID: "mirror-request-2",
		InputDigest: digest, Digests: []string{digest}, desktopTransition: desktopTransition{TaskID: id}}
	bound, err := imageDownloadJournal(ctx, conn, alias)
	if err != nil || bound.TaskID == nil || *bound.TaskID != id || bound.Changed == nil || !*bound.Changed {
		t.Fatalf("bind active: %+v %v", bound, err)
	}
	lookup := alias
	lookup.Action = "request"
	found, err := imageDownloadJournal(ctx, conn, lookup)
	if err != nil || found.TaskID == nil || *found.TaskID != id {
		t.Fatalf("lookup alias: %+v %v", found, err)
	}
	receipt := ReadReceipt(ctx, conn, ReceiptQuery{Actor: alias.Actor, RequestID: &alias.RequestID})
	if receipt.Status != 200 || receipt.Task == nil || receipt.Task.ID != id ||
		receipt.Task.RequestID == nil || *receipt.Task.RequestID != alias.RequestID {
		t.Fatalf("original task during alias lookup: %+v", receipt)
	}
	lookup.Actor = "other-actor"
	if missing, err := imageDownloadJournal(ctx, conn, lookup); err != nil || missing.TaskID != nil {
		t.Fatalf("other actor used alias: %+v %v", missing, err)
	}
	lookup.Actor, lookup.InputDigest = first.Actor, strings.Repeat("b", 64)
	_, err = imageDownloadJournal(ctx, conn, lookup)
	checkDesktopFailure(t, err, 409)
	called := imageDownloadRequest{Action: "transition",
		desktopTransition: desktopTransition{TaskID: id, Event: "update"},
		Progress:          json.RawMessage(`{"done":1,"total":2,"phase":"image-download","stages":[{"phase":"image-download","at_ms":1}]}`)}
	if update, err := imageDownloadJournal(ctx, conn, called); err != nil || !*update.Changed {
		t.Fatalf("download progress: %+v %v", update, err)
	}
	called.Progress = json.RawMessage(`{"done":1,"total":2,"phase":"image-download","url":"http://example.test/x"}`)
	_, err = imageDownloadJournal(ctx, conn, called)
	checkDesktopFailure(t, err, 400)
	cancelled, err := Schedule(ctx, conn, QueueRequest{TaskID: id, Operation: "cancel", Requester: first.Actor})
	if err != nil || !cancelled {
		t.Fatalf("cancel request: %v %v", cancelled, err)
	}
	called.Progress = nil
	called.Event, called.Cancelled, called.Entered = "fail", true, true
	if terminal, err := imageDownloadJournal(ctx, conn, called); err != nil || !*terminal.Changed {
		t.Fatalf("terminal cancellation: %+v %v", terminal, err)
	}
	matches, err := imageDownloadJournal(ctx, conn, imageDownloadRequest{
		Action: "matches", Actor: first.Actor, Digests: []string{digest},
	})
	if err != nil || matches.Matches == nil || len(*matches.Matches) != 0 {
		t.Fatalf("cancelled import was reusable under a new request: %+v %v", matches, err)
	}
}
