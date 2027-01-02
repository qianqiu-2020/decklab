//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestImageRecoveryScopeRequiresUnambiguousRecordedPackage(t *testing.T) {
	id, artifact := strings.Repeat("3", 24), strings.Repeat("a", 24)
	d := imagePrepareDetails{NativeImagePrepare: true, Operation: "image-preparation", AttemptID: id,
		ArtifactID: artifact, ImageSHA256: strings.Repeat("0", 64), WriteResult: "not-started"}
	flash, _ := json.Marshal(d)
	target := taskTarget{Serial: "test-board", ConnectionID: imagePrepareTarget + artifact}
	row := TaskReceipt{ID: id, Kind: imagePrepareKind, Flash: flash, Targets: []taskTarget{target}}
	if scope := row.ImageRecoveryScope(); len(scope) != 1 || scope[0] != target.Serial {
		t.Fatal(scope)
	}
	for _, mutate := range []func(*TaskReceipt){
		func(r *TaskReceipt) { r.Targets[0].Serial = "" },
		func(r *TaskReceipt) { r.Targets[0].ConnectionID = imagePrepareTarget + id },
		func(r *TaskReceipt) { r.Targets = append(r.Targets, target) },
		func(r *TaskReceipt) { r.BoardTargets = []string{"another-board"} },
		func(r *TaskReceipt) { r.ID = artifact },
		func(r *TaskReceipt) { r.Kind = "flash" },
		func(r *TaskReceipt) { r.Flash = nil },
	} {
		invalid := row
		invalid.Targets = []taskTarget{target}
		mutate(&invalid)
		if scope := invalid.ImageRecoveryScope(); len(scope) != 0 {
			t.Errorf("invalid scope %v for %v", scope, invalid)
		}
	}
}

func TestNativeImagePreparationUsesOneDurableHostTask(t *testing.T) {
	for _, interruption := range []string{"completed", "lost-receipt", "before-launch"} {
		t.Run(interruption, func(t *testing.T) {
			ctx := t.Context()
			db, _ := boardJournalFixture(t)
			image, sha := strings.Repeat("3", 24), strings.Repeat("a", 64)
			if _, err := db.ExecContext(ctx, testArtifactSchema); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts VALUES
				(?,'web','','upload','Example.zip',48,48,?,'ready',NULL,1,1)`, image, sha); err != nil {
				t.Fatal(err)
			}
			req := imagePrepareRequest{Action: "accept", ArtifactID: image, desktopAdmission: desktopAdmission{
				Actor: "web", RequestID: "image-prep-test-01", InputDigest: strings.Repeat("b", 64), Limit: 2}}
			admitted, err := imagePrepareJournal(ctx, db, req)
			if err != nil || admitted.TaskID == nil || admitted.Replayed {
				t.Fatalf("accept: %+v, %v", admitted, err)
			}
			id := *admitted.TaskID
			again, err := imagePrepareJournal(ctx, db, req)
			if err != nil || !again.Replayed || again.TaskID == nil || *again.TaskID != id {
				t.Fatalf("replay: %+v, %v", again, err)
			}
			conflict := req
			conflict.InputDigest = strings.Repeat("c", 64)
			_, err = imagePrepareJournal(ctx, db, conflict)
			checkDesktopFailure(t, err, 409)
			foreign := req
			foreign.Actor = "fixture-agent"
			_, err = imagePrepareJournal(ctx, db, foreign)
			checkDesktopFailure(t, err, 409)
			latest := req
			latest.Action, latest.Actor = "latest", "fixture-agent"
			if reply, err := imagePrepareJournal(ctx, db, latest); err != nil || reply.TaskID != nil {
				t.Fatalf("foreign latest: %+v, %v", reply, err)
			}
			change := imagePrepareRequest{Action: "state", Event: "begin", TaskID: id, desktopAdmission: desktopAdmission{Actor: "web"}}
			if interruption != "before-launch" {
				claim := QueueRequest{TaskID: id, Operation: "claim", TracksOutcome: true}
				if ok, err := Schedule(ctx, db, claim); err != nil || !ok {
					t.Fatalf("claim: %t, %v", ok, err)
				}
				if response, err := imagePrepareJournal(ctx, db, change); err != nil || !response.Changed {
					t.Fatalf("begin: %+v, %v", response, err)
				}
				if _, err := db.ExecContext(ctx, `UPDATE transfer_artifacts SET state='claimed',task_id=? WHERE id=?`, id, image); err != nil {
					t.Fatal(err)
				}
			}
			if interruption == "completed" {
				change.Event = "release"
				if response, err := imagePrepareJournal(ctx, db, change); err != nil || !response.Changed {
					t.Fatalf("release: %+v, %v", response, err)
				}
				change.Event = "complete"
				change.Result = json.RawMessage(fmt.Sprintf(`{"artifact":{"id":%q,"name":"Example.zip","sha256":%q,"serial":"","state":"ready","size":48},"preparation":{"expanded_files":{"FW.bin":"FW"}}}`, image, sha))
				if response, err := imagePrepareJournal(ctx, db, change); err != nil || !response.Changed {
					t.Fatalf("complete: %+v, %v", response, err)
				}
			} else if count, err := RecoverBoard(ctx, db); err != nil || count != 1 {
				t.Fatalf("restart: %d, %v", count, err)
			}
			var state, outcome, hold string
			if err := db.QueryRowContext(ctx, `SELECT state,json_extract(result,'$._task_outcome'),
				coalesce((SELECT state FROM flash_resource_holds WHERE task_id=t.id),'')
				FROM tasks t WHERE id=?`, id).Scan(&state, &outcome, &hold); err != nil {
				t.Fatal(err)
			}
			switch interruption {
			case "completed":
				if state != "completed" || outcome != "acknowledged" || hold != "" {
					t.Fatalf("completion: %s %s %s", state, outcome, hold)
				}
			case "before-launch":
				if state != "interrupted" || outcome != "not-issued" || hold != "" {
					t.Fatalf("before launch: %s %s %s", state, outcome, hold)
				}
			case "lost-receipt":
				if state != "interrupted" || outcome != "unknown" || hold != "recovery" {
					t.Fatalf("lost: %s %s %s", state, outcome, hold)
				}
				req.RequestID = "image-prep-test-02"
				_, err = imagePrepareJournal(ctx, db, req)
				checkDesktopFailure(t, err, 423)
				change.Action, change.AttemptID, change.Stopped, change.Reason = "recover", id, true, "confirmed original loader stopped"
				change.Actor = "fixture-agent"
				_, err = imagePrepareJournal(ctx, db, change)
				checkDesktopFailure(t, err, 403)
				change.Actor = "web"
				if _, err = imagePrepareJournal(ctx, db, change); err != nil {
					t.Fatal(err)
				}
				row, err := readArtifact(ctx, db, image)
				if err != nil || row.TaskID != nil || row.State != "ready" {
					t.Fatalf("claim recovery: %+v, %v", row, err)
				}
				if resumed, err := imagePrepareJournal(ctx, db, req); err != nil || resumed.TaskID == nil || *resumed.TaskID == id {
					t.Fatalf("next preparation: %+v, %v", resumed, err)
				}
			}
		})
	}
}
