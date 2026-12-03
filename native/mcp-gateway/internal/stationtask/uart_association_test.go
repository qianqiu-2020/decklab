//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestUARTAssociationVerifiesArchiveRevisionAndCommitsWithAudit(t *testing.T) {
	conn, admission, transition := pendingUARTIdentifyFixture(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	addUARTIdentityRegistryColumns(t, conn)
	exec("ALTER TABLE connection_identities ADD COLUMN identified REAL")
	exec("ALTER TABLE identity_conflicts ADD COLUMN detected REAL")
	exec("CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)")
	exec(`INSERT INTO boards(serial,label,info) VALUES('fixture-archive','retained-label','{"serial":"fixture-archive"}')`)
	exec("INSERT INTO identity_conflicts VALUES('fixture-archive',1)")
	original := transition.TaskID
	start := json.RawMessage(`{"phase":"checking-probe-settings","done":0,"total":1,
		"stages":[{"phase":"checking-probe-settings","at_ms":1}]}`)
	framed := json.RawMessage(`{"phase":"applying-probe-result","done":0,"total":1,
		"stages":[{"phase":"reading-probe-result","at_ms":2},{"phase":"applying-probe-result","at_ms":3}]}`)
	advance := func(event string, progress, result json.RawMessage) {
		t.Helper()
		transition.Event, transition.Progress, transition.Result = event, progress, result
		if changed, err := changeBoard(ctx, conn, transition); err != nil || !changed {
			t.Fatalf("could not advance association %s: %t %v", event, changed, err)
		}
	}
	offer := uartAssociationOffer{Nonce: strings.Repeat("c", 48), Serial: "fixture-archive",
		Label: "retained-label", LastSeen: 1, Conflict: 1, Expires: desktopJournalTime() + 600,
		Connection: admission.ConnectionID}
	document, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	advance("update", framed, nil)
	advance("association-offer", nil, document)
	advance("fail", nil, nil)
	admission.RequestID = "fixture-confirm-association"
	admission.Association = &uartAssociationRequest{Nonce: offer.Nonce, Serial: offer.Serial, Reason: "fixture checked"}
	otherPage := admission
	otherPage.ClientID = "another-page"
	_, err = acceptBoard(ctx, conn, otherPage)
	checkDesktopFailure(t, err, 409)
	exec("UPDATE boards SET info='{\"serial\":\"fixture-archive\",\"sshd\":\"changed\"}' WHERE serial='fixture-archive'")
	_, err = acceptBoard(ctx, conn, admission)
	checkDesktopFailure(t, err, 409)
	exec("UPDATE boards SET info='{\"serial\":\"fixture-archive\"}' WHERE serial='fixture-archive'")
	transition.TaskID = claimBoardJournalTask(t, conn, admission)
	advance("update", start, nil)
	advance("issue", nil, nil)
	advance("update", framed, nil)
	bind := boardIdentityRequest{Action: "bind-uart-identify", IdentifyTaskID: transition.TaskID,
		Serial: offer.Serial, Info: json.RawMessage(`{"serial":"fixture-archive","hostname":"detected"}`),
		ConnectionID: &admission.ConnectionID, Path: admission.Identify.Path, Device: admission.Identify.Device,
		ConflictResolution: &boardConflictResolution{Serial: offer.Serial, Actor: "web", DetectedAt: 1,
			Reason: admission.Association.Reason}}
	exec(`CREATE TRIGGER fail_identified BEFORE INSERT ON events WHEN NEW.action='identified'
		BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`)
	if _, err := mutateBoardIdentity(ctx, conn, bind); err == nil {
		t.Fatal("an association committed without its audit")
	}
	var conflicts, links, audits int
	err = conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM identity_conflicts WHERE serial=?),
		(SELECT count(*) FROM connection_identities WHERE connection_id=?),
		(SELECT count(*) FROM events WHERE action='identity-conflict-resolved')`,
		offer.Serial, admission.ConnectionID).Scan(&conflicts, &links, &audits)
	if err != nil || conflicts != 1 || links != 0 || audits != 0 {
		t.Fatalf("the failed transaction changed the original archive: %d %d %d %v", conflicts, links, audits, err)
	}
	exec("DROP TRIGGER fail_identified")
	reply, err := mutateBoardIdentity(ctx, conn, bind)
	if err != nil || reply.Board == nil || reply.Board.Label != offer.Label {
		t.Fatalf("could not bind the verified archive: %+v %v", reply, err)
	}
	var sourceTask, state, outcome string
	err = conn.QueryRowContext(ctx, `SELECT t.state,json_extract(t.result,'$._task_outcome'),
		json_extract(d.document,'$.identity_association.offer_task_id')
		FROM tasks t JOIN flash_details d ON t.id=d.task_id WHERE t.id=?`, transition.TaskID).
		Scan(&state, &outcome, &sourceTask)
	if err != nil || state != "running" || outcome != "observed" || sourceTask != original {
		t.Fatalf("association lost its original offer receipt: %s %s %s %v", state, outcome, sourceTask, err)
	}
}
