//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationdb"
	_ "modernc.org/sqlite"
)

func boardIdentityFixture(t *testing.T) *sql.Conn {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	for _, statement := range []string{
		"PRAGMA foreign_keys=ON",
		stationdb.LinkLeasesTable,
		"CREATE TABLE managed_ports(path TEXT PRIMARY KEY,id TEXT UNIQUE NOT NULL,connection_id TEXT UNIQUE NOT NULL)",
		"CREATE TABLE boards(serial TEXT PRIMARY KEY,label TEXT UNIQUE,info,first_seen,last_seen,last_path,last_dev)",
		"CREATE TABLE identity_conflicts(serial TEXT PRIMARY KEY,detected)",
		"CREATE TABLE log_aliases(serial REFERENCES boards(serial) ON UPDATE CASCADE ON DELETE CASCADE,kind,name,alias,PRIMARY KEY(serial,kind,name))",
		"CREATE TABLE attachment_labels(port TEXT PRIMARY KEY,label)",
		"CREATE TABLE connection_identities(connection_id TEXT PRIMARY KEY,serial REFERENCES boards(serial),identified)",
		"CREATE TABLE events(id INTEGER PRIMARY KEY,serial REFERENCES boards(serial),ts,actor,action,detail)",
		"CREATE TABLE commands(serial REFERENCES boards(serial),command,PRIMARY KEY(serial,command))",
		"CREATE TABLE sessions(sid TEXT PRIMARY KEY,serial REFERENCES boards(serial))",
		"CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY,serial,task_id)",
		"CREATE TABLE task_targets(task_id,serial,connection_id,PRIMARY KEY(task_id,serial,connection_id))",
		"CREATE TABLE flash_resource_holds(resource TEXT PRIMARY KEY)",
	} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func TestBoardIdentityAttachesNewSerialGenerationWithoutRewritingBoard(t *testing.T) {
	conn, ctx := boardIdentityFixture(t), t.Context()
	oldGeneration, newGeneration := "first-attachment", "second-attachment"
	board := boardIdentityRequest{Action: "bind", Serial: "FIXTURE-ALPHA",
		ConnectionID: &oldGeneration, Info: json.RawMessage(`{"serial":"FIXTURE-ALPHA","hostname":"saved-name"}`)}
	before, err := mutateBoardIdentity(ctx, conn, board)
	if err != nil {
		t.Fatal(err)
	}
	attach := boardIdentityRequest{Action: "attach-connection", Serial: board.Serial, ConnectionID: &newGeneration}
	for range 2 {
		reply, err := mutateBoardIdentity(ctx, conn, attach)
		if err != nil || reply.Changed == nil || !*reply.Changed {
			t.Fatalf("could not register attachment: %+v %v", reply, err)
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	after, err := readBoardRegistryRow(ctx, tx, board.Serial)
	if err != nil || after == nil || after.LastSeen != before.Board.LastSeen || after.Label != before.Board.Label ||
		!bytes.Equal(after.Info, before.Board.Info) {
		t.Fatalf("attachment rewrote board metadata: %+v %v", after, err)
	}
	for _, generation := range []string{oldGeneration, newGeneration} {
		if err := boardValidateTarget(ctx, tx, board.Serial, generation); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	attach.Serial = "NOT-REGISTERED"
	_, err = mutateBoardIdentity(ctx, conn, attach)
	checkDesktopFailure(t, err, 409)
	board.Serial, board.Info, board.ConnectionID = "FIXTURE-BETA", json.RawMessage(`{"serial":"FIXTURE-BETA"}`), nil
	if _, err := mutateBoardIdentity(ctx, conn, board); err != nil {
		t.Fatal(err)
	}
	attach.Serial = board.Serial
	_, err = mutateBoardIdentity(ctx, conn, attach)
	checkDesktopFailure(t, err, 409)
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "mark-conflict", Serial: board.Serial}); err != nil {
		t.Fatal(err)
	}
	unverified := "unverified-attachment"
	attach.ConnectionID = &unverified
	_, err = mutateBoardIdentity(ctx, conn, attach)
	checkDesktopFailure(t, err, 409)
}

func TestBoardRenamePreservesIdentityAndAuditsOnlyChange(t *testing.T) {
	conn, ctx := boardIdentityFixture(t), t.Context()
	generation := "fixture-identified-connection"
	alpha := "alpha"
	beta := "beta"
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "bind", Serial: "FIXTURE-ALPHA",
		ConnectionID: &generation, Label: &alpha, Info: json.RawMessage(`{"serial":"FIXTURE-ALPHA"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{Action: "bind", Serial: "FIXTURE-BETA",
		Label: &beta, Info: json.RawMessage(`{"serial":"FIXTURE-BETA"}`)}); err != nil {
		t.Fatal(err)
	}
	rename := boardIdentityRequest{Action: "rename", Serial: "FIXTURE-ALPHA", ConnectionID: &generation, Label: &beta}
	_, err := mutateBoardIdentity(ctx, conn, rename)
	checkDesktopFailure(t, err, 409)
	pending := "fixture-pending-connection"
	newLabel := "Beta"
	rename.Label, rename.ConnectionID = &newLabel, &pending
	_, err = mutateBoardIdentity(ctx, conn, rename)
	checkDesktopFailure(t, err, 409)
	rename.ConnectionID = &generation
	for i := 0; i < 2; i++ {
		reply, err := mutateBoardIdentity(ctx, conn, rename)
		if err != nil || reply.Board == nil || reply.Board.Serial != rename.Serial || reply.Board.Label != newLabel {
			t.Fatalf("board rename changed identity: %+v %v", reply, err)
		}
	}
	attachment := boardIdentityRequest{Action: "rename-attachment", Label: &newLabel, Path: "fixture-uart", ConnectionID: &generation}
	_, err = mutateBoardIdentity(ctx, conn, attachment)
	checkDesktopFailure(t, err, 409)
	attachment.ConnectionID = &pending
	reply, err := mutateBoardIdentity(ctx, conn, attachment)
	if err != nil || reply.Board != nil || reply.Label != newLabel {
		t.Fatalf("attachment annotation invented identity: %+v %v", reply, err)
	}
	var auditCount, mappedCount int
	if err := conn.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM events WHERE serial='FIXTURE-ALPHA' AND actor='web'
			AND action='board-label-changed' AND json_extract(detail,'$.label')='Beta'),
		(SELECT count(*) FROM connection_identities WHERE serial='FIXTURE-ALPHA' AND connection_id=?)`,
		generation).Scan(&auditCount, &mappedCount); err != nil || auditCount != 1 || mappedCount != 1 {
		t.Fatalf("wrong audit or changed identity: %d %d %v", auditCount, mappedCount, err)
	}
	rename.Actor = "shared-agent/1234567890abcdef"
	label := "Maintained"
	rename.Label = &label
	for i := 0; i < 2; i++ {
		if _, err := mutateBoardIdentity(ctx, conn, rename); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE serial=?
		AND actor=? AND action='board-label-changed'`, rename.Serial, rename.Actor).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("maintainer label audit count = %d, %v", auditCount, err)
	}
}

func TestBoardIdentityBindsGenerationAndOnlyProvenArtifacts(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	for _, statement := range []string{
		"INSERT INTO attachment_labels VALUES('fixture-uart','rack-label')",
		"INSERT INTO task_targets VALUES('single','','fixture-generation'),('multi','','fixture-generation'),('multi','peer','peer-generation')",
		"INSERT INTO transfer_artifacts VALUES('single','','single'),('multi','','multi'),('staged','',NULL),('owned','prior','single')",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	connection := "fixture-generation"
	bind := boardIdentityRequest{Action: "bind", Serial: "FIXTURE-ONE", Path: "fixture-uart",
		Device: "/dev/example", ConnectionID: &connection, Info: json.RawMessage(`{"serial":"FIXTURE-ONE","hostname":"synthetic"}`)}
	first, err := mutateBoardIdentity(ctx, conn, bind)
	if err != nil || first.Board == nil || first.Board.Label != "rack-label" || first.Board.FirstSeen != first.Board.LastSeen {
		t.Fatalf("unexpected board bind: %+v %v", first.Board, err)
	}
	bind.Path, bind.Device = "fixture-renumbered-uart", "/dev/example2"
	next, err := mutateBoardIdentity(ctx, conn, bind)
	if err != nil || next.Board == nil || next.Board.FirstSeen != first.Board.FirstSeen ||
		next.Board.Label != first.Board.Label || next.Board.LastDev != bind.Device {
		t.Fatalf("identity refresh rewrote the original history: %+v %v", next.Board, err)
	}
	other := bind
	other.Serial, other.Info = "FIXTURE-TWO", json.RawMessage(`{"serial":"FIXTURE-TWO"}`)
	_, err = mutateBoardIdentity(ctx, conn, other)
	checkDesktopFailure(t, err, 409)
	var serial, artifacts string
	var boardCount int
	err = conn.QueryRowContext(ctx, `SELECT
		(SELECT serial FROM connection_identities WHERE connection_id=?),(SELECT COUNT(*) FROM boards),
		(SELECT group_concat(id||':'||serial) FROM (SELECT id,serial FROM transfer_artifacts ORDER BY id))`,
		connection).Scan(&serial, &boardCount, &artifacts)
	if err != nil || serial != bind.Serial || boardCount != 1 || artifacts != "multi:,owned:prior,single:FIXTURE-ONE,staged:" {
		t.Fatalf("failed rebind changed the registry: %q %d %q %v", serial, boardCount, artifacts, err)
	}
}

func TestBoardIdentityConflictAndPromotionPreserveHistory(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	oldConnection := "old-uart-generation"
	old := boardIdentityRequest{Action: "bind", Serial: "FIXTURE-PROVISIONAL", Path: "fixture-uart",
		Info:         json.RawMessage(`{"serial":"FIXTURE-PROVISIONAL","serial_source":"boot-marker","identity_status":"provisional"}`),
		ConnectionID: &oldConnection}
	attached, err := mutateBoardIdentity(ctx, conn, old)
	if err != nil || attached.Board == nil {
		t.Fatalf("missing provisional archive: %+v %v", attached, err)
	}
	for _, statement := range []string{
		"INSERT INTO sessions VALUES('history','FIXTURE-PROVISIONAL')",
		"INSERT INTO commands VALUES('FIXTURE-PROVISIONAL','uname')",
		"INSERT INTO task_targets VALUES('historical','FIXTURE-PROVISIONAL','historical-generation')",
		"INSERT INTO transfer_artifacts VALUES('history','FIXTURE-PROVISIONAL','historical')",
		"INSERT INTO flash_resource_holds VALUES('board:FIXTURE-PROVISIONAL')",
	} {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	conflictRequest := boardIdentityRequest{Action: "mark-conflict", Serial: old.Serial}
	conflict, err := mutateBoardIdentity(ctx, conn, conflictRequest)
	if err != nil || conflict.DetectedAt == nil {
		t.Fatalf("missing conflict evidence: %+v %v", conflict, err)
	}
	repeated, err := mutateBoardIdentity(ctx, conn, conflictRequest)
	if err != nil || repeated.DetectedAt == nil || *repeated.DetectedAt != *conflict.DetectedAt {
		t.Fatalf("repeated detection overwrote the timestamp: %+v %v", repeated, err)
	}
	old.ConflictResolution = &boardConflictResolution{Serial: old.Serial, Actor: "web",
		Reason: "Factory label verified", DetectedAt: *conflict.DetectedAt + 1}
	_, err = mutateBoardIdentity(ctx, conn, old)
	checkDesktopFailure(t, err, 409)
	old.ConflictResolution.DetectedAt = *conflict.DetectedAt
	if _, err := mutateBoardIdentity(ctx, conn, old); err != nil {
		t.Fatal(err)
	}
	newConnection := "new-uart-generation"
	promote := boardIdentityRequest{Action: "promote", OldSerial: old.Serial, Serial: "FIXTURE-EEPROM",
		Path: old.Path, Device: "/dev/example", ConnectionID: &newConnection,
		Info: json.RawMessage(`{"serial":"FIXTURE-EEPROM","serial_source":"eeprom-onie","identity_status":"confirmed"}`)}
	_, err = mutateBoardIdentity(ctx, conn, promote)
	checkDesktopFailure(t, err, 409)
	if _, err := conn.ExecContext(ctx, "DELETE FROM flash_resource_holds"); err != nil {
		t.Fatal(err)
	}
	upgraded, err := mutateBoardIdentity(ctx, conn, promote)
	if err != nil || upgraded.Board == nil || upgraded.Board.Serial != promote.Serial ||
		upgraded.Board.Label != attached.Board.Label || upgraded.Board.FirstSeen != attached.Board.FirstSeen {
		t.Fatalf("promotion failed: %+v %v", upgraded, err)
	}
	for _, query := range []string{
		"SELECT serial FROM sessions",
		"SELECT serial FROM commands",
		"SELECT serial FROM transfer_artifacts",
		"SELECT serial FROM events WHERE action='identity-conflict-resolved'",
		"SELECT serial FROM events WHERE action='identity-promoted'",
		"SELECT serial FROM connection_identities WHERE connection_id='historical-generation'",
	} {
		var serial string
		if err := conn.QueryRowContext(ctx, query).Scan(&serial); err != nil || serial != promote.Serial {
			t.Fatalf("failed to preserve ownership for %q: %q %v", query, serial, err)
		}
	}
	var historical string
	if err := conn.QueryRowContext(ctx, "SELECT serial FROM task_targets").Scan(&historical); err != nil ||
		historical != old.Serial {
		t.Fatalf("promotion rewrote the historical task target: %q %v", historical, err)
	}
}

func TestArchiveAliasWritesAreVisibleInOriginalRegistry(t *testing.T) {
	conn := boardIdentityFixture(t)
	ctx := t.Context()
	serial, name := "FIXTURE-ALIAS", "serial-20260401.log"
	if _, err := mutateBoardIdentity(ctx, conn, boardIdentityRequest{
		Action: "bind", Serial: serial, Info: json.RawMessage(`{"serial":"FIXTURE-ALIAS"}`),
	}); err != nil {
		t.Fatal(err)
	}
	change := boardIdentityRequest{Action: "set-log-alias", Serial: serial, Actor: "shared-agent/1234567890abcdef",
		ArchiveAlias: &boardArchiveAlias{Kind: "file", Name: name, Alias: "夜间记录"}}
	for _, want := range []string{"夜间记录", "重命名", "", ""} {
		change.ArchiveAlias.Alias = want
		result, err := mutateBoardIdentity(ctx, conn, change)
		if err != nil || result.Changed == nil || !*result.Changed {
			t.Fatalf("save alias %q = %+v, %v", want, result, err)
		}
		aliases, err := lookupArchiveAliases(ctx, conn, serial)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(*aliases) != 0 || want != "" &&
			(len(*aliases) != 1 || (*aliases)[0] != *change.ArchiveAlias) {
			t.Fatalf("read alias %q = %+v", want, *aliases)
		}
	}
	change.ArchiveAlias.Alias = "line\nfeed"
	if _, err := mutateBoardIdentity(ctx, conn, change); err == nil {
		t.Fatal("accepted control character in archive alias")
	}
	var events int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM events WHERE serial=?
		AND actor=? AND action='log-alias-changed' AND json_extract(detail,'$.name')=?`,
		serial, change.Actor, name).Scan(&events); err != nil || events != 3 {
		t.Fatalf("maintainer alias audit count = %d, %v", events, err)
	}
}

func TestBoardIdentityWireWritesThroughPinnedBoardRuntime(t *testing.T) {
	conn := boardIdentityFixture(t)
	frames := `{"version":1,"sequence":1,"operation":"board-identity","action":"bind","serial":"FIXTURE-WIRE","connection_id":"fixture-generation","info":{"serial":"FIXTURE-WIRE"}}` + "\n" +
		`{"version":1,"sequence":2,"operation":"board-identity","action":"record-adb-path","serial":"FIXTURE-WIRE","path":"2-9.1"}` + "\n" +
		`{"version":1,"sequence":3,"operation":"board-identity","action":"touch","serial":"FIXTURE-WIRE"}` + "\n"
	var output bytes.Buffer
	if err := ServeBoardRegistry(t.Context(), strings.NewReader(frames), &output, conn); err != nil {
		t.Fatal(err)
	}
	if data := output.String(); strings.Count(data, `"status":200`) != 3 ||
		!strings.Contains(data, `"last_seen":`) || !strings.Contains(data, `"changed":true`) {
		t.Fatalf("malformed board identity replies: %q", output.String())
	}
	directory, err := loadBoardDirectory(t.Context(), conn)
	if err != nil || len(directory.Boards) != 1 || directory.Boards[0].Serial != "FIXTURE-WIRE" ||
		directory.ADBUSBPaths["FIXTURE-WIRE"] != "2-9.1" {
		t.Fatalf("pinned owner did not expose committed identity: %+v %v", directory, err)
	}
	output.Reset()
	if err := ServeRegistry(t.Context(), strings.NewReader(frames), &output, conn); err != nil ||
		strings.Count(output.String(), `"status":400`) != 3 {
		t.Fatalf("generic registry unexpectedly exposed identity writes: %q %v", output.String(), err)
	}
}

func TestBoardCatalogueIgnoresActiveFlashOSEvidence(t *testing.T) {
	conn, board := boardLeaseFixture(t)
	for _, query := range []string{
		"CREATE TABLE flash_details(task_id PRIMARY KEY REFERENCES tasks(id),document)",
		"INSERT INTO tasks(id,kind,state,created,updated) VALUES" +
			"('previous','flash','completed',1,2.5),('queued','flash','queued',2,3),('working','flash','running',3,4)",
		"INSERT INTO task_board_targets SELECT id,'mock-board' FROM tasks",
		`INSERT INTO flash_details VALUES
			('previous','{"system_os":"debian","write_result":"completed"}'),
			('queued','{"system_os":"buildroot","write_result":"completed"}'),
			('working','{"system_os":"bianbu","write_result":"running"}')`,
	} {
		if _, err := conn.ExecContext(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	req := boardDirectoryRequest{Action: "latest-flash-os", Serial: &board.Serial}
	reply, err := readBoardDirectory(t.Context(), conn, req)
	if err != nil || reply.FlashOS == nil || *reply.FlashOS != (boardFlashOS{Family: "debian", Updated: 2.5}) {
		t.Fatalf("unexpected latest flash OS evidence: %+v %v", reply.FlashOS, err)
	}
	req.Port = &board.ConnectionID
	_, err = readBoardDirectory(t.Context(), conn, req)
	checkDesktopFailure(t, err, 400)
}
