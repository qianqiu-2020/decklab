//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
)

func channelJournal(t *testing.T) (*sql.Conn, boardAdmission, boardLeaseRequest) {
	t.Helper()
	conn, q := commandJournal(t)
	req := boardLeaseRequest{Action: "release", Serial: q.Serial, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}
	if _, err := mutateBoardLease(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	req.Action, req.ConnectionID, req.TTL, req.Channel, req.Proof = "claim", q.ConnectionID, 180, "adb", nil
	claim, err := mutateBoardLease(t.Context(), conn, req)
	if err != nil || claim.ExecutionLease == nil || claim.ExecutionLease.Channel != "adb" || claim.InputOwner.Scope != "channel" || claim.InputOwner.ConnectionID != q.ConnectionID {
		t.Fatal("channel claim", err)
	}
	q.Proof = claim.ExecutionLease
	return conn, q, req
}

func TestChannelLeaseAdmissionAndHistory(t *testing.T) {
	ctx := t.Context()
	conn, q, req := channelJournal(t)
	if err := requireTeamBoardIdleForTest(t, conn, q.Serial); err != busyTeamRun {
		t.Fatal("team plan must not enter between commands", err)
	}
	for _, ch := range []string{"", "adb"} {
		repeat := req
		repeat.Channel = ch
		_, err := mutateBoardLease(ctx, conn, repeat)
		checkDesktopFailure(t, err, 423)
	}
	_, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "status", Serial: q.Serial, Actor: q.Actor, Channel: "any"})
	checkDesktopFailure(t, err, 400)
	for _, bad := range []func(*boardAdmission){
		func(a *boardAdmission) { a.Kind = sshBoardTask },
		func(a *boardAdmission) { a.ClientID = "peer" },
		func(a *boardAdmission) { a.Proof.Channel = "" },
		func(a *boardAdmission) { a.Proof.Token = strings.Repeat("a", 40) },
		func(a *boardAdmission) { a.Proof.Generation++ },
		func(a *boardAdmission) { a.Proof.Channel = "ssh"; a.Kind = sshBoardTask },
		func(a *boardAdmission) { a.Kind = "hardware-reset"; a.USBPort = ""; a.CommandSession = false },
	} {
		reject, proof := q, *q.Proof
		reject.Proof = &proof
		bad(&reject)
		_, err := acceptBoard(ctx, conn, reject)
		checkDesktopFailure(t, err, 423)
	}
	id := completeSessionCommand(t, conn, q)
	first := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id})
	if first.Status != 200 || first.Task.LeaseChannel != "adb" {
		t.Fatal("scoped child", first)
	}
	parent := first.Task.CommandSessionID
	q.RequestID = "second-adb"
	active := claimBoardJournalTask(t, conn, q)
	_, err = acceptBoard(ctx, conn, q)
	if err != nil {
		t.Fatal("replay", err)
	}
	q.RequestID = "same-transport"
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 423)
	other := req
	other.Channel, other.ClientID = "serial", "peer"
	serial, err := mutateBoardLease(ctx, conn, other)
	if err != nil {
		t.Fatal("serial during adb", err)
	}
	q2 := q
	q2.Proof, q2.RequestID, q2.Kind, q2.USBPort, q2.ClientID = serial.ExecutionLease, "parallel-serial", serialBoardTask, "", other.ClientID
	id2 := claimBoardJournalTask(t, conn, q2)
	if id2 == active {
		t.Fatal("same task")
	}
	release := req
	release.Proof, release.Action = q.Proof, "release"
	_, err = mutateBoardLease(ctx, conn, release)
	checkDesktopFailure(t, err, 423)
	status, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "status", Serial: q.Serial, Actor: q.Actor})
	raw, _ := json.Marshal(status)
	if err != nil || status.InputOwner != nil || len(status.ChannelOwners) != 2 || strings.Contains(string(raw), q.Proof.Token) || strings.Contains(string(raw), "token_hash") {
		t.Fatal("channel inventory", err)
	}
	if err := requireTeamBoardIdleForTest(t, conn, q.Serial); err != busyTeamRun {
		t.Fatal("team plan ignored lease", err)
	}
	recovery := loseBoardExitReceipt(t, conn, q, active)
	check := other
	check.Action, check.Proof, check.Required = "check", q2.Proof, true
	_, err = mutateBoardLease(ctx, conn, check)
	checkDesktopFailure(t, err, 423)
	if ok, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !ok {
		t.Fatal("confirm stopped", err)
	}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatal("release adb while serial active", err)
	}
	if _, err := mutateBoardLease(ctx, conn, check); err != nil {
		t.Fatal("serial fenced after recovery", err)
	}
	got := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &parent})
	if got.Status != 200 || got.Task.State != "failed" || got.Task.LeaseChannel != "adb" || string(got.Task.Outcome) != `"unknown"` {
		t.Fatal("history lost", got)
	}
}

func requireTeamBoardIdleForTest(t *testing.T, conn *sql.Conn, serial string) error {
	t.Helper()
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return requireTeamBoardIdle(t.Context(), tx, serial, "")
}

func TestChannelLeaseReleasedHistory(t *testing.T) {
	ctx := t.Context()
	conn, q, req := channelJournal(t)
	release := boardLeaseRequest{Action: "release", Serial: q.Serial, Channel: req.Channel, Actor: q.Actor, ClientID: q.ClientID, Proof: q.Proof}
	for i := range 2 {
		reply, err := mutateBoardLease(ctx, conn, release)
		if err != nil || reply.InputOwner != nil || reply.ReleasedLease == nil || reply.ReleasedLease.Serial != q.Serial ||
			reply.ReleasedLease.ID != q.Proof.ID || reply.ReleasedLease.Generation != q.Proof.Generation || reply.ExecutionLease != nil {
			t.Fatal("unconfirmed original release", i, err)
		}
	}
	peer := req
	peer.SessionName = "worker"
	next, err := mutateBoardLease(ctx, conn, peer)
	if err != nil {
		t.Fatal(err)
	}
	status := boardLeaseRequest{Action: "status", Serial: q.Serial, Channel: req.Channel, Actor: q.Actor, ClientID: q.ClientID, CheckRelease: true}
	got, err := mutateBoardLease(ctx, conn, status)
	if err != nil || got.InputOwner != nil || got.ReleasedLease == nil || got.ReleasedLease.ID != q.Proof.ID ||
		got.ReleasedLease.Generation != q.Proof.Generation || len(got.ChannelOwners[req.Channel]) != 1 ||
		got.ChannelOwners[req.Channel][0].ID != next.ExecutionLease.ID {
		t.Fatal("a parallel claim obscured the release", err)
	}
	status.ExpectedGeneration = q.Proof.Generation
	stranger := status
	stranger.ClientID = "other"
	if got, err := mutateBoardLease(ctx, conn, stranger); err != nil || got.ReleasedLease != nil {
		t.Fatal("another client received the release", err)
	}
	again, err := mutateBoardLease(ctx, conn, req)
	if err != nil || again.ExecutionLease.Generation <= next.ExecutionLease.Generation {
		t.Fatal("generation reused", err)
	}
	if got, err := mutateBoardLease(ctx, conn, status); err != nil || got.ReleasedLease != nil {
		t.Fatal("old confirmation survived a new claim of the same session", err)
	}
}

func TestChannelLeaseIndependentADBRecovery(t *testing.T) {
	ctx := t.Context()
	conn, q, req := channelJournal(t)
	first := claimBoardJournalTask(t, conn, q)
	peer := req
	peer.SessionName = "diagnostics"
	other, err := mutateBoardLease(ctx, conn, peer)
	if err != nil || other.InputOwner.SessionName != peer.SessionName || other.ExecutionLease.Generation <= q.Proof.Generation {
		t.Fatal("missing independent stream", err)
	}
	second := q
	second.Proof, second.RequestID = other.ExecutionLease, "diagnostics-read"
	checkPort := func(want string, shareable bool) {
		t.Helper()
		tx, err := conn.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if id, err := flashEndpointHolder(ctx, tx, "1.2.3", ""); err != nil || id != want {
			t.Fatal("exclusive flash did not see the matching USB hold", id, err)
		}
		for _, target := range []usbHoldQuery{
			{port: q.USBPort, serial: q.Serial, connection: q.ConnectionID},
			{port: q.USBPort, serial: "other", connection: q.ConnectionID},
			{port: q.USBPort, serial: q.Serial, connection: "other"},
		} {
			id, err := target.holder(ctx, tx)
			expect := want
			if shareable && target.serial == q.Serial && target.connection == q.ConnectionID {
				expect = ""
			}
			if err != nil || id != expect {
				t.Fatal("unauthorized or blocked USB sharing", id, err)
			}
		}
	}
	checkPort(first, true)
	id := completeSessionCommand(t, conn, second)
	checkPort(first, true)
	// Fence only the second lease, never the running sibling.
	release := boardLeaseRequest{Action: "recover", Actor: "web", Channel: req.Channel, Serial: q.Serial, ExpectedGeneration: second.Proof.Generation, Stopped: true, Reason: "fixture stopped"}
	if _, err := mutateBoardLease(ctx, conn, release); err != nil {
		t.Fatal(err)
	}
	renew := req
	renew.Action, renew.Proof = "renew", q.Proof
	if result, err := mutateBoardLease(ctx, conn, renew); err != nil || result.InputOwner.ID != q.Proof.ID || result.InputOwner.State != "active" {
		t.Fatal("peer recovery changed first owner", err)
	}
	third, err := mutateBoardLease(ctx, conn, peer)
	if err != nil || third.ExecutionLease.Generation <= release.ExpectedGeneration {
		t.Fatal("generation reused", err)
	}
	_, err = mutateBoardLease(ctx, conn, release)
	checkDesktopFailure(t, err, 423)
	// A lost exit now fences all new writes, even through an existing peer.
	recovery := loseBoardExitReceipt(t, conn, q, first)
	checkPort(first, false)
	second.Proof, second.RequestID = third.ExecutionLease, "after-unknown"
	_, err = acceptBoard(ctx, conn, second)
	checkDesktopFailure(t, err, 423)
	if ok, err := recoverSupportedOperation(ctx, conn, recovery, false, true); err != nil || !ok {
		t.Fatal("recover", err)
	}
	checkPort("", true)
	second.RequestID = "after-confirmation"
	next := completeSessionCommand(t, conn, second)
	r1 := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &first})
	r2 := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &id})
	r3 := ReadReceipt(ctx, conn, ReceiptQuery{Actor: q.Actor, TaskID: &next})
	if r1.Status != 200 || r2.Status != 200 || r3.Status != 200 || string(r1.Task.Outcome) != `"unknown"` || r2.Task.State != "completed" || r3.Task.State != "completed" ||
		r1.Task.CommandSessionID == r2.Task.CommandSessionID || r3.Task.CommandSessionID == r2.Task.CommandSessionID {
		t.Fatal("lost or merged private outcomes")
	}
}

func TestChannelLeaseRevocationFencesOnlyTheRevokedActor(t *testing.T) {
	ctx := t.Context()
	conn, q, req := channelJournal(t)
	peer := req
	peer.Actor, peer.Channel = "shared-agent/"+strings.Repeat("a", 16), "ssh"
	owned, err := mutateBoardLease(ctx, conn, peer)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		if changed, err := fenceBoardActor(ctx, conn, peer.Actor); err != nil || changed != want {
			t.Fatal("unexpected revocation fence", changed, err)
		}
	}
	inventory, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Action: "status", Serial: q.Serial, Actor: q.Actor})
	if err != nil {
		t.Fatal(err)
	}
	ssh, adb := inventory.ChannelOwners["ssh"][0], inventory.ChannelOwners["adb"][0]
	if ssh == nil || adb == nil || ssh.State != "recovery" || ssh.ID != owned.ExecutionLease.ID || adb.State != "active" || adb.ID != q.Proof.ID {
		t.Fatal("incorrect scoped revocation")
	}
	peer.Action, peer.Proof = "renew", owned.ExecutionLease
	_, err = mutateBoardLease(ctx, conn, peer)
	checkDesktopFailure(t, err, 423)
	req.Action, req.Proof = "renew", q.Proof
	if _, err = mutateBoardLease(ctx, conn, req); err != nil {
		t.Fatal("unrelated reservation affected", err)
	}
}

func TestChannelLeasePinnedAndFenced(t *testing.T) {
	ctx := t.Context()
	conn, q, req := channelJournal(t)
	renew := req
	renew.Proof, renew.Action = q.Proof, "renew"
	if _, err := mutateBoardLease(ctx, conn, renew); err != nil {
		t.Fatal("renew", err)
	}
	renew.ConnectionID = "changed"
	_, err := mutateBoardLease(ctx, conn, renew)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "UPDATE channel_input_owners SET expires=0"); err != nil {
		t.Fatal(err)
	}
	q.RequestID = "after-expiry"
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 423)
	recover := boardLeaseRequest{Action: "recover", Actor: "web", Serial: q.Serial, Channel: "adb", ExpectedGeneration: q.Proof.Generation + 1, Stopped: true, Reason: "fixture stopped"}
	_, err = mutateBoardLease(ctx, conn, recover)
	checkDesktopFailure(t, err, 423)
	recover.ExpectedGeneration--
	if _, err = mutateBoardLease(ctx, conn, recover); err != nil {
		t.Fatal("recover", err)
	}
	next, err := mutateBoardLease(ctx, conn, req)
	if err != nil || next.ExecutionLease.Generation <= q.Proof.Generation {
		t.Fatal("generation", err)
	}
	_, err = mutateBoardLease(ctx, conn, recover)
	checkDesktopFailure(t, err, 423)
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 423)
	if _, err = RecoverBoard(ctx, conn); err != nil {
		t.Fatal("restart", err)
	}
	q.Proof = next.ExecutionLease
	_, err = acceptBoard(ctx, conn, q)
	checkDesktopFailure(t, err, 423)
}
