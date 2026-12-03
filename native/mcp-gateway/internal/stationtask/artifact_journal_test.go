//go:build decklab_registry_slice

package stationtask

import (
	"database/sql"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

const testArtifactSchema = `CREATE TABLE transfer_artifacts(id TEXT PRIMARY KEY, actor TEXT NOT NULL, serial TEXT NOT NULL,
			direction TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, received INTEGER NOT NULL,
			sha256 TEXT NOT NULL, state TEXT NOT NULL, task_id TEXT REFERENCES tasks(id),
			created REAL NOT NULL, updated REAL NOT NULL)`

func artifactFixture(t *testing.T) *sql.Conn {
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
		"CREATE TABLE tasks(id TEXT PRIMARY KEY, state TEXT)",
		"CREATE TABLE flash_details(task_id TEXT REFERENCES tasks(id), document TEXT)",
		"CREATE TABLE flash_resource_holds(task_id TEXT REFERENCES tasks(id))",
		testArtifactSchema,
	} {
		if _, err := conn.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	return conn
}

func expectedArtifact(row *artifactRecord) *artifactVersion {
	return &artifactVersion{Serial: row.Serial, Size: row.Size, Received: row.Received, State: row.State,
		TaskID: row.TaskID, Updated: row.Updated}
}

func TestArtifactReserveScopeQuotaAndCAS(t *testing.T) {
	conn := artifactFixture(t)
	ctx := t.Context()
	id, serial := strings.Repeat("a", 24), "fixture"
	reservation := artifactReservation{Direction: "upload", Name: "payload.bin", Size: 5,
		MaxFile: 5, MaxFiles: 2, MaxTotal: 5, Free: 100}
	request := artifactJournalRequest{Action: "reserve", ID: id, Actor: "fixture-agent",
		Serial: &serial, Reserve: &reservation}
	created, err := artifactJournal(ctx, conn, request)
	if err != nil || !created.Mutation || created.Artifact.Received != 0 {
		t.Fatalf("reserve: %+v %v", created, err)
	}
	second := request
	second.ID = strings.Repeat("b", 24)
	_, err = artifactJournal(ctx, conn, second)
	checkDesktopFailure(t, err, 413)
	query := artifactJournalRequest{Action: "read", ID: id, Actor: "another-agent", Serial: &serial}
	_, err = artifactJournal(ctx, conn, query)
	checkDesktopFailure(t, err, 404)
	query.Actor = "fixture-agent"
	nextSerial := "promoted"
	if _, err := conn.ExecContext(ctx, "UPDATE transfer_artifacts SET serial=? WHERE id=?", nextSerial, id); err != nil {
		t.Fatal(err)
	}
	received := int64(2)
	advance := artifactJournalRequest{Action: "change", ID: id, Expected: expectedArtifact(created.Artifact),
		Change: &artifactChanges{Received: &received}}
	_, err = artifactJournal(ctx, conn, advance)
	checkDesktopFailure(t, err, 409)
	query.Serial = &nextSerial
	current, err := artifactJournal(ctx, conn, query)
	if err != nil || current.Artifact.Received != 0 {
		t.Fatalf("stale append changed metadata: %+v %v", current, err)
	}
	advance.Expected = expectedArtifact(current.Artifact)
	written, err := artifactJournal(ctx, conn, advance)
	if err != nil || written.Artifact.Received != 2 {
		t.Fatalf("append: %+v %v", written, err)
	}
	sealing := "sealing"
	_, err = artifactJournal(ctx, conn, artifactJournalRequest{Action: "change", ID: id,
		Expected: expectedArtifact(written.Artifact), Change: &artifactChanges{State: &sealing}})
	checkDesktopFailure(t, err, 409)
}

func TestArtifactExpiryReadsOriginalTemporaryAndHoldEvidence(t *testing.T) {
	conn := artifactFixture(t)
	ctx := t.Context()
	id, task := strings.Repeat("a", 24), strings.Repeat("b", 24)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{"INSERT INTO tasks VALUES(?, 'completed')", []any{task}},
		{"INSERT INTO flash_resource_holds VALUES(?)", []any{task}},
		{"INSERT INTO flash_details VALUES(?, ?)", []any{task,
			`{"temporary_snapshot":true,"nor_before":{"artifact":{"id":"` + id + `"}}}`}},
		{"INSERT INTO transfer_artifacts VALUES(?,'web','','download','fixture',2,2,'','available',?,1.0,1.0)", []any{id, task}},
	} {
		if _, err := conn.ExecContext(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	selection, err := artifactJournal(ctx, conn, artifactJournalRequest{Action: "scan", Scan: "expire"})
	if err != nil || len(*selection.Rows) != 1 || !(*selection.Rows)[0].Temporary {
		t.Fatalf("temporary snapshot did not survive projection: %+v %v", selection, err)
	}
	expired := "expired"
	expiry := artifactJournalRequest{Action: "change", ID: id,
		Expected: expectedArtifact(&(*selection.Rows)[0].Artifact), Change: &artifactChanges{State: &expired}}
	_, err = artifactJournal(ctx, conn, expiry)
	checkDesktopFailure(t, err, 409)
	if _, err := conn.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=?", task); err != nil {
		t.Fatal(err)
	}
	after, err := artifactJournal(ctx, conn, expiry)
	if err != nil || after.Artifact.State != "expired" || !sameArtifactTask(after.Artifact.TaskID, &task) {
		t.Fatalf("expiry did not retain task receipt: %+v %v", after, err)
	}
}
