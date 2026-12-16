//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestTransferReceiptPreservesSafeSSHLoginFailures(t *testing.T) {
	for _, message := range []string{
		"本板 SSH 连接或认证失败，请核对 SSH 设置与服务状态",
		"板卡拒绝了 DeckLab 已保存的 SSH 账号，请在本板的 SSH 设置中重新连接并保存",
		"板卡拒绝了本次 SSH 登录，请检查账号及 sshd 的登录策略",
	} {
		if recorded := transferRecordedError(message, false); recorded != message {
			t.Errorf("transfer receipt lost the SSH diagnostic: got %q, want %q", recorded, message)
		}
	}
	if recorded := transferRecordedError("ssh: unexpected diagnostic contains private details", false); recorded != "file transfer failed" {
		t.Errorf("unexpected diagnostic should be replaced with the generic transfer error: got %q", recorded)
	}
}

func TestTransferReceiptKeepsOnlyKnownSerialDiagnostics(t *testing.T) {
	for _, message := range []string{
		"板端缺少可用的 wc -c，无法核对文件大小",
		"板端无法回读文件，请提供 base64、od、hexdump 或支持逐字节读取的 ash",
		"板端暂存文件回读校验失败，未发布目标文件",
	} {
		if transferRecordedError(message, false) != message ||
			transferRecordedError(message+"\nboard output", false) != "file transfer failed" {
			t.Fatal("unexpected handling of serial diagnostic", message)
		}
	}
}

func TestTransferAdmissionChecksBothAttachmentsBeforeDispatch(t *testing.T) {
	conn, board := boardJournalFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		"CREATE TABLE sessions (status TEXT, completed INTEGER, ended REAL)",
		"DELETE FROM board_input_owners",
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
	destination := boardLeaseRequest{Action: "claim", Serial: "copy-fixture", ConnectionID: "copy-connection",
		Actor: "web", ClientID: "other-owner", TTL: 30}
	lease, err := mutateBoardLease(ctx, conn, destination)
	if err != nil || lease.ExecutionLease == nil {
		t.Fatalf("destination claim: %+v %v", lease, err)
	}
	_, err = acceptTransfer(ctx, conn, admission)
	checkDesktopFailure(t, err, 423)
	destination.Action, destination.Proof = "release", lease.ExecutionLease
	if _, err := mutateBoardLease(ctx, conn, destination); err != nil {
		t.Fatalf("destination release: %v", err)
	}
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

func TestTransferAdmissionAndDispatchBindTheOriginalExecutionLease(t *testing.T) {
	conn, board := boardJournalFixture(t)
	ctx := t.Context()
	requestID, digest := "file-execution-lease", strings.Repeat("a", 64)
	admission := transferAdmission{Kind: "file-download", Actor: board.Actor, ClientID: board.ClientID,
		Targets: []transferTarget{{board.Serial, board.ConnectionID}}, RequestID: &requestID, InputDigest: &digest, Limit: 4}
	_, err := acceptTransfer(ctx, conn, admission)
	checkDesktopFailure(t, err, 423)
	admission.Proof = board.Proof
	other := admission
	other.ClientID = "other-page"
	_, err = acceptTransfer(ctx, conn, other)
	checkDesktopFailure(t, err, 423)
	accepted, err := acceptTransfer(ctx, conn, admission)
	if err != nil || accepted.Replayed {
		t.Fatalf("lease-scoped admission: %+v %v", accepted, err)
	}
	var stored string
	if err := conn.QueryRowContext(ctx, "SELECT document FROM flash_details WHERE task_id=?", accepted.TaskID).
		Scan(&stored); err != nil || strings.Contains(stored, board.Proof.Token) {
		t.Fatalf("dispatch binding persisted the private credential: %s %v", stored, err)
	}
	if ok, err := Schedule(ctx, conn, QueueRequest{TaskID: accepted.TaskID, Operation: "claim", TracksOutcome: true}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	issue := transferTransition{desktopTransition: desktopTransition{TaskID: accepted.TaskID, Event: "issue"}}
	_, err = changeTransfer(ctx, conn, issue)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET generation=generation+1 WHERE serial=?", board.Serial); err != nil {
		t.Fatal(err)
	}
	newer := *board.Proof
	newer.Generation++
	issue.Proof = &newer
	_, err = changeTransfer(ctx, conn, issue)
	checkDesktopFailure(t, err, 423) // An otherwise valid replacement does not authorize an old task.
	if _, err := conn.ExecContext(ctx, "UPDATE board_input_owners SET generation=?,expires=0 WHERE serial=?",
		board.Proof.Generation, board.Serial); err != nil {
		t.Fatal(err)
	}
	issue.Proof = board.Proof
	_, err = changeTransfer(ctx, conn, issue)
	checkDesktopFailure(t, err, 423)
	var state, outcome string
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT state FROM board_input_owners WHERE serial=?),
		json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`, board.Serial, accepted.TaskID).
		Scan(&state, &outcome); err != nil || state != "recovery" || outcome != "not-issued" {
		t.Fatalf("expired lease dispatched the transfer or was not fenced: %s %s %v", state, outcome, err)
	}
}

func TestDownloadCompletesOnlyWithItsMatchingSealedArtifact(t *testing.T) {
	conn, board := boardJournalFixture(t)
	ctx := t.Context()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(testArtifactSchema)
	accepted, err := acceptTransfer(ctx, conn, transferAdmission{Kind: "file-download", Actor: board.Actor,
		ClientID: board.ClientID, Proof: board.Proof,
		Targets: []transferTarget{{board.Serial, board.ConnectionID}}, Limit: 4})
	if err != nil {
		t.Fatal(err)
	}
	id := accepted.TaskID
	if ok, err := Schedule(ctx, conn, QueueRequest{TaskID: id, Operation: "claim", TracksOutcome: true}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, err := changeTransfer(ctx, conn, transferTransition{desktopTransition: desktopTransition{TaskID: id, Event: "issue"},
		Proof: board.Proof}); err != nil || !ok {
		t.Fatalf("issue: %v %v", ok, err)
	}
	marker := transferTransition{desktopTransition: desktopTransition{TaskID: id, Event: "update", Outcome: "verified"}}
	if ok, err := changeTransfer(ctx, conn, marker); err != nil || !ok {
		t.Fatalf("acknowledge legacy marker: %v %v", ok, err)
	}
	var prior string
	if err := conn.QueryRowContext(ctx, `SELECT json_extract(result,'$._task_outcome') FROM tasks WHERE id=?`, id).
		Scan(&prior); err != nil || prior != "issued" {
		t.Fatalf("legacy marker published before final result: %s %v", prior, err)
	}
	artifactID, digest := strings.Repeat("a", 24), strings.Repeat("b", 64)
	result := json.RawMessage(fmt.Sprintf(`{"ok":true,"path":"/file.bin","size":4,"sha256":%q,"channel":"adb",
		"artifact_id":%q,"name":"file.bin","transfer":{"direction":"download","total_bytes":4,"sha256":%q,
		"stages":[{"phase":"checking","at":1},{"phase":"completed","at":2}],
		"source":{"kind":"board","device":"fixture","serial":%q,"connection_id":%q,"path":"/file.bin","channel":"adb",
		"state":"complete","bytes":4,"verified_bytes":4},"destination":{"kind":"host","name":"file.bin","state":"complete",
		"bytes":4,"verified_bytes":4,"attempted_bytes":4}}}`, digest, artifactID, digest, board.Serial, board.ConnectionID))
	complete := transferTransition{desktopTransition: desktopTransition{TaskID: id, Event: "complete", Result: result}}
	_, err = changeTransfer(ctx, conn, complete)
	checkDesktopFailure(t, err, 409)

	exec(`INSERT INTO transfer_artifacts (id,actor,serial,direction,name,size,received,sha256,state,task_id,created,updated)
		VALUES (?,?,?,'download','file.bin',4,4,?,'available',?,1,2)`, artifactID, board.Actor, board.Serial, digest, id)
	for _, mismatch := range []struct {
		field string
		wrong any
		right any
	}{
		{"actor", "other-actor", board.Actor},
		{"task_id", nil, id},
		{"serial", "other-board", board.Serial},
		{"direction", "upload", "download"},
		{"name", "different.bin", "file.bin"},
		{"size", 5, 4},
		{"received", 3, 4},
		{"sha256", strings.Repeat("c", 64), digest},
		{"state", "sealing", "available"},
	} {
		t.Run(mismatch.field, func(t *testing.T) {
			exec("UPDATE transfer_artifacts SET "+mismatch.field+"=? WHERE id=?", mismatch.wrong, artifactID)
			_, err := changeTransfer(ctx, conn, complete)
			checkDesktopFailure(t, err, 409)
			exec("UPDATE transfer_artifacts SET "+mismatch.field+"=? WHERE id=?", mismatch.right, artifactID)
		})
	}
	// Identity promotion retains the original submitted target in the receipt.
	exec("INSERT INTO boards (serial) VALUES ('confirmed-board')")
	exec("UPDATE connection_identities SET serial='confirmed-board' WHERE connection_id=?", board.ConnectionID)
	exec("UPDATE transfer_artifacts SET serial='confirmed-board' WHERE id=?", artifactID)
	if ok, err := changeTransfer(ctx, conn, complete); err != nil || !ok {
		t.Fatalf("complete directly from issued: %v %v", ok, err)
	}
	if ok, err := changeTransfer(ctx, conn, complete); err != nil || ok {
		t.Fatalf("completed receipt changed on retry: %v %v", ok, err)
	}
	var state, outcome, linked string
	if err := conn.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),json_extract(result,'$.artifact_id')
		FROM tasks WHERE id=?`, id).Scan(&state, &outcome, &linked); err != nil || state != "completed" || outcome != "verified" || linked != artifactID {
		t.Fatalf("terminal receipt: %s %s %s %v", state, outcome, linked, err)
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
