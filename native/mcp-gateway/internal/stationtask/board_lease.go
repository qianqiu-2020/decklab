package stationtask

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationlease"
)

type boardLeaseProof = stationlease.Proof

type boardLeaseRequest struct {
	Channel            string                   `json:"channel,omitempty"`
	SessionName        string                   `json:"session_name,omitempty"`
	TaskID             string                   `json:"task_id"`
	Action             string                   `json:"action"`
	Serial             string                   `json:"serial"`
	ConnectionID       string                   `json:"connection_id"`
	RemoteChannel      string                   `json:"remote_channel,omitempty"`
	UARTPath           string                   `json:"uart_path,omitempty"`
	ManagementID       string                   `json:"management_id,omitempty"`
	Actor              string                   `json:"actor"`
	ClientID           string                   `json:"client_id"`
	TTL                int                      `json:"ttl"`
	Proof              *boardLeaseProof         `json:"proof"`
	FleetClaim         *stationlease.Allocation `json:"fleet_claim"`
	Required           bool                     `json:"required"`
	BeforeCommand      bool                     `json:"before_command,omitempty"`
	Stopped            bool                     `json:"stopped"`
	Reason             string                   `json:"reason"`
	ExpectedGeneration int64                    `json:"expected_generation"`
	LocalBusy          bool                     `json:"local_busy"`
	CenterHold         bool                     `json:"center_hold,omitempty"`
	CheckRelease       bool                     `json:"check_release,omitempty"`
	PCRound            *PCRound                 `json:"pc_round,omitempty"`
}

type boardLeasePublic struct {
	Channel        string  `json:"channel,omitempty"`
	SessionName    string  `json:"session_name,omitempty"`
	ConnectionID   string  `json:"connection_id,omitempty"`
	ID             string  `json:"id"`
	Serial         string  `json:"serial"`
	Actor          string  `json:"actor"`
	ClientID       string  `json:"client_id"`
	Generation     int64   `json:"generation"`
	State          string  `json:"state"`
	Expires        float64 `json:"expires"`
	Scope          string  `json:"scope"`
	ExecutionScope string  `json:"execution_scope"`
	ReleaseReady   *bool   `json:"release_ready,omitempty"`
}

// A missing owner alone cannot distinguish a released lease from a station
// with no history for this board. Only the original client needs this receipt.
type boardLeaseRelease struct {
	ID         string `json:"id"`
	Serial     string `json:"serial"`
	Generation int64  `json:"generation"`
}

type boardLeaseReply struct {
	BoardOwner     *boardLeasePublic              `json:"board_owner,omitempty"`
	ChannelOwners  map[string][]*boardLeasePublic `json:"channel_owners,omitempty"`
	InputOwner     *boardLeasePublic              `json:"input_owner"`
	ExecutionLease *boardLeaseProof               `json:"execution_lease,omitempty"`
	ReleasedLease  *boardLeaseRelease             `json:"released_lease,omitempty"`
	// Internal only. The collector checks the station's current Edge grant
	// before disclosing a visual plan's device code to its execution worker.
	VisualDevice string `json:"-"`
	VisualOrigin string `json:"-"`
	// CenterHold answers a status request: a center allocation holds the
	// board, or the named task ran under one, so only the center recovers it.
	CenterHold bool `json:"center_hold,omitempty"`
}

type boardLeaseRow struct {
	stationlease.Owner
	expires                          float64
	channel, connection, sessionName string
}

// boardLeaseExpiry denotes a denial after the transaction's only write
// fenced an expired lease. Callers may commit that fence without granting input.
type boardLeaseExpiry struct{ *QueueFailure }

func (failure *boardLeaseExpiry) Unwrap() error { return failure.QueueFailure }

var boardLeaseID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var fleetLeaseToken = regexp.MustCompile(`^[a-zA-Z0-9_-]{43}$`)
var boardGrantActor = regexp.MustCompile(`^shared-agent/[0-9a-f]{16}$`)

// Only keep an existing, unexpired idle lease. This never issues a proof,
// extends the deadline or makes a released or recovering owner active again.
func fenceRestartLeases(ctx context.Context, tx *sql.Tx, now float64, keep map[string]bool) error {
	if _, err := tx.ExecContext(ctx, "UPDATE link_leases SET state='recovery',updated=? WHERE state='active'", now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE link_requests SET state='unknown',updated=? WHERE state='running'", now); err != nil {
		return err
	}
	// Channel grants are pinned to the old attachment, even during a
	// verified handoff of the board's identity.
	if _, err := tx.ExecContext(ctx, "UPDATE channel_input_owners SET state='recovery',updated=? WHERE state='active'", now); err != nil {
		return err
	}
	if len(keep) == 0 {
		_, err := tx.ExecContext(ctx, "UPDATE board_input_owners SET state='recovery',updated=? WHERE state='active'", now)
		return err
	}
	serials, err := readStrings(ctx, tx, "SELECT serial FROM board_input_owners WHERE state='active'")
	if err != nil {
		return err
	}
	for _, serial := range serials {
		eligible := keep[serial]
		if eligible {
			var busy *resourceTaskConflict
			if err := boardLeaseIdle(ctx, tx, serial); err != nil {
				if !errors.As(err, &busy) {
					return err
				}
				eligible = false
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE board_input_owners SET state='recovery',updated=?
			WHERE serial=? AND state='active' AND (expires<=? OR NOT ?)`, now, serial, now, eligible); err != nil {
			return err
		}
	}
	return nil
}

func fenceBoardActor(ctx context.Context, db *sql.Conn, actor string) (bool, error) {
	if !boardGrantActor.MatchString(actor) {
		return false, &QueueFailure{400, "invalid agent revocation"}
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		now := desktopJournalTime()
		if _, err := tx.ExecContext(ctx, `INSERT INTO events (serial,ts,actor,action,detail)
			SELECT serial,?,'service','agent-revoke',actor||' '||channel
			FROM channel_input_owners WHERE actor=? AND state='active'`, now, actor); err != nil {
			return false, err
		}
		links, err := tx.ExecContext(ctx, "UPDATE link_leases SET state='recovery',updated=? WHERE actor=? AND state='active'", now, actor)
		if err != nil {
			return false, err
		}
		fenced, err := links.RowsAffected()
		if err != nil {
			return false, err
		}
		channels, err := tx.ExecContext(ctx, `UPDATE channel_input_owners SET state='recovery',updated=?
			WHERE actor=? AND state='active'`, now, actor)
		if err != nil {
			return false, err
		}
		n, err := channels.RowsAffected()
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO events (serial,ts,actor,action,detail)
			SELECT serial,?,'service','agent-revoke',actor
			FROM board_input_owners WHERE actor=? AND state='active'`, now, actor); err != nil {
			return false, err
		}
		result, err := tx.ExecContext(ctx, `UPDATE board_input_owners SET state='recovery',updated=?
			WHERE actor=? AND state='active'`, now, actor)
		if err != nil {
			return false, err
		}
		count, err := result.RowsAffected()
		return count+n+fenced > 0, err
	})
}

func validBoardLeaseProof(proof *boardLeaseProof) bool {
	if proof == nil || !boardLeaseID.MatchString(proof.ID) || proof.Generation < 1 {
		return false
	}
	n := utf8.RuneCountInString(proof.Token)
	return n >= 32 && n <= 128
}

func validateBoardLeaseRequest(req boardLeaseRequest) error {
	if req.RemoteChannel != "" && (req.Action != "remote-input" ||
		req.RemoteChannel != "adb" && req.RemoteChannel != "ssh" && req.RemoteChannel != "desktop") {
		return &QueueFailure{400, "invalid remote input channel"}
	}
	if req.SessionName != "" && (!stationlease.ValidSessionName(req.Channel, req.SessionName) || req.Action != "claim" && req.Action != "status") {
		return &QueueFailure{400, "session_name is only supported for ADB or SSH claims and status"}
	}
	if req.BeforeCommand && (req.Action != "check" || !req.Required || req.Channel == "") {
		return &QueueFailure{400, "invalid command lease preflight"}
	}
	if req.Channel != "" && (!stationlease.ValidChannel(req.Channel) || req.FleetClaim != nil ||
		req.ManagementID != "" || req.PCRound != nil || req.CenterHold || strings.HasPrefix(req.Actor, "fleet/") ||
		(req.Action == "renew" || req.Action == "check" && req.Proof != nil) && req.ConnectionID == "") {
		return &QueueFailure{400, "invalid channel lease"}
	}
	if req.Proof != nil && (req.Proof.Channel != req.Channel || req.Channel != "" && req.Proof.Delegate != "") {
		return &QueueFailure{423, "execution lease scope mismatch"}
	}
	boundUART := taskReceiptID.MatchString(req.ConnectionID)
	pendingUART := req.Action == "serial-access" && boundUART
	if req.Serial == "" && !pendingUART || len(req.Serial) > 100 || req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 ||
		utf8.RuneCountInString(req.ClientID) > 80 || utf8.RuneCountInString(req.ConnectionID) > 80 {
		return &QueueFailure{400, "invalid execution lease target"}
	}
	if (req.CenterHold || req.CheckRelease) && req.Action != "status" || req.PCRound != nil && req.Action != "titanx-pc-round" {
		return &QueueFailure{400, "invalid execution lease action"}
	}
	switch req.Action {
	case "titanx-pc-round":
		if !boardGrantActor.MatchString(req.Actor) || req.ConnectionID == "" || req.Proof == nil || !req.PCRound.valid() {
			return &QueueFailure{400, "invalid TitanX PC round"}
		}
	case "claim", "renew":
		if req.TTL < 30 || req.TTL > 3600 {
			return &QueueFailure{400, "ttl must be an integer from 30 to 3600"}
		}
	case "recover":
		if req.Actor != "web" {
			return &QueueFailure{403, "only the operator may recover an execution lease"}
		}
		if req.ExpectedGeneration < 1 || req.Proof != nil || !req.Stopped ||
			!utf8.ValidString(req.Reason) || strings.TrimSpace(req.Reason) == "" {
			return &QueueFailure{400, "recovery requires the lease generation, stop confirmation and reason"}
		}
	case "serial-access":
		if req.Actor != "service" || req.Proof != nil || (req.TaskID != "" && !taskReceiptID.MatchString(req.TaskID)) ||
			(req.ConnectionID != "" && !pendingUART) {
			return &QueueFailure{400, "invalid serial maintenance check"}
		}
	case "remote-input":
		if !boundUART || req.Channel != "" || req.Required {
			return &QueueFailure{400, "invalid remote input target"}
		}
	case "serial-write-access":
		if req.Actor != "web" || !boundUART || req.UARTPath == "" {
			return &QueueFailure{400, "invalid serial write access check"}
		}
	case "status":
		if req.TaskID != "" && (!req.CenterHold || !taskReceiptID.MatchString(req.TaskID)) {
			return &QueueFailure{400, "invalid execution lease status task"}
		}
	case "release", "check":
	default:
		return &QueueFailure{400, "invalid execution lease action"}
	}
	allowsUARTPath := boundUART && (pendingUART || req.Action == "serial-write-access")
	if req.TaskID != "" && req.Action != "serial-access" && !(req.Action == "status" && req.CenterHold) || req.UARTPath != "" &&
		(!allowsUARTPath || !validIdentityPath(req.UARTPath) || strings.ContainsFunc(req.UARTPath, unicode.IsControl)) {
		return &QueueFailure{400, "invalid serial maintenance check"}
	}
	if (req.Action == "check" || req.Action == "serial-write-access") && req.Required && req.Proof == nil {
		return &QueueFailure{423, "current execution lease is required"}
	}
	if ((req.Action == "renew" || req.Action == "release") && req.Proof == nil) ||
		(req.Proof != nil && !validBoardLeaseProof(req.Proof)) {
		return &QueueFailure{400, "invalid execution_lease"}
	}
	if req.Action == "claim" && (req.ConnectionID == "" || req.Proof != nil) {
		return &QueueFailure{400, "invalid execution lease target"}
	}
	if req.ManagementID != "" && (req.Action != "claim" || len(req.ManagementID) > 256 ||
		strings.ContainsFunc(req.ManagementID, func(ch rune) bool { return ch < 32 })) {
		return &QueueFailure{400, "invalid management identity"}
	}
	if allocation := req.FleetClaim; allocation != nil &&
		(req.Action != "claim" || !strings.HasPrefix(req.Actor, "fleet/") ||
			!boardLeaseID.MatchString(allocation.ID) || !fleetLeaseToken.MatchString(allocation.Token) ||
			allocation.ExpiresBefore < 0) {
		return &QueueFailure{400, "invalid fleet allocation"}
	}
	if req.LocalBusy && req.Action != "recover" && req.FleetClaim == nil {
		return &QueueFailure{400, "invalid execution lease action"}
	}
	if len(req.Reason) > 2048 || (req.Proof != nil && strings.Contains(req.Reason, req.Proof.Token)) {
		return &QueueFailure{400, "invalid execution lease reason"}
	}
	return nil
}

// A write or status read can notice expiry before the collector's timer.
// Mark only this transition. A later recovery fence supersedes it.
func recordLeaseExpiry(ctx context.Context, tx *sql.Tx, serial, id string, now float64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO events(serial,ts,actor,action,detail)
		VALUES(?,?,'service','input-expired',?)`, serial, now, id)
	return err
}

func readBoardLease(ctx context.Context, tx *sql.Tx, serial string, now float64) (*boardLeaseRow, bool, error) {
	var row boardLeaseRow
	err := tx.QueryRowContext(ctx, `SELECT id,actor,client_id,generation,token_hash,state,expires
		FROM board_input_owners WHERE serial=?`, serial).Scan(&row.ID, &row.Actor, &row.Client, &row.Generation,
		&row.TokenHash, &row.State, &row.expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	expired := row.State == "active" && row.expires <= now
	if expired {
		if _, err := tx.ExecContext(ctx, `UPDATE board_input_owners SET state='recovery',updated=?
			WHERE serial=? AND state='active'`, now, serial); err != nil {
			return nil, false, err
		}
		if err := recordLeaseExpiry(ctx, tx, serial, row.ID, now); err != nil {
			return nil, false, err
		}
		row.State = "recovery"
	}
	return &row, expired, nil
}

func publicBoardLease(serial string, owner *boardLeaseRow) *boardLeasePublic {
	if owner == nil || owner.State == "released" {
		return nil
	}
	scope := "board"
	if owner.channel != "" {
		scope = "channel"
	}
	return &boardLeasePublic{ID: owner.ID, Serial: serial, Actor: owner.Actor, ClientID: owner.Client,
		Channel: owner.channel, SessionName: owner.sessionName, ConnectionID: owner.connection,
		Generation: owner.Generation, State: owner.State, Expires: owner.expires,
		Scope: scope, ExecutionScope: "collector"}
}

func leasePolicy(req boardLeaseRequest, row *boardLeaseRow, now float64) (stationlease.Decision, error) {
	var owner *stationlease.Owner
	if row != nil {
		owner = &row.Owner
	}
	return stationlease.DecideLocal(stationlease.LocalRequest{Action: req.Action, Owner: owner,
		Actor: req.Actor, ClientID: req.ClientID, Proof: req.Proof, Allocation: req.FleetClaim, Now: now, TTL: req.TTL,
		Stopped: req.Stopped && strings.TrimSpace(req.Reason) != ""})
}

func deniedBoardLease(code string) *QueueFailure {
	switch code {
	case "stale-lease":
		return &QueueFailure{423, "execution lease is stale"}
	case "lease-recovery":
		return &QueueFailure{423, "execution lease requires recovery"}
	default:
		return &QueueFailure{423, "board execution is owned by another client"}
	}
}

func requireBoardLease(ctx context.Context, tx *sql.Tx, serial, actor, clientID string,
	proof *boardLeaseProof, now float64) error {
	if !validBoardLeaseProof(proof) || proof.Channel != "" {
		return &QueueFailure{423, "current execution lease is required"}
	}
	row, expired, err := readBoardLease(ctx, tx, serial, now)
	if err != nil {
		return err
	}
	decision, err := leasePolicy(boardLeaseRequest{Action: "check", Actor: actor,
		ClientID: clientID, Proof: proof}, row, now)
	if err != nil {
		return err
	}
	if decision.Code == "allow" {
		return nil
	}
	denied := deniedBoardLease(decision.Code)
	if expired {
		return &boardLeaseExpiry{denied}
	}
	return denied
}

func checkBoardHolds(ctx context.Context, tx *sql.Tx, serial string) error {
	return checkBoardHoldsExcept(ctx, tx, serial, "", "")
}

func checkBoardHoldsExcept(ctx context.Context, tx *sql.Tx, serial, serialTaskID, connection string) error {
	return checkBoardHoldsIgnoring(ctx, tx, serial, serialTaskID, connection, "")
}

// checkBoardHoldsIgnoring skips the caller's own verified batch or flash
// holds. No external request supplies the ignored task.
func checkBoardHoldsIgnoring(ctx context.Context, tx *sql.Tx, serial, serialTaskID, connection, ignoredTask string) error {
	if err := checkChannelOwners(ctx, tx, serial); err != nil {
		return err
	}
	return checkOperationHolds(ctx, tx, serial, serialTaskID, connection, ignoredTask)
}

// Only a board operation or an unresolved operation can fence an
// independent remote input. A live command on its own channel cannot.
func checkRemoteHolds(ctx context.Context, tx *sql.Tx, serial string) error {
	if err := checkOperationHolds(ctx, tx, serial, "", "", ""); err != nil {
		return err
	}
	return checkChannelRecovery(ctx, tx, serial)
}

func checkOperationHolds(ctx context.Context, tx *sql.Tx, serial, serialTaskID, connection, ignoredTask string) error {
	var holder string
	// An unbound download target with a hold cannot prove it belongs to a
	// different board. Keep that uncertainty fenced until it is reconciled.
	err := tx.QueryRowContext(ctx, `SELECT h.task_id
		FROM flash_resource_holds h WHERE (h.resource=? OR EXISTS (
			SELECT 1 FROM task_flash_targets t JOIN flash_targets f ON f.id=t.target_id
			WHERE t.task_id=h.task_id AND (f.serial=? OR f.serial IS NULL OR f.serial='')
		)) AND NOT (h.task_id=? AND h.state='active' AND h.resource=? AND EXISTS (
			SELECT 1 FROM tasks t WHERE t.id=h.task_id AND t.state='running'
			AND (t.kind IN ('serial-command','hardware-reset','hardware-power-on','hardware-power-off',
				'hardware-wake','hardware-enter-download','hardware-flash','hardware-driver','ssh-connect','adb-connect',?,?)
				OR t.kind=? AND EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.connection_id=? AND x.serial=?))
		)) AND h.task_id<>? ORDER BY h.state='recovery' DESC,h.task_id LIMIT 1`, "board:"+serial, serial, serialTaskID, "board:"+serial, sshEnableKind, uartIdentifyKind,
		serialRescueKind, connection, serial, ignoredTask).Scan(&holder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &resourceTaskConflict{QueueFailure: &QueueFailure{423, "board operation or recovery hold is active"}, TaskID: holder}
}

func boardLeaseIdle(ctx context.Context, tx *sql.Tx, serial string) error {
	return boardLeaseIdleExcept(ctx, tx, serial, "")
}

// boardLeaseIdleExcept ignores the holds and targets of ignoredTask. An empty
// ignoredTask matches no task, so the check equals boardLeaseIdle.
func boardLeaseIdleExcept(ctx context.Context, tx *sql.Tx, serial, ignoredTask string) error {
	if err := checkBoardHoldsIgnoring(ctx, tx, serial, "", "", ignoredTask); err != nil {
		return err
	}
	return pendingBoardTasks(ctx, tx, serial, ignoredTask, "")
}

func pendingBoardTasks(ctx context.Context, tx *sql.Tx, serial, ignoredTask, channel string) error {
	var pending string
	err := tx.QueryRowContext(ctx, `SELECT t.id FROM tasks t
		WHERE t.state IN ('queued','running') AND t.kind NOT IN ('team-plan','case-plan','command-session') AND t.id<>?
		AND NOT (?<>'' AND t.kind='desktop-input')
		AND NOT (?<>'' AND (?<>'serial' OR t.kind<>'serial-command')
			AND EXISTS(SELECT 1 FROM flash_resource_holds h JOIN channel_input_owners o
				ON h.resource='channel:'||o.channel||':'||o.id||':'||o.serial
				WHERE h.task_id=t.id AND h.state='active' AND o.serial=? AND o.state='active' AND t.kind=o.channel||'-command'))
		AND (
			EXISTS (SELECT 1 FROM task_targets x LEFT JOIN connection_identities c
				ON x.connection_id=c.connection_id WHERE x.task_id=t.id AND `+boardTaskTarget+` AND (x.serial=? OR c.serial=?)) OR
			EXISTS (SELECT 1 FROM task_board_targets x WHERE x.task_id=t.id AND x.serial=?) OR
			EXISTS (SELECT 1 FROM task_flash_targets x JOIN flash_targets f ON f.id=x.target_id
				WHERE x.task_id=t.id AND (f.serial=? OR f.serial IS NULL OR f.serial=''))
		) ORDER BY t.id LIMIT 1`, ignoredTask, channel, channel, channel, serial, serial, serial, serial, serial).Scan(&pending)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return &resourceTaskConflict{QueueFailure: &QueueFailure{423, "board task is still active"}, TaskID: pending}
}

func applyBoardLease(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, row *boardLeaseRow,
	now float64) (boardLeaseReply, error) {
	reply := boardLeaseReply{InputOwner: publicBoardLease(req.Serial, row)}
	if req.Action == "status" {
		if !req.CenterHold {
			var err error
			reply.ChannelOwners, err = readChannelOwners(ctx, tx, req.Serial, req.Channel, now)
			if err != nil {
				return boardLeaseReply{}, err
			}
		}
		// This is only a hint for the original owner waiting to release.
		// releaseBoardLease repeats the same check inside its transaction.
		if req.CheckRelease && row != nil {
			ready := false
			if (row.State == "active" || row.State == "released") && row.Actor == req.Actor && row.Client == req.ClientID {
				err := checkLeaseIdle(ctx, tx, req, row)
				var busy *resourceTaskConflict
				if err != nil && !errors.As(err, &busy) {
					return boardLeaseReply{}, err
				}
				ready = err == nil
			}
			if reply.InputOwner != nil {
				reply.InputOwner.ReleaseReady = &ready
			} else if ready && row.State == "released" {
				reply.ReleasedLease = &boardLeaseRelease{ID: row.ID, Serial: req.Serial, Generation: row.Generation}
			}
		}
		if !req.CenterHold {
			return reply, nil
		}
		held, err := boardCenterHold(ctx, tx, req.Serial, req.TaskID)
		reply.CenterHold = held
		return reply, err
	}
	if req.Channel != "" && (req.Action == "check" || req.Action == "renew") && row != nil && row.State != "released" &&
		(req.ConnectionID != row.connection || req.ConnectionID == "") {
		return boardLeaseReply{}, deniedBoardLease("stale-lease")
	}
	if req.ManagementID != "" {
		if err := validateBoardLeaseClaimTarget(ctx, tx, req); err != nil {
			return boardLeaseReply{}, err
		}
	}
	if req.FleetClaim != nil {
		replayed, found, err := replayFleetBoardLease(ctx, tx, req, row, now)
		if found || err != nil {
			return replayed, err
		}
		if req.LocalBusy {
			return boardLeaseReply{}, &QueueFailure{423, "board operation or recovery hold is active"}
		}
	}
	decision, err := leasePolicy(req, row, now)
	if err != nil {
		return boardLeaseReply{}, err
	}
	switch decision.Code {
	case "allow", "issued":
	case "already-released":
		return releasedLeaseReply(req, row), nil
	case "not-issued":
		return boardLeaseReply{}, &QueueFailure{409, "fleet allocation deadline passed"}
	default:
		return boardLeaseReply{}, deniedBoardLease(decision.Code)
	}
	switch req.Action {
	case "check":
		// Refuse a second command before looking up ADB or probing the
		// UART. Guards on an admitted command still verify its proof.
		if req.BeforeCommand {
			if err := checkLeaseIdle(ctx, tx, req, row); err != nil {
				return boardLeaseReply{}, err
			}
		}
	case "claim":
		if req.ManagementID == "" {
			if err := boardValidateTarget(ctx, tx, req.Serial, req.ConnectionID); err != nil {
				return boardLeaseReply{}, err
			}
		}
		if err := checkLeaseIdle(ctx, tx, req, row); err != nil {
			return boardLeaseReply{}, err
		}
		proof := decision.Proof
		if allocation := req.FleetClaim; allocation != nil {
			if decision.Expires <= desktopJournalTime() {
				return boardLeaseReply{}, &QueueFailure{409, "fleet allocation deadline passed"}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO fleet_claims(id,serial,connection_id,actor,generation)
				VALUES(?,?,?,?,?)`, proof.ID, req.Serial, req.ConnectionID, req.Actor, proof.Generation); err != nil {
				return boardLeaseReply{}, err
			}
		}
		if err := issueLease(ctx, tx, req, decision, now); err != nil {
			return boardLeaseReply{}, err
		}
		row = &boardLeaseRow{Owner: stationlease.Owner{ID: proof.ID, Actor: req.Actor, Client: req.ClientID,
			Generation: proof.Generation, State: "active"}, expires: decision.Expires}
		if req.Channel != "" {
			row.channel, row.connection, row.sessionName = req.Channel, req.ConnectionID, req.SessionName
		}
		if err := boardLeaseEvent(ctx, tx, req, now, "input-claim-board", proof.ID); err != nil {
			return boardLeaseReply{}, err
		}
		reply = boardLeaseReply{InputOwner: publicBoardLease(req.Serial, row), ExecutionLease: proof}
		if req.Channel == "" && req.FleetClaim == nil && strings.HasPrefix(req.Actor, "shared-agent/") {
			reply.VisualDevice, reply.VisualOrigin = issuedVisualTarget(ctx, tx, req.Serial, req.ConnectionID)
		}
	case "renew":
		table, where, args := req.leaseTarget()
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET expires=?,updated=? WHERE "+where+" AND id=? AND generation=?",
			append(append([]any{decision.Expires, now}, args...), row.ID, row.Generation)...); err != nil {
			return boardLeaseReply{}, err
		}
		row.expires = decision.Expires
		reply = boardLeaseReply{InputOwner: publicBoardLease(req.Serial, row), ExecutionLease: req.Proof}
	case "release":
		if err := releaseBoardLease(ctx, tx, req, row, now); err != nil {
			return boardLeaseReply{}, err
		}
		return releasedLeaseReply(req, row), nil
	}
	return reply, nil
}

// Both a committed release and an exact duplicate have passed the original
// proof check. A recovery by another operator must not attest to this client.
func releasedLeaseReply(req boardLeaseRequest, row *boardLeaseRow) boardLeaseReply {
	if req.Action != "release" || req.Proof == nil || row == nil {
		return boardLeaseReply{}
	}
	return boardLeaseReply{ReleasedLease: &boardLeaseRelease{ID: row.ID, Serial: req.Serial, Generation: row.Generation}}
}

func validateBoardLeaseClaimTarget(ctx context.Context, tx *sql.Tx, req boardLeaseRequest) error {
	var registered int
	err := tx.QueryRowContext(ctx, `SELECT 1 FROM boards b WHERE b.serial=?
		AND json_extract(b.info,'$.serial_source')='redfish'
		AND json_extract(b.info,'$.identity_status')='confirmed'
		AND json_extract(b.info,'$.management_id')=?
		AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=b.serial)`,
		req.Serial, req.ManagementID).Scan(&registered)
	if errors.Is(err, sql.ErrNoRows) {
		return &QueueFailure{409, "board management identity changed"}
	}
	return err
}

func replayFleetBoardLease(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, row *boardLeaseRow,
	now float64) (boardLeaseReply, bool, error) {
	var serial, connection, actor string
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT serial,connection_id,actor,generation FROM fleet_claims WHERE id=?`,
		req.FleetClaim.ID).Scan(&serial, &connection, &actor, &generation)
	if errors.Is(err, sql.ErrNoRows) {
		return boardLeaseReply{}, false, nil
	}
	if err != nil {
		return boardLeaseReply{}, false, err
	}
	if serial != req.Serial || connection != req.ConnectionID || actor != req.Actor ||
		row == nil || row.State != "active" {
		return boardLeaseReply{}, true, deniedBoardLease("stale-lease")
	}
	proof := &boardLeaseProof{ID: req.FleetClaim.ID, Generation: generation, Token: req.FleetClaim.Token}
	decision, err := leasePolicy(boardLeaseRequest{Action: "check", Actor: req.Actor, Proof: proof}, row, now)
	if err != nil {
		return boardLeaseReply{}, true, err
	}
	if decision.Code != "allow" {
		return boardLeaseReply{}, true, deniedBoardLease("stale-lease")
	}
	return boardLeaseReply{InputOwner: publicBoardLease(serial, row), ExecutionLease: proof}, true, nil
}

func releaseBoardLease(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, row *boardLeaseRow, now float64) error {
	if err := checkLeaseIdle(ctx, tx, req, row); err != nil {
		return err
	}
	// Observing an ordinary timeout before the timer runs must not turn
	// already completed commands into interrupted ones.
	interrupted := row.State == "recovery" && req.Action != "expire"
	if err := closeCommandSessions(ctx, tx, req.Serial, row, interrupted, now); err != nil {
		return err
	}
	table, where, args := req.leaseTarget()
	result, err := tx.ExecContext(ctx, "UPDATE "+table+" SET state='released',updated=? WHERE "+where+" AND id=? AND generation=? AND state=?",
		append(append([]any{now}, args...), row.ID, row.Generation, row.State)...)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return deniedBoardLease("stale-lease")
	}
	detail := row.ID
	if req.Reason != "" {
		detail += ": " + req.Reason
	}
	return boardLeaseEvent(ctx, tx, req, now, "input-release-board", detail)
}

func fenceBoardLeaseRecovery(ctx context.Context, db *sql.Conn, req boardLeaseRequest) (string, error) {
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (string, error) {
		var id string
		table, where, args := req.leaseTarget()
		err := tx.QueryRowContext(ctx, "UPDATE "+table+" SET state='recovery',updated=? WHERE "+where+" AND generation=? AND state!='released' RETURNING id",
			append(append([]any{desktopJournalTime()}, args...), req.ExpectedGeneration)...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", deniedBoardLease("stale-lease")
		}
		return id, err
	})
}

// The collector checks the keyboard separately from durable task holds.
var ErrSerialInputHeld = &QueueFailure{423, "release serial input before recovering the lease"}

func releaseRecoveredBoardLease(ctx context.Context, db *sql.Conn, req boardLeaseRequest, id string) (boardLeaseReply, error) {
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (boardLeaseReply, error) {
		var row boardLeaseRow
		table, where, args := req.leaseTarget()
		err := tx.QueryRowContext(ctx, "SELECT id,generation,state FROM "+table+" WHERE "+where+" AND id=? AND generation=? AND state='recovery'",
			append(args, id, req.ExpectedGeneration)...).
			Scan(&row.ID, &row.Generation, &row.State)
		if errors.Is(err, sql.ErrNoRows) {
			return boardLeaseReply{}, deniedBoardLease("stale-lease")
		}
		if err != nil {
			return boardLeaseReply{}, err
		}
		if req.LocalBusy {
			return boardLeaseReply{}, ErrSerialInputHeld
		}
		return boardLeaseReply{}, releaseBoardLease(ctx, tx, req, &row, desktopJournalTime())
	})
}

func boardLeaseEvent(ctx context.Context, tx *sql.Tx, req boardLeaseRequest, now float64, action, detail string) error {
	if req.Channel != "" {
		action = strings.TrimSuffix(action, "board") + "channel"
		detail = req.Channel + " " + detail
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO events (serial,ts,actor,action,detail) VALUES (?,?,?,?,?)`,
		req.Serial, now, req.Actor, action, detail)
	return err
}

func mutateBoardLease(ctx context.Context, db *sql.Conn, req boardLeaseRequest) (boardLeaseReply, error) {
	if err := validateBoardLeaseRequest(req); err != nil {
		return boardLeaseReply{}, err
	}
	if req.Action == "recover" {
		// Commit the fence before checking that the old operation has ended.
		// A task hold or failed release audit must leave the old lease fenced.
		id, err := fenceBoardLeaseRecovery(ctx, db, req)
		if err != nil {
			return boardLeaseReply{}, err
		}
		return releaseRecoveredBoardLease(ctx, db, req, id)
	}
	if req.Actor != "web" {
		req.ClientID = ""
	}
	var denied error
	reply, err := desktopTransaction(ctx, db, func(tx *sql.Tx) (boardLeaseReply, error) {
		if err := linkLeaseInputGuard(ctx, tx, req); err != nil {
			return boardLeaseReply{}, err
		}
		remote := req.Action == "remote-input"
		if (req.Action == "serial-write-access" || remote) && req.Proof == nil {
			// Without a hold or execution lease there is no owner to check or expire.
			// Validate the attachment in the same transaction and fall through to
			// the original checks whenever a hold or lease exists.
			var idle, bound bool
			if err := tx.QueryRowContext(ctx, `SELECT
				NOT EXISTS (SELECT 1 FROM flash_resource_holds) AND
				NOT EXISTS (SELECT 1 FROM `+commandOwners+` WHERE serial=? AND state IS NOT 'released'),
				EXISTS (`+boardBoundConnection+`)`,
				req.Serial, req.ConnectionID, req.Serial).Scan(&idle, &bound); err != nil {
				return boardLeaseReply{}, err
			}
			if idle {
				if !bound {
					return boardLeaseReply{}, &QueueFailure{409, "board connection identity changed"}
				}
				return boardLeaseReply{}, nil
			}
		}
		// A PTY or desktop is not a UART writer. Check the exact live
		// attachment, disruptive work and the whole-board lease, but never
		// grant or consume another channel's command reservation.
		if remote {
			if err := boardValidateTarget(ctx, tx, req.Serial, req.ConnectionID); err != nil {
				return boardLeaseReply{}, err
			}
			if err := checkRemoteHolds(ctx, tx, req.Serial); err != nil {
				return boardLeaseReply{}, err
			}
			req.Action = "check"
		} else if req.Action == "serial-access" || req.Action == "serial-write-access" {
			if req.Action == "serial-access" && req.TaskID == "" {
				// All three hold checks below read flash_resource_holds in this
				// transaction. Avoid preparing their joins on each idle UART burst.
				var held bool
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM flash_resource_holds)").Scan(&held); err != nil || !held {
					return boardLeaseReply{}, err
				}
			}
			if req.TaskID != "" {
				if err := checkBootMarkerSerialAccess(ctx, tx, req); err != nil {
					return boardLeaseReply{}, err
				}
			}
			if err := checkPendingSlotUART(ctx, tx, req.ConnectionID, req.TaskID, req.UARTPath); err != nil || req.Serial == "" {
				return boardLeaseReply{}, err
			}
			if err := checkOperationHolds(ctx, tx, req.Serial, req.TaskID, req.ConnectionID, ""); err != nil {
				return boardLeaseReply{}, err
			}
			if err := checkChannelRecovery(ctx, tx, req.Serial); err != nil || req.Action == "serial-access" {
				return boardLeaseReply{}, err
			}
			if err := boardValidateTarget(ctx, tx, req.Serial, req.ConnectionID); err != nil {
				return boardLeaseReply{}, err
			}
			req.Action = "check"
		}
		now := desktopJournalTime()
		row, expired, err := readBoardLease(ctx, tx, req.Serial, now)
		if err != nil {
			return boardLeaseReply{}, err
		}
		var boardOwner *boardLeasePublic
		if req.Channel != "" {
			if row != nil && row.State != "released" && req.Action != "status" {
				if expired {
					denied = deniedBoardLease("lease-recovery")
					return boardLeaseReply{}, nil
				}
				return boardLeaseReply{}, deniedBoardLease("input-owned")
			}
			if req.Action == "status" {
				boardOwner = publicBoardLease(req.Serial, row)
			}
			row, expired, err = readChannelLease(ctx, tx, req, now)
			if err != nil {
				return boardLeaseReply{}, err
			}
			if req.Action == "check" {
				if err := checkChannelRecovery(ctx, tx, req.Serial); err != nil {
					return boardLeaseReply{}, err
				}
			}
		} else if !remote && req.Action == "check" && req.Proof == nil {
			if err := checkChannelOwners(ctx, tx, req.Serial); err != nil {
				return boardLeaseReply{}, err
			}
		}
		if req.Action == "titanx-pc-round" {
			req.Action, req.Required = "check", true
		}
		reply, err := applyBoardLease(ctx, tx, req, row, now)
		reply.BoardOwner = boardOwner
		if err == nil && req.PCRound != nil {
			err = claimPCRound(ctx, tx, req, now)
		}
		var failure *QueueFailure
		if expired && errors.As(err, &failure) {
			// Policy and idle checks deny before any claim/release mutation.
			denied = err
			return boardLeaseReply{}, nil
		}
		return reply, err
	})
	if err != nil {
		return boardLeaseReply{}, err
	}
	return reply, denied
}

// boardCenterHold reports holds that stay with the center: an unreleased
// fleet/ lease on the board, or a center claim that the task's flash lease or
// reservation names. Maintainer recovery is refused for either.
func boardCenterHold(ctx context.Context, tx *sql.Tx, serial, taskID string) (bool, error) {
	var held bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM board_input_owners WHERE serial=? AND state!='released'
			AND actor LIKE 'fleet/%')
		OR EXISTS(SELECT 1 FROM board_input_owners o JOIN fleet_claims c ON c.id=o.id WHERE o.serial=? AND o.state!='released')
		OR (?<>'' AND EXISTS(SELECT 1 FROM fleet_claims WHERE id IN (
			SELECT json_extract(document,'$.board_lease_id') FROM flash_details WHERE task_id=? AND json_valid(document)
			UNION SELECT json_extract(result,'$.reservation_id') FROM tasks WHERE id=? AND json_valid(result))))`,
		serial, serial, taskID, taskID, taskID).Scan(&held)
	return held, err
}
