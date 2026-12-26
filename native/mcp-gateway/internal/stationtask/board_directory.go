package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"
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

type boardArchiveAlias struct {
	Kind  string `json:"kind"`
	Name  string `json:"name"`
	Alias string `json:"alias"`
}

type boardFlashOS struct {
	Family  string  `json:"family"`
	Updated float64 `json:"updated"`
}

type boardDirectoryReply struct {
	SwitchPending *float64                `json:"switch_pending,omitempty"`
	Snapshot      *boardDirectorySnapshot `json:"snapshot,omitempty"`
	Record        *boardDirectoryRecord   `json:"record,omitempty"`
	Label         *string                 `json:"label,omitempty"`
	Aliases       *[]boardArchiveAlias    `json:"aliases,omitempty"`
	Probe         json.RawMessage         `json:"probe,omitempty"`
	FlashOS       *boardFlashOS           `json:"flash_os,omitempty"`
	Paths         *[]string               `json:"paths,omitempty"`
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

const boardDirectorySQL = `SELECT ` + directoryColumns + `,coalesce((
		SELECT e.detail FROM events e WHERE e.serial=b.serial AND e.action='adb-usb-path'
		ORDER BY e.id DESC LIMIT 1), '') FROM boards b ORDER BY b.label`

func loadBoardDirectory(ctx context.Context, conn *sql.Conn) (*boardDirectorySnapshot, error) {
	rows, err := conn.QueryContext(ctx, boardDirectorySQL)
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

const latestFlashOSFilter = `t.kind='flash' AND t.state NOT IN ('queued','running')
		  AND json_type(f.document,'$.system_os')='text'
		  AND json_extract(f.document,'$.write_result') <> 'not-started'`

func lookupLatestFlashOS(ctx context.Context, conn journalReader, serial string) (*boardFlashOS, error) {
	var result boardFlashOS
	// Match Store.latest_flash_os, including an empty family from a partial write.
	err := conn.QueryRowContext(ctx, `
		SELECT json_extract(f.document,'$.system_os'), t.updated
		FROM task_board_targets AS b
		JOIN tasks AS t ON t.id=b.task_id
		JOIN flash_details AS f ON f.task_id=t.id
		WHERE b.serial=? AND `+latestFlashOSFilter+`
		ORDER BY t.created DESC, t.id DESC LIMIT 1`, serial).Scan(&result.Family, &result.Updated)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	return &result, nil
}

func lookupArchiveAliases(ctx context.Context, conn *sql.Conn, serial string) (*[]boardArchiveAlias, error) {
	rows, err := conn.QueryContext(ctx, "SELECT kind,name,alias FROM log_aliases WHERE serial=?", serial)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	aliases := []boardArchiveAlias{}
	for rows.Next() {
		var item boardArchiveAlias
		if err := rows.Scan(&item.Kind, &item.Name, &item.Alias); err != nil {
			return nil, err
		}
		aliases = append(aliases, item)
	}
	return &aliases, rows.Err()
}

func validArchiveAlias(item *boardArchiveAlias) bool {
	return item != nil && (item.Kind == "file" || item.Kind == "boot") && validDirectoryKey(&item.Name) &&
		utf8.RuneCountInString(item.Alias) <= 80 &&
		!strings.ContainsFunc(item.Alias, func(ch rune) bool { return ch < 32 || (ch >= 127 && ch <= 159) })
}

func saveArchiveAlias(ctx context.Context, tx *sql.Tx, serial string, item boardArchiveAlias) error {
	if item.Alias == "" {
		_, err := tx.ExecContext(ctx, "DELETE FROM log_aliases WHERE serial=? AND kind=? AND name=?",
			serial, item.Kind, item.Name)
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO log_aliases(serial,kind,name,alias)
		SELECT serial,?,?,? FROM boards WHERE serial=?
		ON CONFLICT(serial,kind,name) DO UPDATE SET alias=excluded.alias`, item.Kind, item.Name, item.Alias, serial)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return &QueueFailure{404, "找不到该板卡"}
	}
	return err
}

func readBoardDirectory(ctx context.Context, conn *sql.Conn, request boardDirectoryRequest) (boardDirectoryReply, error) {
	switch {
	case request.Action == "serial-rescue-blocked" && request.Serial == nil && request.Port == nil:
		paths, err := serialRescueBlockedPaths(ctx, conn)
		return boardDirectoryReply{Paths: paths}, err
	case request.Action == "snapshot" && request.Serial == nil && request.Port == nil:
		snapshot, err := loadBoardDirectory(ctx, conn)
		return boardDirectoryReply{Snapshot: snapshot}, err
	case request.Action == "lookup" && validDirectoryKey(request.Serial) && request.Port == nil:
		record, err := lookupBoardDirectory(ctx, conn, *request.Serial)
		return boardDirectoryReply{Record: record}, err
	case request.Action == "archive-aliases" && validDirectoryKey(request.Serial) && request.Port == nil:
		aliases, err := lookupArchiveAliases(ctx, conn, *request.Serial)
		return boardDirectoryReply{Aliases: aliases}, err
	case request.Action == "latest-flash-os" && validDirectoryKey(request.Serial) && request.Port == nil:
		result, err := lookupLatestFlashOS(ctx, conn, *request.Serial)
		return boardDirectoryReply{FlashOS: result}, err
	case request.Action == "switch-pending" && request.Serial == nil && validDirectoryKey(request.Port):
		when, err := readPendingBoardSwitch(ctx, conn, *request.Port)
		return boardDirectoryReply{SwitchPending: when}, err
	case request.Action == "attachment" && request.Serial == nil && validDirectoryKey(request.Port):
		label := ""
		err := conn.QueryRowContext(ctx, "SELECT label FROM attachment_labels WHERE port=?", *request.Port).Scan(&label)
		if errors.Is(err, sql.ErrNoRows) {
			err = nil
		}
		return boardDirectoryReply{Label: &label}, err
	case request.Action == "probe-settings" && request.Serial == nil && request.Port != nil && validProbePort(*request.Port):
		var document string
		err := conn.QueryRowContext(ctx, "SELECT document FROM probe_settings WHERE port=?", *request.Port).Scan(&document)
		if errors.Is(err, sql.ErrNoRows) {
			return boardDirectoryReply{}, nil
		}
		if errors.Is(err, ErrJournalConnection) || errors.Is(err, sql.ErrConnDone) {
			return boardDirectoryReply{}, err
		}
		if _, valid := readProbePreference(json.RawMessage(document)); err != nil || !valid {
			return boardDirectoryReply{}, &QueueFailure{503, "设备探测设置读取失败"}
		}
		return boardDirectoryReply{Probe: json.RawMessage(document)}, nil
	default:
		return boardDirectoryReply{}, &QueueFailure{400, "invalid board catalogue request"}
	}
}
