//go:build decklab_registry_slice

package stationtask

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationlease"
)

func TestFleetClaimReplaysOnlyTheOriginalLiveLease(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, `CREATE TABLE fleet_claims(
		id TEXT PRIMARY KEY, serial TEXT NOT NULL, connection_id TEXT NOT NULL, actor TEXT NOT NULL, generation INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	req.Actor = "fleet/fixture/allocation"
	grant := stationlease.Allocation{ID: strings.Repeat("b", 32), Token: strings.Repeat("t", 43),
		ExpiresBefore: int64(desktopJournalTime()) - 1}
	req.FleetClaim = &grant
	_, err := mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	grant.ExpiresBefore = int64(desktopJournalTime()) + 45
	req.LocalBusy = true
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	req.LocalBusy = false
	issued, err := mutateBoardLease(ctx, conn, req)
	if err != nil || issued.ExecutionLease == nil || issued.InputOwner == nil ||
		issued.ExecutionLease.ID != grant.ID || issued.ExecutionLease.Token != grant.Token ||
		issued.InputOwner.Expires > float64(grant.ExpiresBefore) {
		t.Fatalf("unexpected fleet claim: %+v %v", issued, err)
	}
	req.LocalBusy = true
	replayed, err := mutateBoardLease(ctx, conn, req)
	if err != nil || replayed.ExecutionLease == nil || replayed.InputOwner == nil ||
		*replayed.ExecutionLease != *issued.ExecutionLease || *replayed.InputOwner != *issued.InputOwner {
		t.Fatalf("exact replay must keep the original receipt: %+v %v", replayed, err)
	}
	req.LocalBusy = false
	for _, change := range []func(*boardLeaseRequest){
		func(retry *boardLeaseRequest) { retry.ConnectionID = "replacement" },
		func(retry *boardLeaseRequest) { retry.Actor = "fleet/other/allocation" },
		func(retry *boardLeaseRequest) { retry.FleetClaim.Token = strings.Repeat("x", 43) },
	} {
		retry, copy := req, grant
		retry.FleetClaim = &copy
		change(&retry)
		_, err := mutateBoardLease(ctx, conn, retry)
		checkDesktopFailure(t, err, 423)
	}
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: req.Serial,
		Actor: req.Actor, Proof: issued.ExecutionLease}); err != nil {
		t.Fatal(err)
	}
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	var allocationID, hash string
	var claims int
	if err := conn.QueryRowContext(ctx, "SELECT id FROM fleet_claims").Scan(&allocationID); err != nil ||
		allocationID != grant.ID {
		t.Fatalf("original allocation was lost on release: %s %v", allocationID, err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT token_hash FROM board_input_owners").Scan(&hash); err != nil ||
		len(hash) != 64 || hash == grant.Token {
		t.Fatalf("the claim did not store a credential hash: %v", err)
	}
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE action='input-claim-board'").Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("expected one durable claim event: %d %v", claims, err)
	}
}

func boardLeaseFixture(t *testing.T) (*sql.Conn, boardLeaseRequest) {
	t.Helper()
	conn, board := desktopFixture(t)
	for _, stmt := range []string{
		"CREATE TABLE board_input_owners(serial PRIMARY KEY REFERENCES boards(serial),id,actor,client_id,generation,token_hash,state,expires,updated)",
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

func TestTitanXPCRoundUsesOriginalBoardLeaseOnce(t *testing.T) {
	conn, claim := boardLeaseFixture(t)
	ctx := t.Context()
	claim.Actor = "shared-agent/0123456789abcdef"
	acquire := func() *boardLeaseProof {
		got, err := mutateBoardLease(ctx, conn, claim)
		if err != nil || got.ExecutionLease == nil {
			t.Fatal("claim", err)
		}
		return got.ExecutionLease
	}
	round := &PCRound{Origin: strings.Repeat("f", 64), PlanID: 42, JobID: "42_1", CaseRef: "123", CaseCode: "TC-1", Round: 1, Digest: strings.Repeat("a", 64)}
	req := boardLeaseRequest{Action: "titanx-pc-round", Serial: claim.Serial, ConnectionID: claim.ConnectionID, Actor: claim.Actor, Proof: acquire(), PCRound: round}
	for _, change := range []func(*boardLeaseRequest){
		func(q *boardLeaseRequest) { q.Actor = "shared-agent/ffffffffffffffff" },
		func(q *boardLeaseRequest) { q.ConnectionID = "previous-attachment" },
		func(q *boardLeaseRequest) { q.Proof = nil },
		func(q *boardLeaseRequest) { q.PCRound = nil },
		func(q *boardLeaseRequest) { q.Action = "check" },
	} {
		bad := req
		change(&bad)
		if _, err := mutateBoardLease(ctx, conn, bad); err == nil {
			t.Fatal("unexpected PC round approval")
		}
	}
	if _, err := mutateBoardLease(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	evidence := titanxEvidenceRequest{Action: "target", Serial: claim.Serial, Origin: round.Origin, PlanID: round.PlanID,
		JobID: round.JobID, CaseRef: round.CaseRef, CaseCode: round.CaseCode, Round: round.Round}
	if got, err := readTitanxEvidence(ctx, conn, evidence); err != nil || got.Target != "pc" {
		t.Fatal("missing original execution target", got, err)
	}
	for _, change := range []func(*titanxEvidenceRequest){
		func(q *titanxEvidenceRequest) { q.Origin = strings.Repeat("b", 64) },
		func(q *titanxEvidenceRequest) { q.Serial = "OTHER" },
		func(q *titanxEvidenceRequest) { q.JobID = "42_2" },
		func(q *titanxEvidenceRequest) { q.CaseRef = "124" },
		func(q *titanxEvidenceRequest) { q.CaseCode = "TC" },
		func(q *titanxEvidenceRequest) { q.Round++ },
	} {
		other := evidence
		change(&other)
		if got, err := readTitanxEvidence(ctx, conn, other); err != nil || got.Target != "" {
			t.Fatal("wrong scope for execution target", got, err)
		}
	}
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "release", Serial: claim.Serial, Actor: claim.Actor, Proof: req.Proof}); err != nil {
		t.Fatal(err)
	}
	req.Proof = acquire()
	round.Digest = strings.Repeat("b", 64)
	_, err := mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	round.Round++
	if _, err := mutateBoardLease(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{101, 500, 1000} {
		round.Round = n
		if _, err := mutateBoardLease(ctx, conn, req); err != nil {
			t.Fatal(n, err)
		}
		if _, err := mutateBoardLease(ctx, conn, req); err == nil {
			t.Fatal("reused round", n)
		}
	}
	round.Round = 1001
	if _, err := mutateBoardLease(ctx, conn, req); err == nil {
		t.Fatal("authorized out-of-range round")
	}
	round.Round = 3
	result, _ := json.Marshal(map[string]any{"platform_origin": round.Origin, "platform_task_id": round.PlanID})
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks(id,kind,state,result) VALUES('local','team-plan','cancelled',?)", string(result)); err != nil {
		t.Fatal(err)
	}
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	var count int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE action='titanx-pc-round'").Scan(&count); err != nil || count != 5 {
		t.Fatal(err, count)
	}
}

func TestSerialAccessRechecksIdleHolds(t *testing.T) {
	conn, claim := boardLeaseFixture(t)
	ctx := t.Context()
	req := boardLeaseRequest{Action: "serial-access", Actor: "service", Serial: claim.Serial}
	if _, err := mutateBoardLease(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks(id,kind,state) VALUES('held','serial-command','interrupted')"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,'held','recovery',1)", "board:"+claim.Serial); err != nil {
		t.Fatal(err)
	}
	_, err := mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	if _, err = conn.ExecContext(ctx, "DROP TABLE flash_resource_holds"); err != nil {
		t.Fatal(err)
	}
	if _, err = mutateBoardLease(ctx, conn, req); err == nil {
		t.Fatal("unavailable holds treated as idle")
	}
}

func TestSerialWriteAccessChecksCurrentAttachmentHoldAndLease(t *testing.T) {
	conn, claim := boardLeaseFixture(t)
	ctx := t.Context()
	claim.ConnectionID = strings.Repeat("a", 24)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE connection_identities SET connection_id=?", claim.ConnectionID)
	exec("CREATE TABLE flash_details(task_id TEXT PRIMARY KEY, document TEXT)")
	request := boardLeaseRequest{Action: "serial-write-access", Actor: "web", Serial: claim.Serial,
		ClientID: claim.ClientID, ConnectionID: claim.ConnectionID, UARTPath: "usb-board-fixture"}
	if reply, err := mutateBoardLease(ctx, conn, request); err != nil || reply.InputOwner != nil {
		t.Fatalf("an idle attachment requires no lease: %+v %v", reply, err)
	}
	stale := request
	stale.ConnectionID = strings.Repeat("b", 24)
	// PTY and desktop use the same remote check. A stale connection must
	// produce the same board identity error with or without a lease.
	checkChanged := func(proof *boardLeaseProof) {
		t.Helper()
		for _, action := range []string{"serial-write-access", "remote-input"} {
			changed := stale
			changed.Action, changed.Proof = action, proof
			if action == "remote-input" {
				changed.UARTPath = ""
			}
			_, err := mutateBoardLease(ctx, conn, changed)
			checkDesktopFailure(t, err, 409)
			if err.Error() != "board connection identity changed" {
				t.Fatalf("%s misreported the changed connection: %v", action, err)
			}
		}
	}
	checkChanged(nil)
	exec("INSERT INTO tasks(id,kind,state) VALUES('rescue-hold',?,'interrupted')", serialRescueKind)
	physicalResource := (uartIdentifyAttachment{Path: request.UARTPath}).pathResource()
	exec("INSERT INTO flash_resource_holds VALUES(?, 'rescue-hold', 'recovery', 1)", physicalResource)
	_, err := mutateBoardLease(ctx, conn, request)
	if err == nil || err.Error() != "pending UART is reserved for slot identification" {
		t.Fatalf("UART path hold was ignored without a lease: %v", err)
	}
	exec("DELETE FROM flash_resource_holds")
	issued, err := mutateBoardLease(ctx, conn, claim)
	if err != nil || issued.ExecutionLease == nil {
		t.Fatalf("claim did not create a lease: %v", err)
	}
	_, err = mutateBoardLease(ctx, conn, request)
	checkDesktopFailure(t, err, 423)
	request.Proof = issued.ExecutionLease
	if _, err := mutateBoardLease(ctx, conn, request); err != nil {
		t.Fatal(err)
	}
	checkChanged(issued.ExecutionLease)
	other := request
	other.ClientID = "another-page"
	_, err = mutateBoardLease(ctx, conn, other)
	checkDesktopFailure(t, err, 423)
	other = request
	other.TaskID = strings.Repeat("b", 24)
	_, err = mutateBoardLease(ctx, conn, other)
	checkDesktopFailure(t, err, 400)
	exec("INSERT INTO flash_resource_holds VALUES(?, 'rescue-hold', 'recovery', 1)", physicalResource)
	_, err = mutateBoardLease(ctx, conn, request)
	if err == nil || err.Error() != "pending UART is reserved for slot identification" {
		t.Fatalf("UART path hold was lost: %v", err)
	}
	exec("DELETE FROM flash_resource_holds")
	exec("INSERT INTO flash_resource_holds VALUES(?, 'rescue-hold', 'recovery', 1)", "board:"+claim.Serial)
	_, err = mutateBoardLease(ctx, conn, request)
	if err == nil || err.Error() != "board operation or recovery hold is active" {
		t.Fatalf("board hold was lost: %v", err)
	}
	exec("DELETE FROM flash_resource_holds")
	exec("INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,1,'web','serial-attachment-retired',?)",
		request.Serial, request.ConnectionID)
	connectionReply, err := mutateBoardLease(ctx, conn, request)
	checkDesktopFailure(t, err, 409)
	if connectionReply.InputOwner != nil {
		t.Fatal("retired attachment returned an authorized owner")
	}
	exec("DELETE FROM events WHERE action='serial-attachment-retired'")
	exec("UPDATE board_input_owners SET expires=1")
	_, err = mutateBoardLease(ctx, conn, request)
	checkDesktopFailure(t, err, 423)
	var state string
	if err := conn.QueryRowContext(ctx, "SELECT state FROM board_input_owners").Scan(&state); err != nil || state != "recovery" {
		t.Fatalf("expired lease was not fenced: %q, %v", state, err)
	}
	exec("UPDATE board_input_owners SET state='released'")
	request.Proof = nil
	if reply, err := mutateBoardLease(ctx, conn, request); err != nil || reply.InputOwner != nil {
		t.Fatalf("a released lease must not prevent writes: %+v %v", reply, err)
	}
}

func TestBoardLeaseForRegisteredRedfishDoesNotInventUARTAttachment(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	if _, err := conn.ExecContext(t.Context(), "ALTER TABLE boards ADD COLUMN info TEXT"); err != nil {
		t.Fatal(err)
	}
	identity := `{"serial_source":"redfish","identity_status":"confirmed","management_id":"redfish:fixture-asset"}`
	if _, err := conn.ExecContext(t.Context(), "UPDATE boards SET info=? WHERE serial=?", identity, req.Serial); err != nil {
		t.Fatal(err)
	}
	req.ConnectionID = "offline-view-fixture"
	_, err := mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 409)
	req.ManagementID = "redfish:another-fixture"
	_, err = mutateBoardLease(t.Context(), conn, req)
	checkDesktopFailure(t, err, 409)
	req.ManagementID = "redfish:fixture-asset"
	lease, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || lease.InputOwner == nil || lease.InputOwner.Serial != req.Serial || lease.ExecutionLease == nil {
		t.Fatalf("Redfish lease did not bind the registered identity: %+v %v", lease.InputOwner, err)
	}
	var fabricated int
	if err := conn.QueryRowContext(t.Context(), "SELECT count(*) FROM connection_identities WHERE connection_id=?",
		req.ConnectionID).Scan(&fabricated); err != nil || fabricated != 0 {
		t.Fatalf("Redfish lease fabricated a UART attachment: %d %v", fabricated, err)
	}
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
	if actions != "input-claim-board,input-expired,input-release-board" || strings.Contains(details, proof.Token) {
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

func TestFenceBoardActorKeepsGenerationAndAuditsOnce(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	ctx := t.Context()
	req.Actor = "shared-agent/" + strings.Repeat("a", 16)
	claim, err := mutateBoardLease(ctx, conn, req)
	if err != nil || claim.ExecutionLease == nil {
		t.Fatalf("claim failed: %v", err)
	}
	for _, statement := range []string{
		"INSERT INTO boards VALUES('other-board')",
		"INSERT INTO connection_identities VALUES('other-connection','other-board')",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	other := req
	other.Serial, other.ConnectionID, other.Actor = "other-board", "other-connection", "web"
	if _, err := mutateBoardLease(ctx, conn, other); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE TRIGGER fail_fence BEFORE UPDATE ON board_input_owners
		BEGIN SELECT RAISE(ABORT,'fixture update failure'); END`); err != nil {
		t.Fatal(err)
	}
	if changed, err := fenceBoardActor(ctx, conn, req.Actor); err == nil || changed {
		t.Fatalf("failed lease fence was acknowledged: %v %v", changed, err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TRIGGER fail_fence"); err != nil {
		t.Fatal(err)
	}
	_, err = fenceBoardActor(ctx, conn, "web")
	checkDesktopFailure(t, err, 400)
	for _, want := range []bool{true, false} {
		if changed, err := fenceBoardActor(ctx, conn, req.Actor); err != nil || changed != want {
			t.Fatalf("fence result: %v, want %v, error %v", changed, want, err)
		}
	}
	req.Action, req.Proof = "renew", claim.ExecutionLease
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	req.Action, req.Proof = "status", nil
	status, err := mutateBoardLease(ctx, conn, req)
	if err != nil || status.InputOwner == nil || status.InputOwner.State != "recovery" ||
		status.InputOwner.ID != claim.InputOwner.ID || status.InputOwner.Generation != claim.InputOwner.Generation {
		t.Fatalf("fence lost original lease: %+v %v", status.InputOwner, err)
	}
	other.Action = "status"
	status, err = mutateBoardLease(ctx, conn, other)
	if err != nil || status.InputOwner == nil || status.InputOwner.State != "active" {
		t.Fatalf("fence affected another actor: %+v %v", status.InputOwner, err)
	}
	var count int
	var serial, actor, detail string
	if err := conn.QueryRowContext(ctx, `SELECT count(*),serial,actor,detail FROM events WHERE action='agent-revoke'`).
		Scan(&count, &serial, &actor, &detail); err != nil || count != 1 || serial != req.Serial ||
		actor != "service" || detail != req.Actor {
		t.Fatalf("expected one original revocation audit: %d %s %s %s %v", count, serial, actor, detail, err)
	}
}

func TestRecoverBoardLeaseFencesBeforeIdleAndReleaseAudit(t *testing.T) {
	conn, claim := boardLeaseFixture(t)
	ctx := t.Context()
	claim.Actor = "shared-agent/" + strings.Repeat("a", 16)
	original, err := mutateBoardLease(ctx, conn, claim)
	if err != nil || original.ExecutionLease == nil {
		t.Fatalf("claim failed: %v", err)
	}
	req := boardLeaseRequest{Action: "recover", Serial: claim.Serial, Actor: "web",
		ExpectedGeneration: original.InputOwner.Generation, Stopped: true, Reason: "physical operation stopped"}
	invalid := req
	invalid.Actor = claim.Actor
	_, err = mutateBoardLease(ctx, conn, invalid)
	checkDesktopFailure(t, err, 403)
	for _, edit := range []func(*boardLeaseRequest){
		func(req *boardLeaseRequest) { req.Stopped = false },
		func(req *boardLeaseRequest) { req.ExpectedGeneration = 0 },
		func(req *boardLeaseRequest) { req.Reason = " " },
		func(req *boardLeaseRequest) { req.Reason = strings.Repeat("a", 2049) },
		func(req *boardLeaseRequest) { req.Proof = original.ExecutionLease },
	} {
		invalid = req
		edit(&invalid)
		_, err := mutateBoardLease(ctx, conn, invalid)
		checkDesktopFailure(t, err, 400)
	}
	invalid = req
	invalid.ExpectedGeneration++
	_, err = mutateBoardLease(ctx, conn, invalid)
	checkDesktopFailure(t, err, 423)
	status := func(want string) {
		t.Helper()
		observed, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "status", Serial: claim.Serial, Actor: "web"})
		if err != nil || observed.InputOwner == nil || observed.InputOwner.State != want ||
			observed.InputOwner.ID != original.InputOwner.ID || observed.InputOwner.Generation != req.ExpectedGeneration {
			t.Fatalf("lease status %+v, expected original %s lease: %v", observed.InputOwner, want, err)
		}
	}
	status("active")
	localBusy := req
	localBusy.LocalBusy = true
	_, err = mutateBoardLease(ctx, conn, localBusy)
	checkDesktopFailure(t, err, 423)
	status("recovery")
	for _, statement := range []string{
		"INSERT INTO tasks(id,kind,state) VALUES ('pending','identify','running')",
		"INSERT INTO task_targets VALUES ('pending','','mock-connection')",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	status("recovery")
	for _, statement := range []string{
		"UPDATE tasks SET state='interrupted' WHERE id='pending'",
		"INSERT INTO flash_resource_holds VALUES ('board:mock-board','pending','recovery',1)",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	status("recovery")
	for _, statement := range []string{
		"DELETE FROM flash_resource_holds",
		`CREATE TRIGGER fail_release_audit BEFORE INSERT ON events
			WHEN new.action='input-release-board' BEGIN SELECT RAISE(ABORT,'fixture audit failure'); END`,
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := mutateBoardLease(ctx, conn, req); err == nil {
		t.Fatal("recover acknowledged a failed audit write")
	}
	status("recovery")
	if _, err := conn.ExecContext(ctx, "DROP TRIGGER fail_release_audit"); err != nil {
		t.Fatal(err)
	}
	reply, err := mutateBoardLease(ctx, conn, req)
	if err != nil || reply.InputOwner != nil || reply.ExecutionLease != nil {
		t.Fatalf("recovery did not release the lease: %+v, %v", reply.InputOwner, err)
	}
	_, err = mutateBoardLease(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	var count int
	var actor, detail string
	if err := conn.QueryRowContext(ctx, "SELECT count(*),actor,detail FROM events WHERE action='input-release-board'").
		Scan(&count, &actor, &detail); err != nil || count != 1 || actor != "web" ||
		detail != original.InputOwner.ID+": "+req.Reason || strings.Contains(detail, original.ExecutionLease.Token) {
		t.Fatalf("incorrect release audit: %d %s %s %v", count, actor, detail, err)
	}
}

func TestRecoverBoardLeaseRechecksOriginalIdentityAfterFence(t *testing.T) {
	conn, claim := boardLeaseFixture(t)
	ctx := t.Context()
	original, err := mutateBoardLease(ctx, conn, claim)
	if err != nil || original.ExecutionLease == nil {
		t.Fatalf("claim failed: %v", err)
	}
	req := boardLeaseRequest{Action: "recover", Serial: claim.Serial, Actor: "web",
		ExpectedGeneration: original.InputOwner.Generation, Stopped: true, Reason: "physical operation stopped"}
	id, err := fenceBoardLeaseRecovery(ctx, conn, req)
	if err != nil || id != original.InputOwner.ID {
		t.Fatalf("recovery fence lost the lease identity: %v", err)
	}
	replacement := strings.Repeat("0", 32)
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET id=?", replacement); err != nil {
		t.Fatal(err)
	}
	_, err = releaseRecoveredBoardLease(ctx, conn, req, id)
	checkDesktopFailure(t, err, 423)
	var state string
	if err := conn.QueryRowContext(ctx, "SELECT state FROM board_input_owners WHERE id=?", replacement).Scan(&state); err != nil ||
		state != "recovery" {
		t.Fatalf("stale recovery changed the replacement lease: %s, %v", state, err)
	}
}

// Maintainer recovery asks the registry whether a center allocation owns a
// hold, because only the registry has the center claims.
func TestBoardLeaseStatusReportsCenterHolds(t *testing.T) {
	conn, req := boardLeaseFixture(t)
	ctx := t.Context()
	for _, stmt := range []string{
		`CREATE TABLE fleet_claims(id TEXT PRIMARY KEY, serial TEXT NOT NULL, connection_id TEXT NOT NULL,
			actor TEXT NOT NULL, generation INTEGER NOT NULL)`,
		"CREATE TABLE flash_details(task_id TEXT PRIMARY KEY, document TEXT)",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	status := func(taskID string) bool {
		t.Helper()
		reply, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "status", Serial: req.Serial, Actor: "web",
			TaskID: taskID, CenterHold: true})
		if err != nil {
			t.Fatal(err)
		}
		return reply.CenterHold
	}
	centerTask, ownTask := strings.Repeat("d", 24), strings.Repeat("e", 24)
	claim := strings.Repeat("b", 32)
	for _, stmt := range []string{
		"INSERT INTO tasks(id,kind,actor,state,result) VALUES('" + centerTask + "','flash-inspect','shared-agent/0000000000000001','failed','{}')",
		"INSERT INTO tasks(id,kind,actor,state,result) VALUES('" + ownTask + "','flash-inspect','shared-agent/0000000000000001','failed','{}')",
		"INSERT INTO flash_details VALUES('" + centerTask + "','{\"board_lease_id\":\"" + claim + "\"}')",
		"INSERT INTO flash_details VALUES('" + ownTask + "','{\"board_lease_id\":\"" + strings.Repeat("9", 32) + "\"}')",
		"INSERT INTO fleet_claims VALUES('" + claim + "','" + req.Serial + "','" + req.ConnectionID + "','fleet/fixture/allocation',1)",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if status("") || status(ownTask) {
		t.Fatal("a board and task without a center claim reported a center hold")
	}
	if !status(centerTask) {
		t.Fatal("a task that ran under a center claim was not reported")
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO board_input_owners(serial,id,actor,client_id,generation,token_hash,state,expires,updated)
		VALUES(?,?,'fleet/fixture/allocation','',1,'x','active',?,0)`, req.Serial, claim, desktopJournalTime()+60); err != nil {
		t.Fatal(err)
	}
	if !status("") {
		t.Fatal("an active center lease on the board was not reported")
	}
	for _, invalid := range []boardLeaseRequest{
		{Action: "check", Serial: req.Serial, Actor: "web", CenterHold: true},
		{Action: "status", Serial: req.Serial, Actor: "web", TaskID: centerTask},
	} {
		_, err := mutateBoardLease(ctx, conn, invalid)
		checkDesktopFailure(t, err, 400)
	}
}
