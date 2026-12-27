//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestEnterRefreshesOnlyStoredCommands(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprint("perBoard=", shard), func(t *testing.T) {
			f := apiStation(t, shard)
			args := object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "console", "sid": "serial"}
			for _, step := range []struct {
				input   string
				changed bool
			}{
				{"\r", false}, {"\r\n", false}, {"echo ", false}, {"ok", false}, {"\r", true},
				{"discard\x03\r", false}, {" ignored\r", false}, {"echo --password fixture\r", false},
				{"a\x7f\r", false}, {"echo ok\r\n\r", true},
			} {
				args["data"] = step.input
				reply := f.call(t, "session-send", args, 200)
				f.expect(t, step.input)
				if reply["commands_changed"] != step.changed || reply["written"] != float64(len(step.input)) {
					t.Fatalf("unexpected command refresh: %v", reply)
				}
			}
			cmds := f.call(t, "commands?serial=BOARD-1", nil, 200)["commands"].([]any)
			if len(cmds) != 1 || cmds[0].(object)["command"] != "echo ok" || cmds[0].(object)["use_count"] != float64(2) {
				t.Fatal("command history did not match acknowledged writes")
			}
		})
	}
}

func TestDirectoryAndConsoleReadWhileWriterBusy(t *testing.T) {
	opts := Options{Base: t.TempDir(), Directory: t.TempDir()}
	first := virtualPort(t, opts.Directory, "demo")
	prepareStation(t, opts, first, virtualPort(t, opts.Directory, "other"))
	f := openAPIStation(t, opts, first)
	f.call(t, "session-send", object{"serial": "BOARD-1", "connection_id": f.a.id, "client_id": "console", "sid": "serial", "data": "echo ok\r"}, 200)
	f.expect(t, "echo ok\r")
	// Hold the collector's writer gate without an external database or
	// any change to wiring. Display reads must still see committed state.
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- f.s.registry.CommitWiring(t.Context(), map[string]bool{}, nil, "", func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	select {
	case err := <-done:
		t.Fatal("could not hold writer", err)
	case <-entered:
	}
	defer func() {
		close(release)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	v := view{f.a, f.a.board}
	if inv := f.s.inventory(ctx, true, false); inv["registry_degraded"] != false || len(inv["devices"].([]object)) != 2 {
		t.Fatal("a busy writer made the station read-only")
	}
	if _, err := f.s.readOwner(ctx, v); err != nil {
		t.Fatal(err)
	}
	cmds, err := f.s.commands(request{ctx: ctx}, v)
	if err != nil || cmds["commands"] == nil {
		t.Fatal("commands waited for the writer", err)
	}
}
