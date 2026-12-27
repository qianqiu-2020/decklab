//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestFlashRecoveryWhilePreviousExecutorAlive(t *testing.T) {
	const rid = "fixture-sequence"
	const name = "DECKLAB_TEST_FAKE_COLLECTOR"
	r := request{ctx: t.Context(), owner: true, actor: "web"}
	if base := os.Getenv(name); base != "" {
		execute := stationflash.Executor(filepath.Join(base, "fake-worker"), filepath.Join(base, "requests-root"))
		s := newTestStation(t, Options{Base: base, Directory: base})
		s.config.FlashFlags = func(context.Context) map[string]bool { return map[string]bool{"custom_fastboot_sequence": true} }
		s.config.Flash = func(ctx context.Context, op string, q object, sink stationflash.EventSink) (object, error) {
			if op == "discover" {
				return singleUSB(testUSB(20, "")), nil
			}
			return execute(ctx, op, q, sink)
		}
		rows, err := s.scanFlash(t.Context(), true)
		if err != nil || len(rows) != 1 {
			t.Fatal(err, rows)
		}
		r.data = object{"action": "sequence-save", "name": "fixture", "script": "getvar version"}
		_, saved, err := s.fastboot(r)
		if err != nil {
			t.Fatal(err)
		}
		p := saved["preset"].(stationartifact.Preset)
		r.data = object{"action": "sequence-run", "id": p.ID, "revision": p.Revision, "request_id": rid, "target_id": rows[0].ID, "target_generation": rows[0].Generation}
		if status, _, err := s.fastboot(r); err != nil || status != 202 {
			t.Fatal(err, status)
		}
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			if _, err := os.Stat(filepath.Join(base, "ready")); err == nil {
				os.Exit(84) // abrupt loss of the collector only, without Close
			}
		}
		t.Fatal("the simulated worker did not start")
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const fake = `#!/bin/sh
[ "$1" = fastboot-sequence ] || exit 2
cd "${0%/*}" || exit 3
: > ready
i=0
while [ ! -e finish ] && [ "$i" -lt 200 ]; do /bin/sleep 0.05; i=$((i+1)); done
: > finished
`
	if err := os.WriteFile(filepath.Join(base, "fake-worker"), []byte(fake), 0700); err != nil {
		t.Fatal(err)
	}
	finish := func() { _ = os.WriteFile(filepath.Join(base, "finish"), nil, 0600) }
	defer finish()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	parent := exec.Command(exe, "-test.run=^TestFlashRecoveryWhilePreviousExecutorAlive$")
	parent.Env = append(os.Environ(), name+"="+base)
	parent.Stdout, parent.Stderr = os.Stdout, os.Stderr
	if err = parent.Run(); parent.ProcessState == nil || parent.ProcessState.ExitCode() != 84 {
		t.Fatal(err)
	}
	s := newTestStation(t, Options{Base: base, Directory: base})
	requestID := rid
	d, err := s.registry.Receipt(t.Context(), stationtask.ReceiptQuery{Actor: "web", RequestID: &requestID})
	if err != nil || d.Task == nil || d.Task.State != "interrupted" || string(d.Task.Outcome) != `"unknown"` || len(d.Task.FlashTargets) != 1 {
		t.Fatal(err, d.Task)
	}
	id, target := d.Task.ID, d.Task.FlashTargets[0]
	r.data = object{"id": id, "attempt_id": id, "target_id": target.TargetID, "target_generation": target.Generation, "reason": "fixture", "confirm_stopped": true}
	var failure *stationtask.QueueFailure
	if _, err = s.recoverFlash(r); !errors.As(err, &failure) || failure.Status != 409 {
		t.Fatal("released a live worker", err)
	}
	if err = s.requireStopped(&stationtask.TaskReceipt{ID: randomID()}); err != nil {
		t.Fatal("unrelated task blocked", err)
	}
	if _, err = s.readJob(r, id); err != nil {
		t.Fatal(err)
	}
	finish()
	for deadline := time.Now().Add(3 * time.Second); ; {
		if _, err = s.recoverFlash(r); err == nil {
			break
		}
		if !errors.As(err, &failure) || failure.Status != 409 || time.Now().After(deadline) {
			t.Fatal("could not recover after exit", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = os.Stat(filepath.Join(base, "finished")); err != nil {
		t.Fatal(err)
	}
	if _, err = s.recoverFlash(r); err != nil {
		t.Fatal("recovery replay", err)
	}
	after, err := s.registry.Receipt(t.Context(), stationtask.ReceiptQuery{Actor: "web", TaskID: &id})
	if err != nil || after.Task == nil || pendingRecovery(after.Task) || after.Task.State != "interrupted" || string(after.Task.Outcome) != `"unknown"` {
		t.Fatal("recovery changed the original outcome", err, after.Task)
	}
}

func TestFlashRecoveryUsesSlotWorker(t *testing.T) {
	base, id := t.TempDir(), randomID()
	s := &Station{config: Options{Base: base}}
	ctx, finish := stationowner.WithTask(t.Context(), base, id)
	cmd := new(exec.Cmd)
	if err := stationowner.InheritTask(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	reader := &stationtask.TaskReceipt{
		ID: randomID(), Kind: "flash-inspect",
		Flash: []byte(`{"native_eeprom":"native-flash-eeprom-read-v1","parent_task_id":"` + id + `"}`),
	}
	var failure *stationtask.QueueFailure
	if err := s.requireStopped(reader); !errors.As(err, &failure) || failure.Status != 409 {
		t.Fatal("did not protect the reader's worker", err)
	}
	finish()
	if err := s.requireStopped(reader); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cmd.ExtraFiles[0].Name(), 0700); err != nil {
		t.Fatal(err)
	}
	if err := s.requireStopped(reader); !errors.As(err, &failure) || failure.Status != 503 {
		t.Fatal("unknown worker state accepted", err)
	}
}
