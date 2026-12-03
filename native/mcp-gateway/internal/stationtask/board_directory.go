package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

type boardRegistryRecord struct {
	Serial    string          `json:"serial"`
	Label     string          `json:"label"`
	Info      json.RawMessage `json:"info"`
	FirstSeen float64         `json:"first_seen"`
	LastSeen  float64         `json:"last_seen"`
	LastPath  string          `json:"last_path"`
	LastDev   string          `json:"last_dev"`
}

type boardDirectoryRequest struct {
	Action string  `json:"action"`
	Serial *string `json:"serial"`
	Port   *string `json:"port"`
}

type boardDirectorySnapshot struct {
	Boards      []boardRegistryRecord `json:"boards"`
	ADBUSBPaths map[string]string     `json:"adb_usb_paths"`
}

type boardDirectoryRecord struct {
	Board      *boardRegistryRecord `json:"board"`
	DetectedAt *float64             `json:"detected_at"`
}

type boardDirectoryReply struct {
	Snapshot *boardDirectorySnapshot `json:"snapshot,omitempty"`
	Record   *boardDirectoryRecord   `json:"record,omitempty"`
	Label    *string                 `json:"label,omitempty"`
}

const directoryColumns = "b.serial,b.label,b.info,b.first_seen,b.last_seen,b.last_path,b.last_dev"

func (record *boardRegistryRecord) scan(row interface{ Scan(...any) error }, extra ...any) error {
	var info string
	destinations := []any{&record.Serial, &record.Label, &info, &record.FirstSeen, &record.LastSeen,
		&record.LastPath, &record.LastDev}
	if err := row.Scan(append(destinations, extra...)...); err != nil {
		return err
	}
	value := bytes.TrimSpace([]byte(info))
	if len(value) == 0 || value[0] != '{' || !json.Valid(value) {
		return errors.New("invalid stored board metadata")
	}
	record.Info = value
	return nil
}

func loadBoardDirectory(ctx context.Context, conn *sql.Conn) (*boardDirectorySnapshot, error) {
	rows, err := conn.QueryContext(ctx, `SELECT `+directoryColumns+`,coalesce((
		SELECT e.detail FROM events e WHERE e.serial=b.serial AND e.action='adb-usb-path'
		ORDER BY e.id DESC LIMIT 1), '') FROM boards b ORDER BY b.label`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	snapshot := &boardDirectorySnapshot{Boards: []boardRegistryRecord{}, ADBUSBPaths: map[string]string{}}
	size := 0
	for rows.Next() {
		var board boardRegistryRecord
		var path string
		if err := board.scan(rows, &path); err != nil {
			return nil, err
		}
		size += len(board.Serial) + len(board.Label) + len(board.Info) + len(board.LastPath) + len(board.LastDev) + len(path)
		if size > MaxReceiptBytes {
			return nil, &QueueFailure{413, "board catalogue response too large"}
		}
		snapshot.Boards = append(snapshot.Boards, board)
		if path != "" {
			snapshot.ADBUSBPaths[board.Serial] = path
		}
	}
	return snapshot, rows.Err()
}

func lookupBoardDirectory(ctx context.Context, conn *sql.Conn, serial string) (*boardDirectoryRecord, error) {
	result := &boardDirectoryRecord{}
	var board boardRegistryRecord
	if err := board.scan(conn.QueryRowContext(ctx, "SELECT "+directoryColumns+" FROM boards b WHERE b.serial=?", serial)); err == nil {
		result.Board = &board
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var detected float64
	if err := conn.QueryRowContext(ctx, "SELECT detected FROM identity_conflicts WHERE serial=?", serial).
		Scan(&detected); err == nil {
		result.DetectedAt = &detected
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return result, nil
}

func validDirectoryKey(key *string) bool {
	return key != nil && len(*key) > 0 && len(*key) <= 2048 && !strings.ContainsRune(*key, 0)
}

func readBoardDirectory(ctx context.Context, conn *sql.Conn, request boardDirectoryRequest) (boardDirectoryReply, error) {
	switch {
	case request.Action == "snapshot" && request.Serial == nil && request.Port == nil:
		snapshot, err := loadBoardDirectory(ctx, conn)
		return boardDirectoryReply{Snapshot: snapshot}, err
	case request.Action == "lookup" && validDirectoryKey(request.Serial) && request.Port == nil:
		record, err := lookupBoardDirectory(ctx, conn, *request.Serial)
		return boardDirectoryReply{Record: record}, err
	case request.Action == "attachment" && request.Serial == nil && validDirectoryKey(request.Port):
		label := ""
		err := conn.QueryRowContext(ctx, "SELECT label FROM attachment_labels WHERE port=?", *request.Port).Scan(&label)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return boardDirectoryReply{Label: &label}, err
	default:
		return boardDirectoryReply{}, &QueueFailure{400, "invalid board catalogue request"}
	}
}
