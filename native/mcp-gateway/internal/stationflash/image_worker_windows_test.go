package stationflash

import (
	"errors"
	"os"
	"os/exec"
	"testing"

	"decklab/mcp-gateway/internal/stationowner"
)

// Release the parent handle as if the collector had exited. The marker
// must survive startWindowsGroup changing the process creation flags.
func TestImageWorkerMarkerSurvivesCollector(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_BLOCK_IMAGE_HELPER") == "1" {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		os.Exit(0)
	}
	base := t.TempDir()
	id := "abcde123abcde123abcde123"
	if stationowner.CheckInterruptedTask(base, id, false) == nil {
		t.Fatal("untracked worker accepted")
	}
	ctx, finish, err := stationowner.TrackImageWorker(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	defer finish()
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(program, "-test.run=^TestImageWorkerMarkerSurvivesCollector$")
	cmd.Env = append(os.Environ(), "DECKLAB_TEST_BLOCK_IMAGE_HELPER=1")
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	if err = stationowner.InheritTask(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	stop, err := startGroup(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		stop()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	finish()
	if err = stationowner.CheckInterruptedTask(base, id, true); !errors.Is(err, stationowner.ErrBusy) {
		t.Fatal("worker still owns the marker", err)
	}
	input.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if err = stationowner.CheckInterruptedTask(base, id, true); err != nil {
		t.Fatal(err)
	}
}
