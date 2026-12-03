package stationtask

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestOperationRecoveryRequiresOriginalRevisionAndBoardHolds(t *testing.T) {
	revision, stale := 10.0, 9.0
	operation := operationRecovery{Updated: revision, ExpectedUpdated: &revision, NeedsCleanup: true}
	row := recoverySnapshot{Kind: "ssh-command", State: "failed", Operation: &operation,
		Holds: []recoveryHold{{"board:board-a", "recovery"}, {"board-test-usb:1-2", "recovery"}}}
	want := recoveryPlan{Action: "release", Resources: []string{"board:board-a", "board-test-usb:1-2"},
		Audit: []string{"board-a"}}
	if got := planRecovery(row); !reflect.DeepEqual(got, want) {
		t.Fatalf("release = %+v, want %+v", got, want)
	}
	row.WorkerActive = true
	if got := planRecovery(row).Action; got != "changed" {
		t.Fatalf("active runner = %q", got)
	}
	row.WorkerActive = false
	row.Kind = "serial-command"
	if got := planRecovery(row).Action; got != "unready" {
		t.Fatalf("foreign resource = %q", got)
	}
	operation.ExpectedUpdated = &stale
	if got := planRecovery(row).Action; got != "changed" {
		t.Fatalf("stale revision = %q", got)
	}
	operation.SameReason, operation.PreviousUpdated = true, &stale
	if got := planRecovery(row).Action; got != "replay" {
		t.Fatalf("same confirmation = %q", got)
	}
}

func TestFlashRecoveryRequiresOriginalAttemptAndReturnsExactClaims(t *testing.T) {
	flash := flashRecovery{Attempt: "attempt-one", ExpectedAttempt: "attempt-one",
		Claims: []string{"upload-one", "upload-two"}, AuditTargets: []string{"board-a"}}
	row := recoverySnapshot{Kind: "flash", State: "interrupted", Flash: &flash,
		Holds: []recoveryHold{{"flash-target:attachment-a", "recovery"}}}
	if got := planRecovery(row).Action; got != "artifact-service" {
		t.Fatalf("missing cleanup service = %q", got)
	}
	flash.ArtifactService = true
	want := recoveryPlan{Action: "release", Resources: []string{"flash-target:attachment-a"},
		Claims: flash.Claims, Audit: flash.AuditTargets}
	if got := planRecovery(row); !reflect.DeepEqual(got, want) {
		t.Fatalf("release = %+v, want %+v", got, want)
	}
	row.Holds[0].State = "active"
	if got := planRecovery(row).Action; got != "unready" {
		t.Fatalf("active hold = %q", got)
	}
	row.Holds = nil
	flash.PreviousAttempt = flash.ExpectedAttempt
	if got := planRecovery(row).Action; got != "replay" {
		t.Fatalf("original released attempt = %q", got)
	}
	flash.ExpectedAttempt = "attempt-two"
	if got := planRecovery(row).Action; got != "changed" {
		t.Fatalf("different attempt = %q", got)
	}
	if _, err := Evaluate(json.RawMessage(`{"event":"recover-holds"}`)); err == nil {
		t.Fatal("missing recovery snapshot was accepted")
	}
}
