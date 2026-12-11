//go:build decklab_registry_slice

package stationentry

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

func TestSlotAnyUARTIsAdvertisedOnlyByBoardOwners(t *testing.T) {
	// The collector skips the preselected UART only when the owner says so;
	// a desktop-only or read-only attachment never admits board tasks.
	for runtime, want := range map[string]bool{"": false, desktopRuntime: false, boardRuntime: true, stationRuntime: true} {
		if got := slotAnyUARTReady(runtime, false); got != want {
			t.Fatalf("slotAnyUARTReady(%q) = %t, want %t", runtime, got, want)
		}
	}
	if !slotAnyUARTReady(productionRuntime, true) {
		t.Fatal("the production owner must advertise slot_any_uart")
	}
}

func TestIdentifyBatchIsAdvertisedOnlyByBoardOwners(t *testing.T) {
	// The collector refuses a batch unless the owner advertises it; an older
	// owner would answer the unknown operation with a generic 400.
	for runtime, want := range map[string]bool{"": false, desktopRuntime: false, boardRuntime: true, stationRuntime: true} {
		if got := identifyBatchReady(runtime, false); got != want {
			t.Fatalf("identifyBatchReady(%q) = %t, want %t", runtime, got, want)
		}
	}
	if !identifyBatchReady(productionRuntime, true) {
		t.Fatal("the production owner must advertise identify_batch")
	}
}

func TestPairSlotControlIsAdvertisedOnlyByBoardOwners(t *testing.T) {
	// The collector refuses the pair-only mode unless the owner advertises
	// it, so an older owner is never reset against before the action fails.
	for runtime, want := range map[string]bool{"": false, desktopRuntime: false, boardRuntime: true, stationRuntime: true} {
		if got := pairSlotControlReady(runtime, false); got != want {
			t.Fatalf("pairSlotControlReady(%q) = %t, want %t", runtime, got, want)
		}
	}
	if !pairSlotControlReady(productionRuntime, true) {
		t.Fatal("the production owner must advertise pair_slot_control")
	}
}

func TestRegistryAttachmentAcceptsOnlyItsPrivateProtocol(t *testing.T) {
	for _, example := range []struct {
		name     string
		version  int
		op       string
		runtime  string
		handles  []int
		accepted bool
	}{
		{name: "old read-only fixture", version: 1, op: "attach", accepted: true},
		{name: "old station fixture", version: 1, op: "attach", runtime: "station", accepted: true},
		{name: "guarded station fixture", version: 2, op: "attach", runtime: "station", handles: []int{123, 3, 4}, accepted: true},
		{name: "guarded production probe", version: 2, op: "prepare", runtime: "production", handles: []int{123, 3, 4}, accepted: true},
		{name: "production attach denied", version: 2, op: "attach", runtime: "production", handles: []int{123, 3, 4}},
		{name: "no lifetime handle", version: 2, op: "attach", runtime: "station", handles: []int{123, 3}},
		{name: "duplicated handle", version: 2, op: "attach", runtime: "station", handles: []int{123, 3, 3}},
		{name: "stdio is not a guard", version: 2, op: "attach", runtime: "station", handles: []int{123, 1, 4}},
		{name: "legacy cannot send guards", version: 1, op: "attach", runtime: "station", handles: []int{123, 3, 4}},
	} {
		t.Run(example.name, func(t *testing.T) {
			frame := map[string]any{"version": example.version, "operation": example.op,
				"epoch": strings.Repeat("a", 32), "application_id": registryAppID, "schema": 16}
			if example.runtime != "" {
				frame["runtime"] = example.runtime
			}
			keys := []string{"parent_pid", "guard_handle", "parent_watch"}
			for index, value := range example.handles {
				frame[keys[index]] = value
			}
			packet, err := json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
			_, err = readRegistryAttach(bufio.NewReader(strings.NewReader(string(packet) + "\n")))
			if (err == nil) != example.accepted {
				t.Fatalf("attachment outcome: %v", err)
			}
		})
	}
}

func TestRegistryParentDeathUnblocksTrafficWithoutPipeEOF(t *testing.T) {
	signal := make(chan struct{})
	parent := &registryParent{wait: func(ctx context.Context) error {
		select {
		case <-signal:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	input, peer := io.Pipe()
	defer input.Close()
	defer peer.Close()
	ctx, reader, stop := watchRegistryParent(parent, input)
	defer stop()
	result := make(chan error, 1)
	go func() {
		var one [1]byte
		_, err := reader.Read(one[:])
		result <- err
	}()
	close(signal)
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) || ctx.Err() != context.Canceled {
			t.Fatalf("unblocked without confirmed context cancellation: %v %v", err, ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("closed parent kept the serving loop attached to the peer pipe")
	}
}

func TestProductionRegistryActivationBindsThePreparedEpoch(t *testing.T) {
	attach := registryAttach{Epoch: strings.Repeat("a", 32)}
	for name, packet := range map[string]string{
		"valid":         `{"version":2,"operation":"activate","epoch":"EPOCH"}`,
		"stale epoch":   `{"version":2,"operation":"activate","epoch":"previous"}`,
		"wrong version": `{"version":1,"operation":"activate","epoch":"EPOCH"}`,
		"task command":  `{"version":2,"operation":"query","epoch":"EPOCH"}`,
		"extra field":   `{"version":2,"operation":"activate","epoch":"EPOCH","task_id":"elsewhere"}`,
		"duplicate key": `{"version":2,"operation":"activate","epoch":"previous","epoch":"EPOCH"}`,
	} {
		t.Run(name, func(t *testing.T) {
			packet = strings.ReplaceAll(packet, "EPOCH", attach.Epoch)
			err := readRegistryActivation(bufio.NewReader(strings.NewReader(packet+"\n")), attach)
			if (err == nil) != (name == "valid") {
				t.Fatalf("activation result: %v", err)
			}
		})
	}
}
