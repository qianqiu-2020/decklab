package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"regexp"
	"strings"
	"unicode/utf8"
)

const artifactColumns = "id,actor,serial,direction,name,size,received,sha256,state,task_id,created,updated"
const artifactFrom = " FROM transfer_artifacts"
const liveArtifacts = "('receiving','sealing','ready','claimed','writing','available')"

const artifactUsageSQL = `SELECT COUNT(*),COALESCE(SUM(size),0),COALESCE(SUM(size-received),0)
		FROM transfer_artifacts WHERE state IN ` + liveArtifacts

var artifactID = regexp.MustCompile(`^[a-f0-9]{24}$`)

type artifactRecord struct {
	ID        string  `json:"id"`
	Actor     string  `json:"actor"`
	Serial    string  `json:"serial"`
	Direction string  `json:"direction"`
	Name      string  `json:"name"`
	Size      int64   `json:"size"`
	Received  int64   `json:"received"`
	SHA256    string  `json:"sha256"`
	State     string  `json:"state"`
	TaskID    *string `json:"task_id"`
	Created   float64 `json:"created"`
	Updated   float64 `json:"updated"`
}

type artifactVersion struct {
	Serial   string  `json:"serial"`
	Size     int64   `json:"size"`
	Received int64   `json:"received"`
	State    string  `json:"state"`
	TaskID   *string `json:"task_id"`
	Updated  float64 `json:"updated"`
}

type artifactChanges struct {
	Size     *int64  `json:"size"`
	Received *int64  `json:"received"`
	SHA256   *string `json:"sha256"`
	State    *string `json:"state"`
	// An empty string clears the task association.
	TaskID  *string  `json:"task_id"`
	Updated *float64 `json:"updated"`
}

type artifactReservation struct {
	LocalArchive bool    `json:"local_archive,omitempty"`
	Direction    string  `json:"direction"`
	Name         string  `json:"name"`
	Size         int64   `json:"size"`
	TaskID       *string `json:"task_id"`
	MaxFile      int64   `json:"max_file"`
	MaxFiles     int64   `json:"max_files"`
	MaxTotal     int64   `json:"max_total"`
	Free         int64   `json:"free"`
	MinFree      int64   `json:"min_free"`
}

type artifactJournalRequest struct {
	Action   string               `json:"action"`
	ID       string               `json:"id"`
	Actor    string               `json:"actor"`
	Serial   *string              `json:"serial"`
	Reserve  *artifactReservation `json:"reserve"`
	Expected *artifactVersion     `json:"expected"`
	Change   *artifactChanges     `json:"change"`
	After    string               `json:"after"`
	Scan     string               `json:"scan"`
}

type artifactTaskState struct {
	State     string `json:"state"`
	Protected bool   `json:"protected"`
}

type artifactScanRow struct {
	Artifact  artifactRecord `json:"artifact"`
	Temporary bool           `json:"temporary"`
}

type artifactJournalReply struct {
	Artifact *artifactRecord    `json:"artifact,omitempty"`
	Rows     *[]artifactScanRow `json:"rows,omitempty"`
	Task     *artifactTaskState `json:"task,omitempty"`
	Mutation bool               `json:"-"`
}

type artifactScanner interface {
	Scan(...any) error
}

type artifactQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func scanArtifact(source artifactScanner, row *artifactRecord, extra ...any) error {
	fields := []any{&row.ID, &row.Actor, &row.Serial, &row.Direction, &row.Name, &row.Size, &row.Received,
		&row.SHA256, &row.State, &row.TaskID, &row.Created, &row.Updated}
	return source.Scan(append(fields, extra...)...)
}

func readArtifact(ctx context.Context, db artifactQueryer, id string) (*artifactRecord, error) {
	var row artifactRecord
	err := scanArtifact(db.QueryRowContext(ctx, "SELECT "+artifactColumns+artifactFrom+" WHERE id=?", id), &row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &QueueFailure{404, "artifact not found"}
	}
	if err != nil {
		return nil, err
	}
	return &row, nil
}

func ownsArtifact(row *artifactRecord, actor string, serial *string) bool {
	sharedUpload := actor == "web" && row.Serial == "" && row.Direction == "upload"
	return (actor == "web" || row.Actor == actor) &&
		(serial == nil || row.Serial == *serial || sharedUpload)
}

func artifactTask(ctx context.Context, db artifactQueryer, id string) (*artifactTaskState, error) {
	var result artifactTaskState
	err := db.QueryRowContext(ctx, `SELECT coalesce((SELECT state FROM tasks WHERE id=?),''),
		EXISTS(SELECT 1 FROM flash_resource_holds WHERE task_id=?)`, id, id).Scan(&result.State, &result.Protected)
	return &result, err
}

func reserveArtifact(ctx context.Context, tx *sql.Tx, req artifactJournalRequest) (*artifactRecord, error) {
	r := req.Reserve
	if !validArtifactOwner(req) || req.Serial == nil ||
		(r.Direction != "upload" && r.Direction != "download") || r.Size < 0 || r.MaxFiles < 1 ||
		r.MaxFile < 1 || r.Size > r.MaxFile || r.MaxTotal < r.MaxFile || r.Free < 0 || r.MinFree < 0 {
		return nil, &QueueFailure{413, "invalid artifact direction or size"}
	}
	if len(r.Name) == 0 || len(r.Name) > 255 || strings.ContainsFunc(r.Name, func(char rune) bool {
		return char < 32 || char == 127 || char == '/' || char == '\\'
	}) {
		return nil, &QueueFailure{400, "invalid artifact filename"}
	}
	state := "receiving"
	if r.Direction == "download" {
		if r.TaskID == nil {
			return nil, &QueueFailure{400, "download artifact requires a task"}
		}
		state = "writing"
	}
	if err := validateArtifactTask(ctx, tx, r.TaskID); err != nil {
		return nil, err
	}
	// The bytes already exist on the controller. Keep the same logical file
	// and transfer limits, but don't reserve a second copy on the spool disk.
	var received int64
	if r.LocalArchive {
		if req.Actor != "web" || *req.Serial != "" || r.Direction != "upload" || r.Size <= 0 || r.TaskID == nil {
			return nil, badImagePrepare
		}
		binding, err := nativeImagePrepareBinding(ctx, tx, *r.TaskID)
		if err != nil {
			return nil, err
		}
		if binding.Operation != controllerImageImport || binding.ArtifactID != "" {
			return nil, staleImagePrepare
		}
		received = r.Size
	}
	var count, used, remaining int64
	if err := tx.QueryRowContext(ctx, artifactUsageSQL).Scan(&count, &used, &remaining); err != nil {
		return nil, err
	}
	if count >= r.MaxFiles || used > r.MaxTotal-r.Size {
		return nil, &QueueFailure{413, "artifact quota exceeded"}
	}
	if r.Free < r.MinFree || remaining > r.Free-r.MinFree || r.Size-received > r.Free-r.MinFree-remaining {
		return nil, &QueueFailure{503, "insufficient free space for artifact"}
	}
	now := desktopJournalTime()
	result, err := tx.ExecContext(ctx, `INSERT INTO transfer_artifacts (`+artifactColumns+`)
		VALUES(?,?,?,?,?,?,?,'',?,?,?,?) ON CONFLICT(id) DO NOTHING`,
		req.ID, req.Actor, *req.Serial, r.Direction, r.Name, r.Size, received, state, r.TaskID, now, now)
	if err != nil {
		return nil, err
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if inserted != 1 {
		return nil, &QueueFailure{409, "artifact ID already reserved"}
	}
	return readArtifact(ctx, tx, req.ID)
}

func validateArtifactTask(ctx context.Context, tx *sql.Tx, id *string) error {
	if id == nil {
		return nil
	}
	if !artifactID.MatchString(*id) {
		return &QueueFailure{400, "invalid artifact task"}
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?)", *id).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return &QueueFailure{400, "invalid artifact task"}
	}
	return nil
}

func sameArtifactTask(a, b *string) bool {
	return (a == nil && b == nil) || (a != nil && b != nil && *a == *b)
}

func changedArtifact(row *artifactRecord, expected *artifactVersion) bool {
	return row.Serial != expected.Serial || row.Size != expected.Size || row.Received != expected.Received ||
		row.State != expected.State || row.Updated != expected.Updated || !sameArtifactTask(row.TaskID, expected.TaskID)
}

func artifactTransitionAllowed(before, after artifactRecord) bool {
	if before.State == after.State {
		writable := before.State == "receiving" || before.State == "writing"
		return (writable || before.Received == after.Received && before.Size == after.Size) &&
			(before.Size == after.Size || before.State == "writing" && after.Size == before.Received) &&
			(sameArtifactTask(before.TaskID, after.TaskID) || before.State == "ready" && after.TaskID == nil)
	}
	if before.Received != after.Received || before.Size != after.Size {
		return false
	}
	switch after.State {
	case "writing":
		return before.State == "receiving" && before.TaskID != nil && sameArtifactTask(before.TaskID, after.TaskID)
	case "sealing":
		return (before.State == "receiving" || before.State == "writing") && before.Received == before.Size &&
			sameArtifactTask(before.TaskID, after.TaskID)
	case "ready":
		return before.Direction == "upload" && (before.State == "sealing" &&
			sameArtifactTask(before.TaskID, after.TaskID) || before.State == "claimed" && after.TaskID == nil)
	case "available":
		return before.Direction == "download" && before.State == "sealing" && sameArtifactTask(before.TaskID, after.TaskID)
	case "claimed":
		return before.Direction == "upload" && before.State == "ready" && after.TaskID != nil
	case "consumed":
		return before.State == "claimed" && sameArtifactTask(before.TaskID, after.TaskID)
	case "deleted":
		return before.State != "claimed" && before.State != "writing" && before.State != "sealing" &&
			sameArtifactTask(before.TaskID, after.TaskID)
	case "expired":
		return (before.State == "ready" || before.State == "receiving" || before.State == "available") &&
			sameArtifactTask(before.TaskID, after.TaskID)
	case "failed":
		return strings.Contains(liveArtifacts, "'"+before.State+"'") && sameArtifactTask(before.TaskID, after.TaskID)
	default:
		return false
	}
}

func changeArtifact(ctx context.Context, tx *sql.Tx, req artifactJournalRequest) (*artifactRecord, error) {
	current, err := readArtifact(ctx, tx, req.ID)
	if err != nil {
		return nil, err
	}
	if changedArtifact(current, req.Expected) {
		return nil, &QueueFailure{409, "artifact changed before metadata was committed"}
	}
	row, c := *current, req.Change
	if c.Size != nil {
		row.Size = *c.Size
	}
	if c.Received != nil {
		row.Received = *c.Received
	}
	if c.SHA256 != nil {
		row.SHA256 = *c.SHA256
	}
	if c.State != nil {
		row.State = *c.State
	}
	if c.TaskID != nil {
		row.TaskID = c.TaskID
		if *row.TaskID == "" {
			row.TaskID = nil
		}
	}
	if c.Updated != nil {
		row.Updated = *c.Updated
	}
	sealed := current.State == "sealing" && (row.State == "ready" || row.State == "available")
	if row.Size < 0 || row.Size > current.Size || row.Received < current.Received || row.Received > row.Size ||
		row.Received-current.Received > 1<<20 || row.Updated < 0 || math.IsNaN(row.Updated) || math.IsInf(row.Updated, 0) ||
		!artifactTransitionAllowed(*current, row) || (sealed && !desktopDigest.MatchString(row.SHA256)) ||
		(!sealed && row.SHA256 != current.SHA256) {
		return nil, &QueueFailure{409, "invalid artifact transition"}
	}
	if !sameArtifactTask(row.TaskID, current.TaskID) {
		if err := validateArtifactTask(ctx, tx, row.TaskID); err != nil {
			return nil, err
		}
	}
	if current.TaskID != nil && current.State != row.State &&
		(row.State == "deleted" || row.State == "expired" || row.State == "failed") {
		task, err := artifactTask(ctx, tx, *current.TaskID)
		if err != nil {
			return nil, err
		}
		inFlightDownload := current.State == "available" && row.State != "failed" &&
			(task.State == "running" || task.State == "queued")
		if task.Protected || inFlightDownload {
			return nil, &QueueFailure{409, "artifact is owned by an active task"}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE transfer_artifacts SET size=?,received=?,sha256=?,state=?,task_id=?,updated=? WHERE id=?`,
		row.Size, row.Received, row.SHA256, row.State, row.TaskID, row.Updated, row.ID)
	return &row, err
}

// Keep the original temporary snapshot criteria. Other available downloads
// retain their full expiry window.
const temporaryArtifactSnapshot = `(direction='download' AND state='available' AND EXISTS(
	SELECT 1 FROM flash_details f JOIN tasks t ON t.id=f.task_id
	WHERE f.task_id=transfer_artifacts.task_id
	  AND json_extract(f.document,'$.temporary_snapshot')=1
	  AND transfer_artifacts.id=json_extract(f.document,'$.nor_before.artifact.id')
	  AND coalesce(json_extract(f.document,'$.retain_backup'),0)=0
	  AND coalesce(json_extract(f.document,'$.selection_request.retain_backup'),0)=0
	  AND coalesce(json_extract(f.document,'$.recovery_required'),0)=0
	  AND (t.state='completed' OR (t.state IN ('failed','cancelled')
	       AND json_extract(f.document,'$.write_result')='not-started'))))`

func scanArtifactJournal(ctx context.Context, conn *sql.Conn, req artifactJournalRequest) (*[]artifactScanRow, error) {
	query := "SELECT " + artifactColumns + ",0" + artifactFrom + " WHERE id>?"
	order := " ORDER BY id LIMIT 128"
	switch req.Scan {
	case "expire":
		query = "SELECT " + artifactColumns + "," + temporaryArtifactSnapshot + artifactFrom +
			" WHERE id>? AND state IN ('receiving','ready','available')"
	case "flash-ready":
		query += " AND direction='upload' AND state IN ('ready','claimed')"
		order = " ORDER BY updated DESC LIMIT 100"
	}
	rows, err := conn.QueryContext(ctx, query+order, req.After)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]artifactScanRow, 0)
	for rows.Next() {
		var item artifactScanRow
		if err := scanArtifact(rows, &item.Artifact, &item.Temporary); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return &result, rows.Err()
}

func validArtifactOwner(req artifactJournalRequest) bool {
	return req.Actor != "" && utf8.RuneCountInString(req.Actor) <= 80 &&
		(req.Serial == nil || len(*req.Serial) <= 100)
}

func artifactJournal(ctx context.Context, conn *sql.Conn, req artifactJournalRequest) (artifactJournalReply, error) {
	switch {
	case req.Action == "read" && artifactID.MatchString(req.ID) && validArtifactOwner(req):
		row, err := readArtifact(ctx, conn, req.ID)
		if err == nil && !ownsArtifact(row, req.Actor, req.Serial) {
			err = &QueueFailure{404, "artifact not found"}
		}
		return artifactJournalReply{Artifact: row}, err
	case req.Action == "reserve" && artifactID.MatchString(req.ID) && req.Reserve != nil:
		row, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (*artifactRecord, error) {
			return reserveArtifact(ctx, tx, req)
		})
		return artifactJournalReply{Artifact: row, Mutation: true}, err
	case req.Action == "change" && artifactID.MatchString(req.ID) && req.Expected != nil && req.Change != nil:
		row, err := desktopTransaction(ctx, conn, func(tx *sql.Tx) (*artifactRecord, error) {
			return changeArtifact(ctx, tx, req)
		})
		return artifactJournalReply{Artifact: row, Mutation: true}, err
	case req.Action == "task" && artifactID.MatchString(req.ID):
		task, err := artifactTask(ctx, conn, req.ID)
		return artifactJournalReply{Task: task}, err
	case req.Action == "scan" && (req.After == "" || artifactID.MatchString(req.After)) &&
		(req.Scan == "recover" || req.Scan == "expire" || req.Scan == "flash-ready" && req.After == ""):
		rows, err := scanArtifactJournal(ctx, conn, req)
		return artifactJournalReply{Rows: rows}, err
	default:
		return artifactJournalReply{}, &QueueFailure{400, "invalid artifact registry request"}
	}
}
