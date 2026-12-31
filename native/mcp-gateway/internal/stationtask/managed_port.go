package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode"
)

// PortTarget is constructed by the collector from its live reader. The
// public request names the connection only, never this configuration ID.
type PortTarget struct {
	Path string `json:"path"`
	ID   string `json:"id"`
}

// The reserved wiring reference is scoped to one activation of port mode.
// It must never be registered as a board or used to look up credentials.
const PortControlPrefix = "@port:"

func IsPortControlKey(key string) bool {
	id, ok := strings.CutPrefix(key, PortControlPrefix)
	return ok && taskReceiptID.MatchString(id)
}

func checkPortWiring(ctx context.Context, tx *sql.Tx, ref string) error {
	var path, connection string
	err := tx.QueryRowContext(ctx, "SELECT path,connection_id FROM managed_ports WHERE id=?",
		strings.TrimPrefix(ref, PortControlPrefix)).Scan(&path, &connection)
	if errors.Is(err, sql.ErrNoRows) {
		return &QueueFailure{409, "接口管理模式已变化，请重新打开接线"}
	}
	if err != nil {
		return err
	}
	if err = validateUnboundUART(ctx, tx, connection, ""); err != nil {
		return err
	}
	return checkPendingSlotUART(ctx, tx, connection, "", path)
}

func (p PortTarget) valid(kind string) bool {
	return (kind == serialBoardTask || standardControlTask(kind)) &&
		taskReceiptID.MatchString(p.ID) && p.Path != "" && len(p.Path) <= 2048 &&
		validIdentityPath(p.Path) && !strings.ContainsFunc(p.Path, unicode.IsControl)
}

func (p PortTarget) validate(ctx context.Context, tx *sql.Tx, connection, taskID, kind string) error {
	id, live, err := managedPort(ctx, tx, p.Path)
	if err != nil {
		return err
	}
	if id != p.ID || live != connection {
		return &QueueFailure{409, "serial port connection changed"}
	}
	return validateUnboundUART(ctx, tx, connection, taskID, linkTaskPaths(kind)...)
}

func (p PortTarget) resources(connection string) []string {
	return (uartIdentifyAttachment{Path: p.Path}).resources("", connection)
}

// The id belongs to a port configuration, not to a board. It is stable
// across reconnects but changes when the operator disables and re-enables
// port management. Never insert it in boards or connection_identities.
func managedPort(ctx context.Context, db boardSwitchReader, path string) (id, connection string, err error) {
	err = db.QueryRowContext(ctx, "SELECT id,connection_id FROM managed_ports WHERE path=?", path).Scan(&id, &connection)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	if err == nil && (!taskReceiptID.MatchString(id) || !taskReceiptID.MatchString(connection)) {
		return "", "", boardSwitchStale
	}
	return
}

func checkPortChange(ctx context.Context, tx *sql.Tx, req boardSwitchRequest) error {
	id, connection, err := managedPort(ctx, tx, req.Path)
	if err != nil {
		return err
	}
	if !taskReceiptID.MatchString(req.PortID) {
		return boardSwitchStale
	}
	switch req.Mode {
	case "port":
		if id != "" {
			return boardSwitchStale
		}
	case "board", "next":
		if id != req.PortID || req.Serial != "" || connection != req.Connection {
			return boardSwitchStale
		}
	default:
		return boardSwitchStale
	}
	return checkPendingSlotUART(ctx, tx, req.Connection, "", req.Path)
}

func applyPortChange(ctx context.Context, tx *sql.Tx, req boardSwitchRequest, now float64, armed bool) error {
	switch req.Mode {
	case "port":
		if _, err := tx.ExecContext(ctx, "INSERT INTO managed_ports(path,id,connection_id) VALUES(?,?,?)", req.Path, req.PortID, req.Pending); err != nil {
			return err
		}
		// A prior board swap may still have a probe window on this path.
		// Do not re-arm it on the next return to board mode.
		if armed && req.Serial == "" {
			_, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
				SELECT serial,?,?,'switch-port',detail FROM events
				WHERE action='switch-armed' AND detail=? ORDER BY id DESC LIMIT 1`, now, req.Actor, req.Path)
			return err
		}
	case "board":
		_, err := tx.ExecContext(ctx, "DELETE FROM managed_ports WHERE path=?", req.Path)
		return err
	case "next":
		_, err := tx.ExecContext(ctx, "UPDATE managed_ports SET connection_id=? WHERE path=?", req.Pending, req.Path)
		return err
	}
	return nil
}
