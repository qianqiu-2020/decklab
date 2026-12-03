//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func boardLeaseFixture(t *testing.T) (*sql.Conn, boardLeaseRequest) {
	t.Helper()
	conn, board := desktopFixture(t)
	for _, stmt := range []string{
		"CREATE TABLE board_input_owners(serial PRIMARY KEY REFERENCES boards(serial),id,actor,client_id,generation,token_hash,state,expires,updated)",
		"CREATE TABLE events(serial,ts,actor,action,detail)",
		"CREATE TABLE task_board_targets(task_id REFERENCES tasks(id),serial REFERENCES boards(serial),PRIMARY KEY(task_id,serial))",
		"CREATE TABLE flash_targets(id PRIMARY KEY,serial REFERENCES boards(serial))",
		"CREATE TABLE task_flash_targets(task_id REFERENCES tasks(id),target_id REFERENCES flash_targets(id),PRIMARY KEY(task_id,target_id))",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	return conn, boardLeaseRequest{Action: "claim", Serial: board.Serial, ConnectionID: board.ConnectionID,
		Actor: board.Actor, ClientID: board.ClientID, TTL: 30}
}

func TestBoardLeasePersistsRecoveryAndAuditsWithoutProof(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	claimed, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || claimed.InputOwner == nil || claimed.ExecutionLease == nil || claimed.InputOwner.Generation != 1 {
		t.Fatalf("claim did not create a lease: %+v, %v", claimed.InputOwner, err)
	}
	proof := claimed.ExecutionLease
	var tokenHash string
	if err := conn.QueryRowContext(t.Context(), "SELECT token_hash FROM board_input_owners").Scan(&tokenHash); err != nil {
		t.Fatal(err)
	}
	hash := sha256.Sum256([]byte(proof.Token))
	if tokenHash != hex.EncodeToString(hash[:]) {
		t.Fatal("registry does not contain the hash of the issued proof")
	}
	req.Action, req.Proof = "check", proof
	req.ClientID = "different-page"
	_, err = mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
	req.ClientID = claimed.InputOwner.ClientID
	if _, err := mutateBoardLease(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.TTL = "renew", 60
	renewed, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || renewed.InputOwner == nil || renewed.InputOwner.Expires <= claimed.InputOwner.Expires ||
		renewed.ExecutionLease == nil || *renewed.ExecutionLease != *proof {
		t.Fatalf("renew did not extend original lease: %+v, %v", renewed.InputOwner, err)
	}
	if _, err := conn.ExecContext(t.Context(), "UPDATE board_input_owners SET expires=1"); err != nil {
		t.Fatal(err)
	}
	_, err = mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
	req.Action, req.Proof = "status", nil
	observed, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || observed.InputOwner == nil || observed.InputOwner.State != "recovery" || observed.ExecutionLease != nil {
		t.Fatalf("denied renewal lost the expired lease: %+v, %v", observed.InputOwner, err)
	}
	public, err := json.Marshal(observed)
	if err != nil || strings.Contains(string(public), proof.Token) || strings.Contains(string(public), tokenHash) {
		t.Fatal("public state revealed the private lease proof")
	}
	req.Action, req.Proof = "release", proof
	_, err = mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
	req.Stopped, req.Reason = true, "fixture confirmed original work stopped"
	if _, err := mutateBoardLease(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	var actions, details string
	if err := conn.QueryRowContext(t.Context(), `SELECT group_concat(action),group_concat(detail)
		FROM (SELECT action,detail FROM events ORDER BY rowid)`).
		Scan(&actions, &details); err != nil {
		t.Fatal(err)
	}
	if actions != "input-claim-board,input-release-board" || strings.Contains(details, proof.Token) {
		t.Fatal("lease audit does not describe claim and release without disclosing the proof")
	}
	req.Action, req.Proof = "claim", nil
	next, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || next.InputOwner == nil || next.InputOwner.Generation != 2 {
		t.Fatalf("new lease did not advance generation: %+v, %v", next.InputOwner, err)
	}
}

func TestBoardLeaseRefusesResolvedPendingTaskAndUnboundRecovery(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	for _, stmt := range []string{
		"INSERT INTO tasks(id,kind,state) VALUES ('pending','identify','queued')",
		"INSERT INTO task_targets VALUES ('pending','','mock-connection')",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, err := mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
	for _, stmt := range []string{
		"UPDATE tasks SET state='interrupted' WHERE id='pending'",
		"INSERT INTO flash_targets VALUES ('unbound',NULL)",
		"INSERT INTO task_flash_targets VALUES ('pending','unbound')",
		"INSERT INTO flash_resource_holds VALUES ('flash-target:unbound','pending','recovery',1)",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	_, err = mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 423)
	var count int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM board_input_owners").Scan(&count); err != nil || count != 0 {
		t.Fatalf("denied lease produced a lease row: %d, %v", count, err)
	}
}

func TestBoardLeaseAndClaimAuditRollBackTogether(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	if _, err := conn.ExecContext(t.Context(), `CREATE TRIGGER fail_audit BEFORE INSERT ON events
		BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	if reply, err := mutateBoardLease(t.Context(), conn, req); err == nil || reply.ExecutionLease != nil {
		t.Fatal("claim acknowledged a failed audit write")
	}
	var count int
	if err := conn.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM board_input_owners").Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed audit left a lease row: %d, %v", count, err)
	}
}
