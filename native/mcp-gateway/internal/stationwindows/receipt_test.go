//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestStationStopReceipt(t *testing.T) {
	for _, state := range []string{"stop-failed", "stopped", "replaced"} {
		t.Run(state, func(t *testing.T) {
			base := t.TempDir()
			run := random(16)
			if err := write(base, receipt, record{"run_id": run, "backend_pid": 42, "state": "running"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- Stop(ctx, base) }()
			var id string
			for id == "" {
				select {
				case err := <-done:
					t.Fatal("stop returned before receiving a reply", err)
				case <-time.After(10 * time.Millisecond):
					id, _ = read(base, shutdown)["id"].(string)
				}
			}
			if !validID(id) || read(base, shutdown)["run_id"] != run {
				t.Fatal("invalid shutdown request")
			}
			// Neither a partial write nor an earlier failure in this run
			// confirms the current request. Keep the same request in flight.
			if err := os.WriteFile(filepath.Join(base, receipt), []byte(`{"state":"stop-failed",`), 0600); err != nil {
				t.Fatal(err)
			}
			if read(base, receipt) != nil {
				t.Fatal("accepted incomplete receipt")
			}
			reply := record{"run_id": run, "state": "stop-failed", "shutdown_result": "accepted", "shutdown_id": random(16)}
			if err := write(base, receipt, reply); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				t.Fatal("accepted unrelated failure", err)
			case <-time.After(200 * time.Millisecond):
			}
			reply["shutdown_id"] = id
			if state == "replaced" {
				reply["run_id"] = random(16)
			} else {
				reply["state"] = state
			}
			if err := write(base, receipt, reply); err != nil {
				t.Fatal(err)
			}
			err := <-done
			if ctx.Err() != nil || read(base, shutdown)["id"] != id {
				t.Fatal("timed out or resubmitted shutdown")
			}
			switch state {
			case "stop-failed":
				if !errors.Is(err, errStopFailed) {
					t.Fatal("did not report matching failure", err)
				}
			case "stopped":
				if err != nil {
					t.Fatal(err)
				}
			case "replaced":
				if err == nil || errors.Is(err, errStopFailed) {
					t.Fatal("accepted reply from another supervisor", err)
				}
			}
		})
	}
}
