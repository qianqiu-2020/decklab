//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func teamFixture(t *testing.T) (*sql.Conn, teamRunRequest, boardLeaseRequest) {
	t.Helper()
	ctx := t.Context()
	conn, lease := boardLeaseFixture(t)
	for _, q := range []string{
		"ALTER TABLE connection_identities ADD COLUMN identified REAL DEFAULT 1",
		"CREATE TABLE flash_details(task_id PRIMARY KEY REFERENCES tasks(id),document,next_event)",
		"CREATE TABLE sessions(sid TEXT PRIMARY KEY,status,ended,completed)",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	delegated := true
	req := teamRunRequest{Action: "accept", Actor: lease.Actor, ClientID: lease.ClientID,
		TaskID: strings.Repeat("a", 24), RequestID: "fixture-team-request", InputDigest: strings.Repeat("b", 64),
		Serial: lease.Serial, ConnectionID: lease.ConnectionID, PlatformOrigin: strings.Repeat("c", 64),
		PlatformDevice: "remote-board", CaseID: 19, Rounds: 2, Delegated: &delegated, Limit: 4}
	return conn, req, lease
}

func teamAction(t *testing.T, conn *sql.Conn, accepted teamRunRequest, action string, fields func(*teamRunRequest)) teamRunReply {
	t.Helper()
	req := teamRunRequest{Action: action, Actor: accepted.Actor, TaskID: accepted.TaskID}
	if fields != nil {
		fields(&req)
	}
	reply, err := teamRunJournal(t.Context(), conn, req)
	if err != nil {
		t.Fatalf("%s: %v", action, err)
	}
	return reply
}

func teamStartResult(req teamRunRequest, extras string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"source":"titanx","case_id":%d,"platform_device":%q,
		"platform_plan":%q,"case_name":"Fixture case"%s}`,
		req.CaseID, req.PlatformDevice, "DeckLab-"+req.TaskID, extras))
}

func teamHolds(t *testing.T, conn *sql.Conn, id string) string {
	t.Helper()
	var holds string
	if err := conn.QueryRowContext(t.Context(), `SELECT COALESCE(group_concat(resource||':'||state),'')
		FROM (SELECT resource,state FROM flash_resource_holds WHERE task_id=? ORDER BY resource)`, id).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	return holds
}

func teamState(t *testing.T, conn *sql.Conn, id string) (string, string) {
	t.Helper()
	var state, outcome string
	if err := conn.QueryRowContext(t.Context(), "SELECT state,json_extract(result,'$._task_outcome') FROM tasks WHERE id=?", id).
		Scan(&state, &outcome); err != nil {
		t.Fatal(err)
	}
	return state, outcome
}

func TestTeamRunOwnsADelegatedMonitorAndBindsOneOriginalPlan(t *testing.T) {
	conn, req, lease := teamFixture(t)
	ctx := t.Context()
	created, err := teamRunJournal(ctx, conn, req)
	if err != nil || created.TaskID == nil || *created.TaskID != req.TaskID || created.Replayed {
		t.Fatalf("did not accept requested task: %+v %v", created, err)
	}
	if hold := teamHolds(t, conn, req.TaskID); hold != "team-plan:mock-board:active" {
		t.Fatalf("monitor reserved board execution: %s", hold)
	}
	replay := req
	replay.TaskID = strings.Repeat("d", 24)
	replay.Active, replay.Closing = replay.Limit, true
	matched, err := teamRunJournal(ctx, conn, replay)
	if err != nil || matched.TaskID == nil || *matched.TaskID != req.TaskID || !matched.Replayed {
		t.Fatalf("exact replay re-entered admission: %+v %v", matched, err)
	}
	replay.InputDigest = strings.Repeat("f", 64)
	_, err = teamRunJournal(ctx, conn, replay)
	checkDesktopFailure(t, err, 409)
	replay.Closing, replay.Active, replay.RequestID = false, 0, "different-team-request"
	_, err = teamRunJournal(ctx, conn, replay)
	checkDesktopFailure(t, err, 423)

	if reply := teamAction(t, conn, req, "claim", nil); reply.TaskID == nil {
		t.Fatal("accepted task could not claim")
	}
	if reply := teamAction(t, conn, req, "claim", nil); reply.TaskID != nil {
		t.Fatal("duplicate claimant reached the worker")
	}
	creating := func(v *teamRunRequest) { v.Result = teamStartResult(req, "") }
	teamAction(t, conn, req, "creating", creating)
	duplicate := teamRunRequest{Action: "creating", TaskID: req.TaskID, Actor: req.Actor}
	creating(&duplicate)
	_, err = teamRunJournal(ctx, conn, duplicate)
	checkDesktopFailure(t, err, 409)
	teamAction(t, conn, req, "progress", func(v *teamRunRequest) {
		v.Progress = json.RawMessage(`{"done":0,"total":2,"phase":"creating-team-plan"}`)
	})
	platform := func(v *teamRunRequest) { v.PlatformID = 42 }
	teamAction(t, conn, req, "created", platform)

	// A real Edge lease can coexist with monitoring, but it blocks dispatch
	// if it was accepted before this worker issued the original plan.
	edge, err := mutateBoardLease(ctx, conn, lease)
	if err != nil || edge.ExecutionLease == nil {
		t.Fatalf("monitor blocked board use: %+v %v", edge, err)
	}
	issue := teamRunRequest{Actor: req.Actor, TaskID: req.TaskID, Action: "issue", PlatformID: 42}
	_, err = teamRunJournal(ctx, conn, issue)
	checkDesktopFailure(t, err, 423)
	if _, err := mutateBoardLease(ctx, conn, boardLeaseRequest{Actor: lease.Actor, ClientID: lease.ClientID,
		Action: "release", Serial: lease.Serial, Proof: edge.ExecutionLease}); err != nil {
		t.Fatal(err)
	}
	teamAction(t, conn, req, "issue", platform)
	_, err = teamRunJournal(ctx, conn, issue)
	checkDesktopFailure(t, err, 409)
	if _, err := mutateBoardLease(ctx, conn, lease); err != nil {
		t.Fatalf("Edge lost delegated execution after issue: %v", err)
	}

	// Drive cancellation through the existing queue protocol used by Web.
	cancel := fmt.Sprintf(`{"version":1,"sequence":1,"operation":"cancel","task_id":%q,"actor":"web"}`+"\n", req.TaskID)
	var wire bytes.Buffer
	if err := ServeStationRegistry(ctx, strings.NewReader(cancel), &wire, conn); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(wire.String(), `"changed":true`) {
		t.Fatalf("team worker was not cancelled: %s", wire.String())
	}
	teamAction(t, conn, req, "cancel-sent", platform)
	issue.Action = "cancel-sent"
	_, err = teamRunJournal(ctx, conn, issue)
	checkDesktopFailure(t, err, 409)
	status := -2
	teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
	teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Cancelled = true })
	if state, outcome := teamState(t, conn, req.TaskID); state != "cancelled" || outcome != "observed" ||
		teamHolds(t, conn, req.TaskID) != "" {
		t.Fatalf("terminal cancellation kept the wrong evidence: %s %s", state, outcome)
	}
}

func TestTeamRunRejectsStaleAttachmentsAndForeignTasks(t *testing.T) {
	conn, req, _ := teamFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES('new-connection','mock-board',2)"); err != nil {
		t.Fatal(err)
	}
	_, err := teamRunJournal(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	req.ConnectionID = "new-connection"
	*req.Delegated = false
	for _, q := range []string{
		"INSERT INTO tasks VALUES('foreign','desktop-input','web','','running','{}','{}','',0,0,0)",
		"INSERT INTO task_targets VALUES('foreign','','new-connection')",
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_, err = teamRunJournal(ctx, conn, req)
	checkDesktopFailure(t, err, 423)
	if _, err := conn.ExecContext(ctx, "UPDATE tasks SET state='completed' WHERE id='foreign'"); err != nil {
		t.Fatal(err)
	}
	if _, err := teamRunJournal(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	if hold := teamHolds(t, conn, req.TaskID); hold != "board:mock-board:active,team-plan:mock-board:active" {
		t.Fatalf("standalone run lacks a board hold: %s", hold)
	}
	teamAction(t, conn, req, "claim", nil)
	teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, "") })
	teamAction(t, conn, req, "created", func(v *teamRunRequest) { v.PlatformID = 42 })
	if _, err := conn.ExecContext(ctx, "INSERT INTO connection_identities VALUES('later-connection','mock-board',3)"); err != nil {
		t.Fatal(err)
	}
	_, err = teamRunJournal(ctx, conn, teamRunRequest{Actor: req.Actor, TaskID: req.TaskID, Action: "issue", PlatformID: 42})
	checkDesktopFailure(t, err, 409)
	teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Error = "fixture attachment changed" })
	if state, outcome := teamState(t, conn, req.TaskID); state != "failed" || outcome != "not-issued" ||
		teamHolds(t, conn, req.TaskID) != "" {
		t.Fatalf("proven unstarted plan left the wrong evidence: %s %s", state, outcome)
	}
}

func TestTeamRunRestartDoesNotResendAndRecoveryNeedsTheOriginalRemotePlan(t *testing.T) {
	for _, p := range []struct {
		action, outcome string
		hold            bool
	}{
		{"claim", "not-issued", false},
		{"creating", "unknown", false},
		{"created", "not-issued", false},
		{"issue", "unknown", true},
		{"terminal", "observed", false},
	} {
		t.Run(p.action, func(t *testing.T) {
			ctx := t.Context()
			conn, req, _ := teamFixture(t)
			*req.Delegated = false
			if _, err := teamRunJournal(ctx, conn, req); err != nil {
				t.Fatal(err)
			}
			teamAction(t, conn, req, "claim", nil)
			if p.action != "claim" {
				teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, "") })
				if p.action != "creating" {
					teamAction(t, conn, req, "created", func(v *teamRunRequest) { v.PlatformID = 42 })
					if p.action != "created" {
						teamAction(t, conn, req, "issue", func(v *teamRunRequest) { v.PlatformID = 42 })
					}
				}
			}
			status := 2
			if p.action == "terminal" {
				teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { v.PlatformID, v.PlatformStatus = 42, &status })
			}
			if count, err := RecoverStation(ctx, conn); err != nil || count != 1 {
				t.Fatalf("restart did not recover exactly one original task: %d %v", count, err)
			}
			if state, outcome := teamState(t, conn, req.TaskID); state != "interrupted" || outcome != p.outcome ||
				(teamHolds(t, conn, req.TaskID) != "") != p.hold {
				t.Fatalf("restart changed the receipt or recovery hold: %s %s", state, outcome)
			}
			if p.action != "issue" {
				return
			}
			recovery := manualRecoveryRequest{TaskID: req.TaskID, Actor: "web", Stopped: true,
				Reason: "verified fixture process exit", ExpectedUpdated: new(float64)}
			_, err := recoverSupportedOperation(ctx, conn, recovery, true, true)
			checkDesktopFailure(t, err, 409)

			req.Action, req.AttemptID, req.Reason = "recover", req.RequestID, "original platform plan stopped"
			req.RequestID, req.InputDigest = "", ""
			req.PlatformID, req.PlatformStatus, req.WorkerActive = 99, &status, new(bool)
			_, err = teamRunJournal(ctx, conn, req)
			checkDesktopFailure(t, err, 409)
			req.PlatformID = 42
			originalOrigin := req.PlatformOrigin
			req.PlatformOrigin = strings.Repeat("d", 64)
			_, err = teamRunJournal(ctx, conn, req)
			checkDesktopFailure(t, err, 409)
			req.PlatformOrigin = originalOrigin
			*req.WorkerActive = true
			_, err = teamRunJournal(ctx, conn, req)
			checkDesktopFailure(t, err, 400)
			*req.WorkerActive = false
			for range 2 {
				if _, err := teamRunJournal(ctx, conn, req); err != nil {
					t.Fatal(err)
				}
			}
			if hold := teamHolds(t, conn, req.TaskID); hold != "" {
				t.Fatalf("verified original remote plan still holds the board: %s", hold)
			}
			if _, outcome := teamState(t, conn, req.TaskID); outcome != "unknown" {
				t.Fatal("recovery rewrote the original unknown result")
			}
		})
	}
}

func TestTeamRunKeepsPersonalScriptTarget(t *testing.T) {
	conn, req, _ := teamFixture(t)
	req.PlatformDevice = "pc-example:4"
	if _, err := teamRunJournal(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	teamAction(t, conn, req, "claim", nil)
	digest := strings.Repeat("e", 64)
	extras := fmt.Sprintf(`,"personal":true,"target":"pc","script_sha256":%q`, digest)
	for _, bad := range []string{
		strings.Replace(extras, "pc", "desktop", 1),
		strings.Replace(extras, "true", "false", 1),
		strings.Replace(extras, digest, "unknown", 1),
		extras + `,"execution_mode":"ai_visual"`,
	} {
		q := teamRunRequest{Action: "creating", TaskID: req.TaskID, Actor: req.Actor, Result: teamStartResult(req, bad)}
		if _, err := teamRunJournal(t.Context(), conn, q); err != invalidTeamRun {
			t.Fatalf("invalid personal target accepted: %v", err)
		}
	}
	teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, extras) })
	platform := func(v *teamRunRequest) { v.PlatformID = 42 }
	teamAction(t, conn, req, "created", platform)
	teamAction(t, conn, req, "issue", platform)
	status := 2
	teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
	finish := extras + `,"platform_task_id":42,"completed_rounds":2,"recent_rounds":[
		{"round":1,"status":"passed"},{"round":2,"status":"passed"}]`
	for _, changed := range []string{strings.Replace(finish, "pc", "board", 1), strings.Replace(finish, digest, strings.Repeat("f", 64), 1)} {
		q := teamRunRequest{Action: "finish", TaskID: req.TaskID, Actor: req.Actor, Result: teamStartResult(req, changed)}
		if _, err := teamRunJournal(t.Context(), conn, q); err != staleTeamRun {
			t.Fatalf("script identity changed: %v", err)
		}
	}
	teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Result = teamStartResult(req, finish) })
	var target, saved string
	if err := conn.QueryRowContext(t.Context(), `SELECT json_extract(result,'$.target'),json_extract(result,'$.script_sha256')
		FROM tasks WHERE id=?`, req.TaskID).Scan(&target, &saved); err != nil || target != "pc" || saved != digest {
		t.Fatalf("lost script receipt: %s, %s, %v", target, saved, err)
	}
}

func TestTeamRunRetainsVerifiedRoundsOnOverallFailure(t *testing.T) {
	for _, passed := range []int{1, 2} {
		t.Run(fmt.Sprintf("passed=%d", passed), func(t *testing.T) {
			conn, req, _ := teamFixture(t)
			req.PlatformDevice = "pc-example:4"
			if _, err := teamRunJournal(t.Context(), conn, req); err != nil {
				t.Fatal(err)
			}
			teamAction(t, conn, req, "claim", nil)
			extras := fmt.Sprintf(`,"personal":true,"target":"board","script_sha256":%q`, strings.Repeat("e", 64))
			teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, extras) })
			platform := func(v *teamRunRequest) { v.PlatformID = 42 }
			teamAction(t, conn, req, "created", platform)
			teamAction(t, conn, req, "issue", platform)
			status := 2
			teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
			second := "failed"
			if passed == 2 {
				second = "passed"
			}
			teamAction(t, conn, req, "finish", func(v *teamRunRequest) {
				v.Error = "platform job failed"
				v.Result = teamStartResult(req, extras+fmt.Sprintf(`,"platform_task_id":42,"completed_rounds":%d,"recent_rounds":[
					{"round":1,"status":"passed","status_source":"round_log","job_id":"42_1"},
					{"round":2,"status":%q,"job_id":"42_1"}]`, passed, second))
			})
			var count int
			var source, last string
			err := conn.QueryRowContext(t.Context(), `SELECT json_extract(result,'$.completed_rounds'),
				json_extract(result,'$.recent_rounds[0].status_source'),json_extract(result,'$.recent_rounds[1].status')
				FROM tasks WHERE id=?`, req.TaskID).Scan(&count, &source, &last)
			if err != nil || count != passed || source != "round_log" || last != second {
				t.Fatal("verified rounds lost", count, source, last, err)
			}
			if state, outcome := teamState(t, conn, req.TaskID); state != "failed" || outcome != "observed" ||
				teamHolds(t, conn, req.TaskID) != "" {
				t.Fatal("plan failure was lost or remained pending", state, outcome)
			}
		})
	}
}

func TestTeamRunKeepsReviewedVisualDefinition(t *testing.T) {
	conn, req, lease := teamFixture(t)
	req.PlatformDevice = "pc-example:4"
	if _, err := teamRunJournal(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	teamAction(t, conn, req, "claim", nil)
	digest := strings.Repeat("a", 64)
	teamAction(t, conn, req, "creating", func(v *teamRunRequest) {
		v.Result = teamStartResult(req, fmt.Sprintf(`,"personal":true,"project":"DEMO","execution_mode":"ai_visual","visual_sha256":%q`, digest))
	})
	var mode, saved, project string
	if err := conn.QueryRowContext(t.Context(), `SELECT json_extract(result,'$.execution_mode'),json_extract(result,'$.visual_sha256'),json_extract(result,'$.project')
		FROM tasks WHERE id=?`, req.TaskID).Scan(&mode, &saved, &project); err != nil || mode != "ai_visual" || saved != digest || project != "DEMO" {
		t.Fatalf("lost visual receipt: %s, %s, %v", mode, saved, err)
	}
	lease.Actor = "shared-agent/" + strings.Repeat("b", 16)
	claim := func(want bool) {
		t.Helper()
		reply, err := mutateBoardLease(t.Context(), conn, lease)
		if err != nil || reply.ExecutionLease == nil {
			t.Fatal("board claim", err)
		}
		if want && (reply.VisualDevice != req.PlatformDevice || reply.VisualOrigin != req.PlatformOrigin) ||
			!want && (reply.VisualDevice != "" || reply.VisualOrigin != "") {
			t.Error("unexpected desktop handoff")
		}
		if _, err := mutateBoardLease(t.Context(), conn, boardLeaseRequest{Action: "release", Actor: lease.Actor,
			Serial: lease.Serial, ClientID: lease.ClientID, Proof: reply.ExecutionLease}); err != nil {
			t.Fatal(err)
		}
	}
	platform := func(v *teamRunRequest) { v.PlatformID = 42 }
	teamAction(t, conn, req, "created", platform)
	claim(false)
	teamAction(t, conn, req, "issue", platform)
	claim(true)
	tx, err := conn.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if device, _ := issuedVisualTarget(t.Context(), tx, req.Serial, "other-connection"); device != "" {
		t.Error("visual delegation crossed a reconnect")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	status := 2
	teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
	changed := teamRunRequest{Action: "finish", TaskID: req.TaskID, Actor: req.Actor,
		Result: teamStartResult(req, `,"platform_task_id":42,"project":"OTHER","completed_rounds":2,"recent_rounds":[
			{"round":1,"status":"passed"},{"round":2,"status":"passed"}]`)}
	if _, err := teamRunJournal(t.Context(), conn, changed); err != staleTeamRun {
		t.Fatalf("accepted a changed project: %v", err)
	}
	claim(false)
}

func TestTeamRunRecordsSuccessfulRoundsAndReplaysLegacyRequest(t *testing.T) {
	conn, req, _ := teamFixture(t)
	ctx := t.Context()
	if _, err := conn.ExecContext(ctx, `INSERT INTO tasks VALUES('legacy','board-test','web','','completed',
		'{}','{"source":"titanx"}','',0,0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `INSERT INTO flash_details VALUES('legacy','{"attempt_id":"legacy-request"}',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO flash_requests VALUES('web','legacy-request',?,'legacy')", req.InputDigest); err != nil {
		t.Fatal(err)
	}
	legacy, err := teamRunJournal(ctx, conn, teamRunRequest{Action: "match", Actor: "web",
		RequestID: "legacy-request", InputDigest: req.InputDigest})
	if err != nil || legacy.TaskID == nil || *legacy.TaskID != "legacy" || !legacy.Replayed {
		t.Fatalf("could not find original legacy task: %+v %v", legacy, err)
	}
	if _, err := teamRunJournal(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	teamAction(t, conn, req, "claim", nil)
	teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, "") })
	platform := func(v *teamRunRequest) { v.PlatformID = 42 }
	teamAction(t, conn, req, "created", platform)
	teamAction(t, conn, req, "issue", platform)
	status := 2
	teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
	result := teamStartResult(req, `,"platform_task_id":42,"completed_rounds":2,"recent_rounds":[
		{"round":1,"status":"passed"},{"round":2,"status":"passed"}]`)
	teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Result = result })
	if state, outcome := teamState(t, conn, req.TaskID); state != "completed" || outcome != "observed" ||
		teamHolds(t, conn, req.TaskID) != "" {
		t.Fatalf("ordinary success did not retain the final result: %s %s", state, outcome)
	}
}

func TestTeamRunRecoveryLeavesOtherOwnersUnfinishedTasksUntouched(t *testing.T) {
	conn, req, _ := teamFixture(t)
	ctx := t.Context()
	if _, err := teamRunJournal(ctx, conn, req); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "INSERT INTO tasks VALUES('legacy','team-plan','web','','running','{}','{}','',0,0,0)"); err != nil {
		t.Fatal(err)
	}
	_, err := RecoverStation(ctx, conn)
	checkDesktopFailure(t, err, 409)
	if state, outcome := teamState(t, conn, req.TaskID); state != "queued" || outcome != "not-issued" ||
		teamHolds(t, conn, req.TaskID) != "team-plan:mock-board:active" {
		t.Fatalf("failed attachment changed owned task state: %s %s", state, outcome)
	}
	var state string
	if err := conn.QueryRowContext(ctx, "SELECT state FROM tasks WHERE id='legacy'").Scan(&state); err != nil || state != "running" {
		t.Fatalf("failed attachment changed foreign task state: %s %v", state, err)
	}
}

func TestPersonalPlanCancellationStopsBeforeIssueOnly(t *testing.T) {
	for _, started := range []bool{false, true} {
		conn, req, _ := teamFixture(t)
		ctx := t.Context()
		if _, err := teamRunJournal(ctx, conn, req); err != nil {
			t.Fatal(err)
		}
		teamAction(t, conn, req, "claim", nil)
		teamAction(t, conn, req, "creating", func(v *teamRunRequest) {
			v.Result = teamStartResult(req, `,"personal":true,"platform_origin":"`+req.PlatformOrigin+`"`)
		})
		platform := func(v *teamRunRequest) { v.PlatformID = 42 }
		teamAction(t, conn, req, "created", platform)
		if started {
			teamAction(t, conn, req, "issue", platform)
		}
		changed, err := Schedule(ctx, conn, QueueRequest{Operation: "cancel", TaskID: req.TaskID, Requester: "web"})
		if started {
			checkDesktopFailure(t, err, 409)
			if changed {
				t.Fatal("false personal cancellation")
			}
			var cancelled bool
			if e := conn.QueryRowContext(ctx, "SELECT cancel_requested FROM tasks WHERE id=?", req.TaskID).Scan(&cancelled); e != nil || cancelled {
				t.Fatal("modified cancellation after issue", e)
			}
		} else if err != nil || !changed {
			t.Fatal("did not stop before dispatch", err)
		}
	}
}

func TestTeamRunKeepsCheckedEnvironment(t *testing.T) {
	conn, req, _ := teamFixture(t)
	req.PlatformDevice = "pc-example:4"
	if _, err := teamRunJournal(t.Context(), conn, req); err != nil {
		t.Fatal(err)
	}
	teamAction(t, conn, req, "claim", nil)
	extras := fmt.Sprintf(`,"personal":true,"target":"board","script_sha256":%q,"environment":`, strings.Repeat("e", 64))
	const env = `{"boot_id":"11223344-0000-4000-8000-000000000001","debian":true,"gnome":true,"chip":"K3","memtester":true}`
	for _, bad := range []string{"null", "{}", strings.Replace(env, "K3", "other", 1), strings.Replace(env, "11223344", "x", 1),
		strings.Replace(env, "}", `,"medium":"emmc"}`, 1), strings.Replace(env, "}", `,"medium":"sd"}`, 1),
		strings.Replace(env, "true", "null", 1), strings.Replace(env, "}", `,"output":"unexpected"}`, 1)} {
		q := teamRunRequest{Action: "creating", TaskID: req.TaskID, Actor: req.Actor, Result: teamStartResult(req, extras+bad)}
		if _, err := teamRunJournal(t.Context(), conn, q); err != invalidTeamRun {
			t.Fatalf("invalid probe accepted %v", err)
		}
	}
	teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, extras+env) })
	platform := func(v *teamRunRequest) { v.PlatformID = 42 }
	teamAction(t, conn, req, "created", platform)
	teamAction(t, conn, req, "issue", platform)
	status := 2
	teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { platform(v); v.PlatformStatus = &status })
	finish := extras + env + `,"platform_task_id":42,"completed_rounds":2,"recent_rounds":[{"round":1,"status":"passed"},{"round":2,"status":"passed"}]`
	q := teamRunRequest{Action: "finish", TaskID: req.TaskID, Actor: req.Actor, Result: teamStartResult(req, strings.Replace(finish, "11223344", "11223345", 1))}
	if _, err := teamRunJournal(t.Context(), conn, q); err != staleTeamRun {
		t.Fatalf("changed boot accepted %v", err)
	}
	teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Result = teamStartResult(req, finish) })
	var chip string
	if err := conn.QueryRowContext(t.Context(), `SELECT json_extract(result,'$.environment.chip') FROM tasks WHERE id=?`, req.TaskID).Scan(&chip); err != nil || chip != "K3" {
		t.Fatalf("lost environment %q %v", chip, err)
	}
}

func TestTeamRunBeforeCreateIsProvenOnlyBeforeIntent(t *testing.T) {
	for _, phase := range []string{"pending", "creating", "created"} {
		t.Run(phase, func(t *testing.T) {
			conn, req, _ := teamFixture(t)
			if _, err := teamRunJournal(t.Context(), conn, req); err != nil {
				t.Fatal(err)
			}
			teamAction(t, conn, req, "claim", nil)
			if phase != "pending" {
				teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = teamStartResult(req, "") })
			}
			if phase == "created" {
				teamAction(t, conn, req, "created", func(v *teamRunRequest) { v.PlatformID = 42 })
			}
			teamAction(t, conn, req, "finish", func(v *teamRunRequest) { v.Error = "fixture stopped" })
			var result []byte
			if err := conn.QueryRowContext(t.Context(), "SELECT result FROM tasks WHERE id=?", req.TaskID).Scan(&result); err != nil {
				t.Fatal(err)
			}
			var evidence struct {
				Created  *bool  `json:"platform_created"`
				CaseID   int64  `json:"case_id"`
				Personal bool   `json:"personal"`
				Total    int    `json:"total_rounds"`
				Cleanup  bool   `json:"cleanup_confirmed"`
				Outcome  string `json:"_task_outcome"`
			}
			if err := json.Unmarshal(result, &evidence); err != nil {
				t.Fatal(err)
			}
			if phase == "pending" {
				if evidence.Created == nil || *evidence.Created || evidence.CaseID != req.CaseID || !evidence.Personal || evidence.Total != req.Rounds || !evidence.Cleanup || evidence.Outcome != "not-issued" {
					t.Error("missing pre-creation evidence")
				}
			} else if evidence.Created != nil {
				t.Error("unknown or completed creation was treated as unsubmitted")
			}
		})
	}
}
