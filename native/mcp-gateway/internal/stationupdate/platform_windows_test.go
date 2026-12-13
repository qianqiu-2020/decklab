package stationupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsStationSnapshotReader(t *testing.T) {
	s := &Service{Base: t.TempDir(), assets: &slots{identity: object{"edition": "community"}}}
	s.reload = func(context.Context) (object, error) {
		t.Fatal("unexpected Web reload")
		return nil, nil
	}
	path := filepath.Join(s.Base, "station-processes.json")
	if s.station(t.Context()) != nil {
		t.Fatal("accepted a missing snapshot for built-in Web")
	}
	const snapshot = "\xef\xbb\xbf" + `{"state":"running","web_compatibility":{"edition":"community"},"agent_pid":12,"backend_pid":13}`
	if err := os.WriteFile(path, []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"temporary", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			h, err := windows.CreateFile(name, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "persistent" {
				defer windows.CloseHandle(h)
				if s.station(t.Context()) != nil {
					t.Fatal("accepted an unreadable station receipt")
				}
				if restart, err := s.restart(t.Context()); restart != nil || err != errReady {
					t.Fatal("reload allowed without a valid snapshot")
				}
				return
			}
			closed := make(chan error, 1)
			time.AfterFunc(25*time.Millisecond, func() { closed <- windows.CloseHandle(h) })
			before := s.station(t.Context())
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
			if before["agent_pid"] != json.Number("12") || before["backend_pid"] != json.Number("13") {
				t.Fatal("temporary sharing violation lost the station snapshot")
			}
		})
	}
}

func TestWindowsWebReloadIdentity(t *testing.T) {
	const run = "11111111111111111111111111111111"
	before := object{"run_id": run, "agent_pid": json.Number("12"), "backend_pid": json.Number("13")}
	after := object{"run_id": run, "agent_pid": 12, "backend_pid": 13, "web_pid": 14}
	if !sameStationWorkers(before, after) {
		t.Fatal("rejected the original station")
	}
	for _, field := range []string{"run_id", "agent_pid", "backend_pid"} {
		old := after[field]
		after[field] = 99
		if field == "run_id" {
			after[field] = "22222222222222222222222222222222"
		}
		if sameStationWorkers(before, after) {
			t.Fatal("ignored changed", field)
		}
		after[field] = old
	}
	delete(before, "run_id")
	if !sameStationWorkers(before, after) {
		t.Fatal("rejected legacy snapshot without generation")
	}
}
