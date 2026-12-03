//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTransferAdmissionChecksBothAttachmentsBeforeDispatch(t *testing.T) {
	conn, board := boardJournalFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		"CREATE TABLE sessions (status TEXT, completed INTEGER, ended REAL)",
		"INSERT INTO boards (serial) VALUES ('copy-fixture')",
		"INSERT INTO connection_identities VALUES ('copy-connection','copy-fixture')",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	requestID, digest := "copy-fixture", strings.Repeat("a", 64)
	admission := transferAdmission{Kind: "file-copy", Actor: board.Actor, ClientID: board.ClientID,
		Targets:   []transferTarget{{board.Serial, board.ConnectionID}, {"copy-fixture", "copy-connection"}},
		RequestID: &requestID, InputDigest: &digest, Limit: 4}
	bad := admission
	bad.Targets = []transferTarget{admission.Targets[0], {"copy-fixture", "another-connection"}}
	_, err := acceptTransfer(ctx, conn, bad)
	checkDesktopFailure(t, err, 409)
	accepted, err := acceptTransfer(ctx, conn, admission)
	if err != nil || accepted.Replayed || !taskReceiptID.MatchString(accepted.TaskID) {
		t.Fatalf("accept: %+v %v", accepted, err)
	}
	if replay, err := acceptTransfer(ctx, conn, admission); err != nil || !replay.Replayed || replay.TaskID != accepted.TaskID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if ok, err := Schedule(ctx, conn, QueueRequest{TaskID: accepted.TaskID, Operation: "claim", TracksOutcome: true}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if _, err := conn.ExecContext(ctx, "DELETE FROM connection_identities WHERE connection_id='copy-connection'"); err != nil {
		t.Fatal(err)
	}
	issue := transferTransition{desktopTransition: desktopTransition{TaskID: accepted.TaskID, Event: "issue"}}
	_, err = changeTransfer(ctx, conn, issue)
	checkDesktopFailure(t, err, 409)
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES ('copy-connection','copy-fixture')"); err != nil {
		t.Fatal(err)
	}
	if ok, err := changeTransfer(ctx, conn, issue); err != nil || !ok {
		t.Fatalf("issue: %v %v", ok, err)
	}
	_, err = changeTransfer(ctx, conn, issue)
	checkDesktopFailure(t, err, 409)
	count, err := RecoverStation(ctx, conn)
	if count != 1 || err != nil {
		t.Fatalf("recover: %d %v", count, err)
	}
	var state, outcome string
	if err := conn.QueryRowContext(ctx, "SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?",
		accepted.TaskID).Scan(&state, &outcome); err != nil || state != "interrupted" || outcome != "unknown" {
		t.Fatalf("interrupted receipt: %s %s %v", state, outcome, err)
	}
}

func TestTransferProgressRejectsUnknownFieldsAndWrongTargets(t *testing.T) {
	progress := `{"done":0,"total":0,"phase":"completed","channel":"adb","transfer":{"direction":"upload",
		"source":{"kind":"host","name":"fixture","state":"complete","bytes":0,"verified_bytes":0},
		"destination":{"kind":"board","device":"fixture","serial":"SERIAL","connection_id":"connection",
			"path":"/target","channel":"adb","state":"complete","bytes":0,"verified_bytes":0,"attempted_bytes":0},
		"total_bytes":0,"stages":[{"phase":"completed","at":3}],"sha256":"` + strings.Repeat("a", 64) + `"}}`
	targets := []transferTarget{{"SERIAL", "connection"}}
	if !validateTransferProgress(json.RawMessage(progress), "file-upload", targets) {
		t.Fatal("valid 0-byte progress was rejected")
	}
	for _, invalid := range []string{
		strings.Replace(progress, `"sha256"`, `"SHA256"`, 1),
		strings.Replace(progress, `"sha256"`, `"password":"placeholder","sha256"`, 1),
		strings.Replace(progress, `"serial":"SERIAL"`, `"serial":"OTHER"`, 1),
		strings.Replace(progress, `"done":0`, `"done":1`, 1),
		strings.Replace(progress, `"attempted_bytes":0`, `"attempted_bytes":null`, 1),
	} {
		if validateTransferProgress(json.RawMessage(invalid), "file-upload", targets) {
			t.Fatalf("unexpectedly accepted %s", invalid)
		}
	}
}
