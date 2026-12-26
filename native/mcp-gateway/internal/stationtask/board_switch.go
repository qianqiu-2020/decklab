package stationtask

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
)

type boardSwitchRequest struct {
	Actor      string `json:"actor,omitempty"`
	Action     string `json:"action"`
	Serial     string `json:"serial"`
	Path       string `json:"path"`
	Connection string `json:"connection_id"`
	Pending    string `json:"pending_connection_id"`
	Mode       string `json:"management_mode,omitempty"`
	PortID     string `json:"port_id,omitempty"`
}

type boardSwitchReply struct {
	Checked  bool    `json:"checked,omitempty"`
	Pending  string  `json:"pending_connection_id,omitempty"`
	Switched float64 `json:"switched_at,omitempty"`
}

var boardSwitchStale = &QueueFailure{409, "board identity changed before replacement"}
var boardSwitchBusy = &QueueFailure{423, "board or USB is still in use"}

func validateBoardSwitch(ctx context.Context, tx *sql.Tx, req boardSwitchRequest) error {
	if err := boardValidateTarget(ctx, tx, req.Serial, req.Connection); err != nil {
		return err
	}
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+executionOwners+` WHERE serial=? AND state!='released')
		OR EXISTS(SELECT 1 FROM connection_identities WHERE connection_id=?)
		OR EXISTS(SELECT 1 FROM tasks t JOIN task_targets x ON x.task_id=t.id
			WHERE t.state IN ('queued','running') AND x.connection_id=?)`,
		req.Serial, req.Pending, req.Connection).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return boardSwitchBusy
	}
	if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
		return err
	}
	return nil
}

func switchUSBTargets(ctx context.Context, tx *sql.Tx, req boardSwitchRequest) ([]flashObservationRow, error) {
	rows, err := tx.QueryContext(ctx, "SELECT "+flashObservedColumns+` FROM flash_targets f
		WHERE f.serial=NULLIF(?,'') OR json_extract(f.document,'$.uart_link.connection_id')=? OR
		json_extract(f.document,'$.uart_link.serial')=NULLIF(?,'')`, req.Serial, req.Connection, req.Serial)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var matches []flashObservationRow
	for rows.Next() {
		var row flashObservationRow
		if err := row.scan(rows); err != nil {
			return nil, err
		}
		matches = append(matches, row)
	}
	return matches, rows.Err()
}

func switchUSBTargetIdle(ctx context.Context, tx *sql.Tx, row flashObservationRow) error {
	var busy bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flash_resource_holds WHERE resource=?)
		OR EXISTS(SELECT 1 FROM tasks t JOIN task_flash_targets x ON x.task_id=t.id
			WHERE t.state IN ('queued','running') AND x.target_id=?)`, "flash-target:"+row.ID, row.ID).Scan(&busy)
	if err != nil {
		return err
	}
	if busy {
		return boardSwitchBusy
	}
	// A lease can protect a physical endpoint before it references this
	// particular observed USB row.
	var doc struct {
		Endpoint string `json:"endpoint"`
	}
	if json.Unmarshal(row.Document, &doc) != nil {
		return boardSwitchStale
	}
	if doc.Endpoint != "" {
		return flashEndpointAvailable(ctx, tx, doc.Endpoint, "")
	}
	return nil
}

func forgetSwitchUSB(ctx context.Context, tx *sql.Tx, serial string, row flashObservationRow) error {
	if row.Serial != nil && *row.Serial != "" && *row.Serial != serial {
		_, err := tx.ExecContext(ctx, "UPDATE flash_targets SET document=json_remove(document,'$.uart_link') WHERE id=?", row.ID)
		return err
	}
	var prior map[string]json.RawMessage
	if json.Unmarshal(row.Document, &prior) != nil {
		return boardSwitchStale
	}
	document := map[string]any{"supported": false, "reason": "select this USB device to read its flashing capabilities"}
	for _, key := range []string{"endpoint", "fingerprint", "device", "mode", "superseded_by"} {
		if prior[key] != nil {
			document[key] = prior[key]
		}
	}
	data, err := json.Marshal(document)
	if err != nil {
		return err
	}
	var random [12]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	generation := hex.EncodeToString(random[:])
	_, err = tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,serial=NULL,document=? WHERE id=?",
		generation, string(data), row.ID)
	return err
}

// The prior connection identity is deliberately retained. Only live routing
// is invalidated, so historical tasks and archives keep their old targets.
func boardSwitch(ctx context.Context, db *sql.Conn, req boardSwitchRequest) (boardSwitchReply, error) {
	if req.Actor == "" {
		req.Actor = "web"
	}
	if req.Actor != "web" && !boardGrantActor.MatchString(req.Actor) || req.Action != "check" && req.Action != "apply" || !validRegistrySerial(req.Serial) && (req.Mode == "" || req.Serial != "") ||
		!validIdentityPath(req.Path) || req.Path == "" || len(req.Path) > 2048 ||
		!taskReceiptID.MatchString(req.Connection) || !taskReceiptID.MatchString(req.Pending) || req.Connection == req.Pending {
		return boardSwitchReply{}, &QueueFailure{400, "invalid board replacement request"}
	}
	reply, err := desktopTransaction(ctx, db, func(tx *sql.Tx) (boardSwitchReply, error) {
		if err := ensurePortIntervals(ctx, tx); err != nil {
			return boardSwitchReply{}, err
		}
		if req.Mode != "" {
			if err := checkPortChange(ctx, tx, req); err != nil {
				return boardSwitchReply{}, err
			}
		}
		if req.Serial != "" {
			if err := validateBoardSwitch(ctx, tx, req); err != nil {
				return boardSwitchReply{}, err
			}
		} else if err := validateUnboundUART(ctx, tx, req.Connection, ""); err != nil {
			return boardSwitchReply{}, err
		}
		pending, err := readPendingBoardSwitch(ctx, tx, req.Path)
		if err != nil {
			return boardSwitchReply{}, err
		}
		if pending != nil && req.Mode == "" {
			return boardSwitchReply{}, boardSwitchStale
		}
		rows, err := switchUSBTargets(ctx, tx, req)
		if err != nil {
			return boardSwitchReply{}, err
		}
		for _, row := range rows {
			if err := switchUSBTargetIdle(ctx, tx, row); err != nil {
				return boardSwitchReply{}, err
			}
		}
		if req.Action == "check" {
			return boardSwitchReply{Checked: true}, nil
		}
		for _, row := range rows {
			if err := forgetSwitchUSB(ctx, tx, req.Serial, row); err != nil {
				return boardSwitchReply{}, err
			}
		}
		now := desktopJournalTime()
		event := "switch-armed"
		if req.Mode != "" {
			if err := applyPortChange(ctx, tx, req, now, pending != nil); err != nil {
				return boardSwitchReply{}, err
			}
			if req.Serial == "" {
				return boardSwitchReply{Pending: req.Pending, Switched: now}, nil
			}
			event = "switch-port"
		}
		if err := closePortInterval(ctx, tx, req.Serial, now); err != nil {
			return boardSwitchReply{}, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE boards SET last_seen=? WHERE serial=?", now, req.Serial); err != nil {
			return boardSwitchReply{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
			VALUES(?,?,?,?,?), (?,?,?,'adb-usb-path',''), (?,?,?,'serial-attachment-retired',?)`,
			req.Serial, now, req.Actor, event, req.Path, req.Serial, now, req.Actor, req.Serial, now, req.Actor, req.Connection); err != nil {
			return boardSwitchReply{}, err
		}
		return boardSwitchReply{Pending: req.Pending, Switched: now}, nil
	})
	var failure *QueueFailure
	if err != nil && !errors.Is(err, ErrJournalConnection) && !errors.As(err, &failure) && ctx.Err() == nil {
		return boardSwitchReply{}, &QueueFailure{503, "board replacement registry transaction rolled back"}
	}
	return reply, err
}

type boardSwitchReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

const pendingBoardSwitchSQL = `SELECT ts,action FROM events WHERE detail=?
	AND action IN ('switch-armed','switch-port','attachment-bound','identified','identified-usb-link') ORDER BY id DESC LIMIT 1`

func readPendingBoardSwitch(ctx context.Context, db boardSwitchReader, path string) (*float64, error) {
	var seen float64
	var action string
	err := db.QueryRowContext(ctx, pendingBoardSwitchSQL,
		path).Scan(&seen, &action)
	if errors.Is(err, sql.ErrNoRows) || err == nil && action != "switch-armed" {
		return nil, nil
	}
	return &seen, err
}

func clearPendingBoardSwitch(ctx context.Context, tx *sql.Tx, req boardIdentityRequest, now float64) error {
	if req.ConnectionID == nil || req.Path == "" {
		return nil
	}
	pending, err := readPendingBoardSwitch(ctx, tx, req.Path)
	if err != nil || pending == nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,'collector','attachment-bound',?)`, req.Serial, now, req.Path)
	return err
}
