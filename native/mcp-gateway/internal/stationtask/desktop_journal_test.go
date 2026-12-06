package stationtask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestDesktopMutationsRequireDesktopRegistry(t *testing.T) {
	frames := strings.Join([]string{
		`{"version":1,"sequence":1,"operation":"accept-desktop","actor":"web","client_id":"web-1","serial":"desk-board","connection_id":"connection","request_id":"desktop-request-1","input_digest":"` + strings.Repeat("b", 64) + `","limit":4}`,
		`{"version":1,"sequence":2,"operation":"desktop-state","task_id":"` + testRegistryTask + `","event":"issue"}`,
		`{"version":1,"sequence":3,"operation":"recover-desktop"}`,
	}, "\n") + "\n"
	var legacy bytes.Buffer
	if err := serveRegistry(t.Context(), strings.NewReader(frames), &legacy, nil, nil); err != nil {
		t.Fatal(err)
	}
	legacyReplies := json.NewDecoder(&legacy)
	for i := 1; i <= 3; i++ {
		var reply registryReply
		if err := legacyReplies.Decode(&reply); err != nil || reply.Status != 400 || reply.Sequence != uint64(i) {
			t.Fatalf("legacy registry exposed desktop writes: %+v, %v", reply, err)
		}
	}
	var desktop bytes.Buffer
	err := serveRegistryWithDesktop(t.Context(), strings.NewReader(frames), &desktop, nil, nil, &desktopRegistryHandlers{
		accept: func(_ context.Context, a desktopAdmission) (desktopAdmissionResult, error) {
			if err := validateDesktopAdmission(a); err != nil {
				t.Fatal(err)
			}
			return desktopAdmissionResult{TaskID: testRegistryTask, Replayed: false}, nil
		},
		change: func(_ context.Context, request desktopTransition) (bool, error) {
			if request.TaskID != testRegistryTask || request.Event != "issue" {
				t.Fatalf("unexpected transition: %+v", request)
			}
			return false, &QueueFailure{409, "task cancelled"}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(&desktop)
	var accepted, denied, recoverDuringRun registryReply
	if err := decoder.Decode(&accepted); err != nil || accepted.Status != 200 ||
		accepted.Replayed == nil || accepted.TaskID != testRegistryTask || *accepted.Replayed {
		t.Fatalf("unexpected admission receipt: %+v, %v", accepted, err)
	}
	if err := decoder.Decode(&denied); err != nil || denied.Status != 409 || denied.Detail != "task cancelled" {
		t.Fatalf("unexpected cancellation response: %+v, %v", denied, err)
	}
	if err := decoder.Decode(&recoverDuringRun); err != nil || recoverDuringRun.Status != 400 {
		t.Fatalf("startup recovery was exposed as a runtime command: %+v, %v", recoverDuringRun, err)
	}
}

func TestDesktopTransitionRejectsSensitiveResult(t *testing.T) {
	for _, invalid := range []string{
		`{"session_id":"desktop-abc","action":"text","text":"private"}`,
		`{"session_id":"desktop-abc","action":"clipboard","text":"private"}`,
		`{"session_id":"desktop-abc","action":"clipboard","input_result":"sent","application_result":"observe-screen"}`,
		`{"session_id":"desktop-abc","action":"key","keys":["unnecessary"]}`,
		`{"session_id":"desktop-abc","action":"click","password":"private"}`,
		`{"session_id":"desktop-abc","action":"secret","application_result":{"output":"private"}}`,
		`{"session_id":"desktop-abc","action":"click","desktop_route":"server address"}`,
	} {
		_, err := validateDesktopTransition(desktopTransition{TaskID: testRegistryTask, Event: "update", Result: json.RawMessage(invalid)})
		var failure *QueueFailure
		if !errors.As(err, &failure) || failure.Status != 400 {
			t.Fatalf("accepted result outside the desktop receipt schema: %q", invalid)
		}
	}
	if got := desktopRecordedError("provider error containing private input", false); got != "desktop input failed" {
		t.Fatalf("provider error entered the persistent task receipt: %q", got)
	}
	receipt, err := decodeDesktopResult(json.RawMessage(`{"session_id":"desktop-abc","action":"click","desktop_route":"rdp-usb","input_result":"sent","application_result":"observe-screen"}`), true)
	if err != nil || string(receipt["desktop_route"]) != `"rdp-usb"` {
		t.Fatalf("valid desktop route was not retained: %v, %v", receipt, err)
	}
}

func TestDesktopAcceptanceDoesNotAcknowledgeAmbiguousCommit(t *testing.T) {
	frame := `{"version":1,"sequence":1,"operation":"accept-desktop","request_id":"desktop-request-1"}` + "\n"
	var output bytes.Buffer
	calls := 0
	err := serveRegistryWithDesktop(t.Context(), strings.NewReader(frame+frame), &output, nil, nil, &desktopRegistryHandlers{
		accept: func(context.Context, desktopAdmission) (desktopAdmissionResult, error) {
			calls++
			return desktopAdmissionResult{TaskID: testRegistryTask}, errors.Join(ErrJournalConnection,
				errors.New("commit result unavailable"))
		},
	})
	if !errors.Is(err, ErrJournalConnection) || calls != 1 || output.Len() != 0 {
		t.Fatalf("ambiguous acceptance was acknowledged or retried: error=%v, calls=%d, replies=%s", err, calls, &output)
	}
}
