//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"

	_ "modernc.org/sqlite"
)

func desktopFixture(t *testing.T) (*sql.Conn, desktopAdmission) {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	for _, statement := range []string{
		"PRAGMA foreign_keys=ON",
		"CREATE TABLE boards(serial TEXT PRIMARY KEY)",
		"CREATE TABLE connection_identities(connection_id TEXT PRIMARY KEY,serial TEXT NOT NULL REFERENCES boards(serial))",
		"CREATE TABLE identity_conflicts(serial TEXT PRIMARY KEY)",
		"CREATE TABLE events(id INTEGER PRIMARY KEY,serial,ts,actor,action,detail)",
		"CREATE TABLE tasks(id TEXT PRIMARY KEY,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)",
		stationdb.CommandStepsTable,
		stationdb.ChannelOwnersTable,
		stationdb.LinkLeasesTable,
		stationdb.LinkRequestsTable,
		"CREATE TABLE managed_ports(path TEXT PRIMARY KEY,id TEXT UNIQUE NOT NULL,connection_id TEXT UNIQUE NOT NULL)",
		"CREATE TABLE IF NOT EXISTS task_cancellations(task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE, requested_at REAL NOT NULL)",
		"CREATE TABLE task_targets(task_id REFERENCES tasks(id),serial,connection_id,PRIMARY KEY(task_id,serial,connection_id))",
		"CREATE TABLE flash_requests(actor,request_id,input_digest,task_id REFERENCES tasks(id),PRIMARY KEY(actor,request_id))",
		"CREATE TABLE flash_resource_holds(resource PRIMARY KEY,task_id REFERENCES tasks(id),state,updated)",
		"INSERT INTO boards VALUES('mock-board')",
		"INSERT INTO connection_identities VALUES('mock-connection','mock-board')",
	} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return conn, desktopAdmission{Actor: "web", ClientID: "owner-client", Serial: "mock-board",
		ConnectionID: "mock-connection", RequestID: "desktop-request-1", InputDigest: strings.Repeat("b", 64), Limit: 4}
}

func checkDesktopFailure(t *testing.T, err error, status int) {
	t.Helper()
	var failure *QueueFailure
	if !errors.As(err, &failure) || failure.Status != status {
		t.Fatalf("expected desktop failure status %d: %v", status, err)
	}
}

func TestDesktopSQLiteAcknowledgesAcceptanceAndOneIssuedTransition(t *testing.T) {
	conn, a := desktopFixture(t)
	accepted, err := acceptDesktop(t.Context(), conn, a)
	if err != nil || accepted.Replayed || !taskReceiptID.MatchString(accepted.TaskID) {
		t.Fatalf("unexpected acceptance: %+v, %v", accepted, err)
	}
	a.Active, a.Closing = a.Limit, true
	replayed, err := acceptDesktop(t.Context(), conn, a)
	if err != nil || replayed.TaskID != accepted.TaskID || !replayed.Replayed {
		t.Fatalf("original request could not replay while closing: %+v, %v", replayed, err)
	}
	a.InputDigest = strings.Repeat("c", 64)
	_, err = acceptDesktop(t.Context(), conn, a)
	checkDesktopFailure(t, err, 409)
	a.RequestID, a.Active, a.Closing = "desktop-unbound", 0, false
	a.ConnectionID = "different-connection"
	_, err = acceptDesktop(t.Context(), conn, a)
	checkDesktopFailure(t, err, 409)

	if changed, err := Schedule(t.Context(), conn, QueueRequest{TaskID: accepted.TaskID, Operation: "claim",
		TracksOutcome: true}); err != nil || !changed {
		t.Fatalf("could not claim accepted task: %v", err)
	}
	issue := desktopTransition{TaskID: accepted.TaskID, Event: "issue"}
	if changed, err := changeDesktop(t.Context(), conn, issue); err != nil || !changed {
		t.Fatalf("first dispatch did not persist: %v", err)
	}
	_, err = changeDesktop(t.Context(), conn, issue)
	checkDesktopFailure(t, err, 409)
	result := json.RawMessage(`{"session_id":"desktop-abc","action":"click","input_result":"sent","application_result":"observe-screen"}`)
	if changed, err := changeDesktop(t.Context(), conn, desktopTransition{
		TaskID: accepted.TaskID, Event: "complete", Result: result,
	}); err != nil || !changed {
		t.Fatalf("completion did not persist: %v", err)
	}
	var state, outcome, inputDigest string
	err = conn.QueryRowContext(t.Context(), `
		SELECT state,json_extract(result,'$._task_outcome'),input_digest
		FROM tasks JOIN flash_requests ON task_id=id WHERE id=?`, accepted.TaskID).Scan(&state, &outcome, &inputDigest)
	if err != nil || state != "completed" || outcome != "acknowledged" || inputDigest != strings.Repeat("b", 64) {
		t.Fatalf("wrong durable receipt: %s %s %s %v", state, outcome, inputDigest, err)
	}
}

func TestDesktopSQLiteRecoveryFencesOtherUnfinishedKinds(t *testing.T) {
	conn, a := desktopFixture(t)
	first, err := acceptDesktop(t.Context(), conn, a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(t.Context(), `
		INSERT INTO tasks (id,kind,actor,state,result) VALUES ('ordinary-task','flash','web','queued','{}')`); err != nil {
		t.Fatal(err)
	}
	n, err := RecoverDesktop(t.Context(), conn)
	checkDesktopFailure(t, err, 409)
	var state string
	if err := conn.QueryRowContext(t.Context(), "SELECT state FROM tasks WHERE id=?", first.TaskID).Scan(&state); err != nil ||
		state != "queued" || n != 0 {
		t.Fatalf("startup refusal changed recorded state: %q, %d, %v", state, n, err)
	}
	for _, statement := range []string{
		"UPDATE tasks SET state='interrupted' WHERE id='ordinary-task'",
		"INSERT INTO flash_resource_holds VALUES ('foreign','ordinary-task','active',0)",
	} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	n, err = RecoverDesktop(t.Context(), conn)
	if err != nil || n != 1 {
		t.Fatalf("desktop startup could not recover its pending task: %d %v", n, err)
	}
	var reason, outcome, foreignHold string
	err = conn.QueryRowContext(t.Context(), `
		SELECT state,error,json_extract(result,'$._task_outcome'),(SELECT state FROM flash_resource_holds WHERE resource='foreign')
		FROM tasks WHERE id=?`, first.TaskID).Scan(&state, &reason, &outcome, &foreignHold)
	if err != nil || state != "interrupted" || reason != interruptedReason || outcome != "not-issued" || foreignHold != "active" {
		t.Fatalf("unexpected recovery: %s %s %s %s %v", state, reason, outcome, foreignHold, err)
	}
}

func TestRegistryActorStoppedRequiresWorkerAndRecoveryClearance(t *testing.T) {
	conn, _ := desktopFixture(t)
	ctx := t.Context()
	steps := []struct {
		statement string
		stopped   bool
	}{
		{"INSERT INTO tasks (id,kind,actor,state,result) VALUES ('other','desktop-input','other','running','{}')", true},
		{"INSERT INTO tasks (id,kind,actor,state,result) VALUES ('target','desktop-input','revoked','running','{}')", false},
		{`UPDATE tasks SET state='interrupted',result='{"cleanup_confirmed":false}' WHERE id='target'`, false},
		{`UPDATE tasks SET result='{"cleanup_confirmed":false,"recovery_confirmation":{"confirmed_stopped":true}}' WHERE id='target'`, true},
		{"INSERT INTO tasks (id,kind,actor,state,result) VALUES ('old','flash','revoked','failed','{}')", true},
		{"INSERT INTO flash_resource_holds VALUES ('old-board','old','recovery',0)", false},
		{"DELETE FROM flash_resource_holds WHERE task_id='old'", true},
	}
	for _, step := range steps {
		if _, err := conn.ExecContext(ctx, step.statement); err != nil {
			t.Fatal(err)
		}
		if stopped, err := actorStopped(ctx, conn, "revoked"); err != nil || stopped != step.stopped {
			t.Fatalf("after %s: stopped = %v, %v; want %v", step.statement, stopped, err, step.stopped)
		}
	}
}
