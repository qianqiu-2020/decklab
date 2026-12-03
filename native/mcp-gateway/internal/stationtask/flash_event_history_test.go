//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"testing"
)

func TestFlashEventHistoryUsesOriginalTaskScopeAndCursor(t *testing.T) {
	ctx := t.Context()
	db, fixture := flashPrepareFixture(t)
	const originalActor = "fixture-original-actor"
	connection := "fixture-connection"
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO tasks VALUES(?,'flash',?,'','completed','{}','{}','',1,1,0)`, []any{fixture.TaskID, originalActor}},
		{`INSERT INTO flash_details VALUES(?,?,105)`, []any{fixture.TaskID, `{"operation":"storage-inventory"}`}},
		{`INSERT INTO task_board_targets VALUES(?,?)`, []any{fixture.TaskID, fixture.Serial}},
		{`INSERT INTO task_flash_targets VALUES(?,?,?)`, []any{fixture.TaskID, fixture.TargetID, fixture.Generation}},
		{`INSERT INTO task_targets VALUES(?,?,?)`, []any{fixture.TaskID, fixture.Serial, connection}},
		{`WITH RECURSIVE cursors(i) AS (VALUES(4) UNION ALL SELECT i+1 FROM cursors WHERE i<105)
			INSERT INTO flash_events SELECT ?,i,'{"event":"command","cursor":0}' FROM cursors`, []any{fixture.TaskID}},
	} {
		if _, err := db.ExecContext(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	after := int64(0)
	scope := ReceiptQuery{Actor: originalActor, TaskID: &fixture.TaskID, Serial: &fixture.Serial,
		TargetID: &fixture.TargetID, FlashEventsAfter: &after}
	first := ReadReceipt(ctx, db, scope)
	if first.Status != 200 || first.FlashEvents == nil || !first.FlashEvents.Gap || !first.FlashEvents.More ||
		first.FlashEvents.Next != 103 || len(first.FlashEvents.Events) != 100 {
		t.Fatalf("unexpected first flash event page: %+v", first)
	}
	var event struct {
		Cursor int64 `json:"cursor"`
	}
	if err := json.Unmarshal(first.FlashEvents.Events[0], &event); err != nil || event.Cursor != 4 {
		t.Fatalf("original archive cursor not projected: %+v, %v", event, err)
	}
	after = first.FlashEvents.Next
	second := ReadReceipt(ctx, db, scope)
	if second.Status != 200 || second.FlashEvents == nil || second.FlashEvents.Gap || second.FlashEvents.More ||
		second.FlashEvents.Next != 105 || len(second.FlashEvents.Events) != 2 {
		t.Fatalf("unexpected second flash event page: %+v", second)
	}
	wrongSerial, wrongTarget := "other-board", "other-target"
	for _, denied := range []ReceiptQuery{
		{Actor: "foreign-actor", TaskID: &fixture.TaskID, Serial: &fixture.Serial, FlashEventsAfter: &after},
		{Actor: originalActor, TaskID: &fixture.TaskID, Serial: &wrongSerial, FlashEventsAfter: &after},
		{Actor: originalActor, TaskID: &fixture.TaskID, TargetID: &wrongTarget, FlashEventsAfter: &after},
		{Actor: originalActor, TaskID: &fixture.TaskID, ConnectionID: &connection, FlashEventsAfter: &after},
	} {
		if rejected := ReadReceipt(ctx, db, denied); rejected.Status != 404 || rejected.FlashEvents != nil {
			t.Fatalf("scope received archived flash events: %+v, %+v", denied, rejected)
		}
	}
}
