//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestControllerImportReplaysOldTaskAndFencesOutput(t *testing.T) {
	ctx := t.Context()
	db, _ := boardJournalFixture(t)
	if _, err := db.ExecContext(ctx, testArtifactSchema); err != nil {
		t.Fatal(err)
	}
	req := imagePrepareRequest{Action: "accept-import", desktopAdmission: desktopAdmission{
		Actor: "web", RequestID: "fixture-original-import", InputDigest: strings.Repeat("a", 64), Limit: 2}}
	admission, err := imagePrepareJournal(ctx, db, req)
	if err != nil || admission.TaskID == nil || admission.Replayed {
		t.Fatalf("admission: %+v, %v", admission, err)
	}
	id := *admission.TaskID
	claim := QueueRequest{TaskID: id, Operation: "claim", TracksOutcome: true}
	if changed, err := Schedule(ctx, db, claim); !changed || err != nil {
		t.Fatalf("claim: %t, %v", changed, err)
	}
	foreign, output, sha := strings.Repeat("b", 24), strings.Repeat("c", 24), strings.Repeat("d", 64)
	if _, err := db.ExecContext(ctx, `INSERT INTO transfer_artifacts VALUES
		(?,'web','','upload','Import.zip',48,48,'','receiving',NULL,1,1),
		(?,'web','','upload','Import.zip',48,48,'','receiving',?,1,1)`, foreign, output, id); err != nil {
		t.Fatal(err)
	}
	binding := imagePrepareRequest{Action: "state", Event: "bind-import-output", TaskID: id,
		ArtifactID: foreign, desktopAdmission: desktopAdmission{Actor: "web"}}
	_, err = imagePrepareJournal(ctx, db, binding)
	checkDesktopFailure(t, err, 409)
	binding.ArtifactID = output
	if reply, err := imagePrepareJournal(ctx, db, binding); err != nil || !reply.Changed {
		t.Fatalf("bind: %+v, %v", reply, err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE transfer_artifacts SET state='ready',sha256=?,task_id=NULL`, sha); err != nil {
		t.Fatal(err)
	}
	result := func(artifact string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"artifact":{"id":%q,"name":"Import.zip","size":48,"sha256":%q,"serial":"","state":"ready"},"preparation_task":null}`, artifact, sha))
	}
	binding.Event, binding.Result = "complete", result(foreign)
	_, err = imagePrepareJournal(ctx, db, binding)
	checkDesktopFailure(t, err, 400)
	binding.Result = result(output)
	if reply, err := imagePrepareJournal(ctx, db, binding); err != nil || !reply.Changed {
		t.Fatalf("complete: %+v, %v", reply, err)
	}
	// A completed task created by Python need not have native flash details.
	if _, err := db.ExecContext(ctx, `DELETE FROM flash_details WHERE task_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if reply, err := imagePrepareJournal(ctx, db, req); err != nil || !reply.Replayed || reply.TaskID == nil || *reply.TaskID != id {
		t.Fatalf("old completed task did not replay: %+v, %v", reply, err)
	}
	req.Action = "match-import"
	if reply, err := imagePrepareJournal(ctx, db, req); err != nil || reply.TaskID == nil || *reply.TaskID != id {
		t.Fatalf("old completed import was not found: %+v, %v", reply, err)
	}
	for _, action := range []string{"accept", "match"} {
		req.Action, req.ArtifactID = action, output
		_, err = imagePrepareJournal(ctx, db, req)
		checkDesktopFailure(t, err, 409)
	}
}
