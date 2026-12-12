//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
)

func preferenceFixture(t *testing.T) (*sql.Conn, boardLeaseRequest) {
	t.Helper()
	conn, board := boardLeaseFixture(t)
	for _, stmt := range []string{
		"ALTER TABLE boards ADD COLUMN label TEXT",
		"UPDATE boards SET label='before'",
		"CREATE UNIQUE INDEX board_labels ON boards(label)",
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY, label TEXT NOT NULL)",
		"CREATE TABLE probe_settings(port TEXT PRIMARY KEY, document TEXT NOT NULL)",
	} {
		if _, err := conn.ExecContext(t.Context(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	return conn, board
}

func TestDevicePreferencesRejectStaleDurableSnapshotAndAttachment(t *testing.T) {
	conn, board := preferenceFixture(t)
	ctx := t.Context()
	initial, err := devicePreferences(ctx, conn, devicePreferencesRequest{Action: "read"})
	if err != nil || initial.Snapshot == nil {
		t.Fatalf("read device preferences: %+v %v", initial, err)
	}
	req := devicePreferencesRequest{
		Action: "apply",
		Guard:  initial.Snapshot.Guard,
		Boards: map[string]preferenceBoard{board.Serial: {Label: "after"}},
	}
	if _, err := conn.ExecContext(ctx, "UPDATE boards SET label='intervening' WHERE serial=?", board.Serial); err != nil {
		t.Fatal(err)
	}
	_, err = devicePreferences(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	current, err := devicePreferences(ctx, conn, devicePreferencesRequest{Action: "read"})
	if err != nil || current.Snapshot == nil || current.Snapshot.Configuration.Boards[board.Serial].Label != "intervening" {
		t.Fatalf("intervening label was not preserved: %+v, %v", current, err)
	}
	req.Guard = current.Snapshot.Guard
	req.Connections = map[string]preferenceConnection{
		"port": {ConnectionID: "retired-connection", Serial: board.Serial},
	}
	_, err = devicePreferences(ctx, conn, req)
	checkDesktopFailure(t, err, 409)
	var events int
	if err := conn.QueryRowContext(ctx, "SELECT count(*) FROM events").Scan(&events); err != nil || events != 0 {
		t.Fatalf("stale request recorded an audit event: %d %v", events, err)
	}
}

func TestDevicePreferencesRollbackAndProtectStandaloneProbeField(t *testing.T) {
	conn, board := preferenceFixture(t)
	ctx := t.Context()
	for _, stmt := range []string{
		"INSERT INTO attachment_labels VALUES ('port','original-port')",
		"CREATE TRIGGER reject_preferences BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT,'injected'); END",
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	before, err := devicePreferences(ctx, conn, devicePreferencesRequest{Action: "read"})
	if err != nil || before.Snapshot == nil {
		t.Fatalf("read device preferences: %+v %v", before, err)
	}
	label := "replacement-port"
	req := devicePreferencesRequest{
		Action: "apply",
		Guard:  before.Snapshot.Guard,
		Boards: map[string]preferenceBoard{board.Serial: {Label: "after"}},
		Ports: map[string]preferencePort{"port": {
			Label: &label, Probe: json.RawMessage(`{"mode":"custom","command":"echo 校验"}`),
		}},
		Connections: map[string]preferenceConnection{
			"port": {ConnectionID: board.ConnectionID, Serial: board.Serial},
		},
	}
	_, err = devicePreferences(ctx, conn, req)
	checkDesktopFailure(t, err, 503)
	after, err := devicePreferences(ctx, conn, devicePreferencesRequest{Action: "read"})
	if err != nil || after.Snapshot == nil || after.Snapshot.Guard != before.Snapshot.Guard {
		t.Fatalf("failed audit must roll back all preference edits: %+v %v", after, err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TRIGGER reject_preferences"); err != nil {
		t.Fatal(err)
	}
	req.Boards, req.Origin = nil, "probe-settings"
	_, err = devicePreferences(ctx, conn, req)
	checkDesktopFailure(t, err, 400)
	port := req.Ports["port"]
	port.Label = nil
	req.Ports["port"] = port
	saved, err := devicePreferences(ctx, conn, req)
	if err != nil || !saved.Saved {
		t.Fatalf("save single live probe: %+v %v", saved, err)
	}
	after, err = devicePreferences(ctx, conn, devicePreferencesRequest{Action: "read"})
	if err != nil || after.Snapshot == nil {
		t.Fatalf("read saved probe: %+v %v", after, err)
	}
	port = after.Snapshot.Configuration.Ports["port"]
	probe, valid := readProbePreference(port.Probe)
	if port.Label == nil || *port.Label != "original-port" || !valid || probe.Command != "echo 校验" {
		t.Fatalf("standalone probe may only update that port's probe: %+v", port)
	}
	var count int
	err = conn.QueryRowContext(ctx, "SELECT count(*) FROM events WHERE serial=? AND actor='web' AND action='probe-settings' AND detail='custom'",
		board.Serial).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("standalone probe audit missing: %d %v", count, err)
	}
}

func TestRegistryProbeSettingsFailClosed(t *testing.T) {
	conn, _ := preferenceFixture(t)
	port := "fixture"
	req := boardDirectoryRequest{Action: "probe-settings", Port: &port}
	const manual = `{"mode":"manual","command":""}`
	for _, doc := range []string{"broken", "null", "{}", manual} {
		if _, err := conn.ExecContext(t.Context(), "INSERT OR REPLACE INTO probe_settings VALUES (?,?)", port, doc); err != nil {
			t.Fatal(err)
		}
		reply, err := readBoardDirectory(t.Context(), conn, req)
		if doc == manual {
			if err != nil || string(reply.Probe) != doc {
				t.Fatalf("valid settings lost: %v", err)
			}
		} else {
			checkDesktopFailure(t, err, 503)
		}
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := readBoardDirectory(t.Context(), conn, req); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("lost connection: %v", err)
	}
}
