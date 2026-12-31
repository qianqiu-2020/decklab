package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"decklab/mcp-gateway/internal/stationlease"
)

// Only board and command leases can authorize a command session.
const commandOwners = `(SELECT serial,id,actor,client_id,generation,state,expires FROM board_input_owners
	UNION ALL SELECT serial,id,actor,client_id,generation,state,expires FROM channel_input_owners)`

// Maintenance and scheduling must also account for open driver handles.
const executionOwners = `(SELECT serial,state FROM ` + commandOwners + `
	UNION ALL SELECT serial,state FROM link_leases WHERE state!='released')`

func channelResource(serial, channel, lease string) string {
	return "channel:" + channel + ":" + lease + ":" + serial
}

func channelConflict() *QueueFailure {
	return &QueueFailure{423, "a command channel is reserved or requires recovery"}
}

func checkChannelOwners(ctx context.Context, tx *sql.Tx, serial string) error {
	var held bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_input_owners
		WHERE serial=? AND state!='released')`, serial).Scan(&held); err != nil {
		return err
	}
	if held {
		return channelConflict()
	}
	return nil
}

func readChannelOwners(ctx context.Context, tx *sql.Tx, serial, channel string, now float64) (map[string][]*boardLeasePublic, error) {
	rows, err := tx.QueryContext(ctx, `SELECT channel,connection_id,id,actor,client_id,session_name,generation,state,expires
		FROM channel_input_owners WHERE serial=? AND state!='released' AND (?='' OR channel=?)
		ORDER BY channel,generation`, serial, channel, channel)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result map[string][]*boardLeasePublic
	for rows.Next() {
		var r boardLeaseRow
		if err := rows.Scan(&r.channel, &r.connection, &r.ID, &r.Actor, &r.Client, &r.sessionName, &r.Generation, &r.State, &r.expires); err != nil {
			return nil, err
		}
		if r.State == "active" && r.expires <= now {
			r.State = "recovery"
		}
		if result == nil {
			result = make(map[string][]*boardLeasePublic)
		}
		result[r.channel] = append(result[r.channel], publicBoardLease(serial, &r))
	}
	return result, rows.Err()
}

// Channel leases share the board policy (including client, token, expiry
// and generation checks). Never use the channel as a SQL identifier.
func readChannelLease(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, now float64) (*boardLeaseRow, bool, error) {
	// A PTY or identity probe opens its own stream. It must still pass the
	// board, recovery and attachment checks, but uses no command token.
	shared := stationlease.SharedChannel(req.Channel)
	if shared && req.Action == "check" && req.Proof == nil {
		return nil, false, nil
	}
	_, where, args := req.leaseTarget()
	if req.Proof != nil {
		where += " AND generation=?"
		args = append(args, req.Proof.Generation)
	} else if req.Action == "status" && req.ExpectedGeneration > 0 {
		where += " AND generation=?"
		args = append(args, req.ExpectedGeneration)
	} else if shared {
		where += " AND actor=? AND client_id=? AND session_name=?"
		args = append(args, req.Actor, req.ClientID, req.SessionName)
	}
	row := &boardLeaseRow{channel: req.Channel}
	err := tx.QueryRowContext(ctx, `SELECT id,actor,client_id,session_name,generation,token_hash,state,expires,connection_id
		FROM channel_input_owners WHERE `+where+` ORDER BY generation DESC LIMIT 1`, args...).Scan(&row.ID, &row.Actor, &row.Client,
		&row.sessionName, &row.Generation, &row.TokenHash, &row.State, &row.expires, &row.connection)
	missing := errors.Is(err, sql.ErrNoRows)
	if shared && req.Action == "claim" && (missing || err == nil && row.State == "released") {
		// A generation identifies one exact reservation, even for a maintainer
		// who does not have the proof. Allocate across all callers and names.
		var last int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(generation),0) FROM channel_input_owners
			WHERE serial=? AND channel=?`, req.Serial, req.Channel).Scan(&last); err != nil || last == 0 {
			return nil, false, err
		}
		return &boardLeaseRow{Owner: stationlease.Owner{State: "released", Generation: last}}, false, nil
	}
	if missing {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	expired := row.State == "active" && row.expires <= now
	if expired {
		if _, err := tx.ExecContext(ctx, `UPDATE channel_input_owners SET state='recovery',updated=?
			WHERE id=? AND state='active'`, now, row.ID); err != nil {
			return nil, false, err
		}
		if err := recordLeaseExpiry(ctx, tx, req.Serial, row.ID, now); err != nil {
			return nil, false, err
		}
		row.State = "recovery"
	}
	return row, expired, nil
}

// Authorization at acceptance and immediately before issuing any bytes.
// No board-wide operation can consume a channel proof.
func verifyCommandLease(ctx context.Context, tx *sql.Tx, serial, connection, kind, actor, client string,
	proof *boardLeaseProof, now float64) (string, error) {
	if err := checkLinkPaths(ctx, tx, serial, linkTaskPaths(kind)...); err != nil {
		return "", err
	}
	if proof == nil || proof.Channel == "" {
		return "", requireBoardLease(ctx, tx, serial, actor, client, proof, now)
	}
	if !validBoardLeaseProof(proof) || !stationlease.ValidChannel(proof.Channel) ||
		kind != proof.Channel+"-command" || proof.Delegate != "" || strings.HasPrefix(actor, "fleet/") {
		return "", deniedBoardLease("stale-lease")
	}
	if err := checkExclusiveOwner(ctx, tx, serial, now); err != nil {
		return "", err
	}
	row, expired, err := readChannelLease(ctx, tx, boardLeaseRequest{Action: "check", Serial: serial, Channel: proof.Channel, Proof: proof}, now)
	if err != nil {
		return "", err
	}
	if expired {
		return "", &boardLeaseExpiry{deniedBoardLease("lease-recovery")}
	}
	if row == nil || row.connection != connection {
		return "", deniedBoardLease("stale-lease")
	}
	d, err := leasePolicy(boardLeaseRequest{Action: "check", Actor: actor, ClientID: client, Proof: proof}, row, now)
	if err != nil {
		return "", err
	}
	if d.Code != "allow" {
		return "", deniedBoardLease(d.Code)
	}
	return row.sessionName, checkChannelRecovery(ctx, tx, serial)
}

// A live command excludes its own session. An unknown exit may
// still be changing the system, so it fences new writes on all transports.
func checkChannelRecovery(ctx context.Context, tx *sql.Tx, serial string) error {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT h.task_id FROM flash_resource_holds h
		JOIN task_board_targets t ON t.task_id=h.task_id WHERE t.serial=?
		AND h.state='recovery' AND h.resource LIKE 'channel:%' LIMIT 1`, serial).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &resourceTaskConflict{QueueFailure: channelConflict(), TaskID: id}
}

// A different live session can keep running while this one is returned.
func checkLeaseIdle(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, row *boardLeaseRow) error {
	if req.Channel == "" {
		return boardLeaseIdle(ctx, tx, req.Serial)
	}
	if req.Action == "claim" {
		if err := checkOperationHolds(ctx, tx, req.Serial, "", "", ""); err != nil {
			return err
		}
		if err := checkChannelRecovery(ctx, tx, req.Serial); err != nil {
			return err
		}
		var stale bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM channel_input_owners
			WHERE serial=? AND state!='released' AND connection_id<>?)`, req.Serial, req.ConnectionID).Scan(&stale); err != nil {
			return err
		}
		if stale {
			return channelConflict()
		}
		return pendingBoardTasks(ctx, tx, req.Serial, "", req.Channel)
	}
	if row == nil {
		return deniedBoardLease("stale-lease")
	}
	var id string
	err := tx.QueryRowContext(ctx, `SELECT task_id FROM flash_resource_holds WHERE resource=?`,
		channelResource(req.Serial, req.Channel, row.ID)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &resourceTaskConflict{QueueFailure: channelConflict(), TaskID: id}
}

// SQL suffixes here are fixed, never taken from client-provided values.
func (req boardLeaseRequest) leaseTarget() (string, string, []any) {
	if req.Channel == "" {
		return "board_input_owners", "serial=?", []any{req.Serial}
	}
	return "channel_input_owners", "serial=? AND channel=?", []any{req.Serial, req.Channel}
}

func issueLease(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, decision stationlease.Decision, now float64) error {
	p := decision.Proof
	p.Channel = req.Channel
	const update = `id=excluded.id,actor=excluded.actor,client_id=excluded.client_id,
			generation=excluded.generation,token_hash=excluded.token_hash,state=excluded.state,
			expires=excluded.expires,updated=excluded.updated`
	if req.Channel == "" {
		_, err := tx.ExecContext(ctx, `INSERT INTO board_input_owners
			(serial,id,actor,client_id,generation,token_hash,state,expires,updated) VALUES (?,?,?,?,?,?,'active',?,?)
			ON CONFLICT(serial) DO UPDATE SET `+update, req.Serial, p.ID, req.Actor, req.ClientID, p.Generation, decision.TokenHash, decision.Expires, now)
		return err
	}
	// Keep the last release of each parallel session for check_release,
	// bounded to recent generations so rotating names cannot grow this table.
	const releaseWindow = 128
	if _, err := tx.ExecContext(ctx, `DELETE FROM channel_input_owners WHERE serial=? AND channel=? AND state='released'
		AND (channel='serial' OR (actor=? AND client_id=? AND session_name=?) OR generation<=?)`,
		req.Serial, req.Channel, req.Actor, req.ClientID, req.SessionName, p.Generation-releaseWindow); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO channel_input_owners
		(serial,channel,connection_id,id,actor,client_id,session_name,generation,token_hash,state,expires,updated)
		VALUES (?,?,?,?,?,?,?,?,?,'active',?,?)`,
		req.Serial, req.Channel, req.ConnectionID, p.ID, req.Actor, req.ClientID, req.SessionName, p.Generation, decision.TokenHash, decision.Expires, now)
	return err
}
