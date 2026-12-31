package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// LinkLease is an internal collector record, never an execution proof.
// Resource is a physical handle across protocols and boards. Generation
// pins the peripheral, ConnectionID (when present) pins the board UART.
type LinkLease struct {
	ID, Actor, ClientID, Serial, ConnectionID        string
	Channel, Resource, Mode, BoardPolicy, Generation string
	Conflicts                                        []string
	Expires                                          float64
	State                                            string
}

var (
	linkName       = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")
	linkResource   = regexp.MustCompile("^[a-z0-9][a-z0-9_.:-]{0,95}$")
	linkGeneration = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")
	linkBusy       = &QueueFailure{423, "a conflicting channel is reserved or requires recovery"}
	linkStale      = &QueueFailure{409, "channel session is no longer active"}
	linkInvalid    = &QueueFailure{400, "invalid channel lease"}
)

func (l LinkLease) valid() bool {
	if !linkName.MatchString(l.Channel) || !linkResource.MatchString(l.Resource) ||
		(l.Mode != "exclusive" && l.Mode != "shared") ||
		(l.BoardPolicy != "respect" && l.BoardPolicy != "independent") ||
		l.Serial == "" && l.ConnectionID != "" || utf8.RuneCountInString(l.Serial) > 100 ||
		utf8.RuneCountInString(l.ConnectionID) > 80 ||
		(l.Generation != "" && !linkGeneration.MatchString(l.Generation)) || len(l.Conflicts) > 134 {
		return false
	}
	switch l.Channel {
	case "serial", "adb", "ssh", "flash", "control", "desktop":
		return false
	}
	for _, channel := range l.Conflicts {
		if !linkName.MatchString(channel) || channel == l.Channel {
			return false
		}
	}
	return true
}

func validLinkDeadline(until, now float64) bool {
	return until > now && !math.IsInf(until, 1)
}

// Only ordinary renewals may use a live session. Even expired and fenced
// sessions continue to exclude other users until the collector observes
// that the process owning the handle is gone.
func (l LinkLease) conflictsWith(other LinkLease, now float64) bool {
	if l.Resource == other.Resource && (l.Mode != "shared" || other.Mode != "shared" ||
		other.State != "active" || other.Expires <= now ||
		l.Serial != other.Serial || l.ConnectionID != other.ConnectionID ||
		l.Generation != "" && l.Generation != other.Generation) {
		return true
	}
	return slices.Contains(l.Conflicts, other.Channel) || slices.Contains(other.Conflicts, l.Channel)
}

const (
	linkBoard       = "@board"
	linkMaintenance = "@maintenance"
)

// Paths are internal routing labels, never raw client-provided channel names.
// Maintenance and center allocation are absolute fences. An independent
// channel can coexist with regular board ownership and unrelated actions.
func (l LinkLease) Blocks(path string) bool {
	switch path {
	case linkMaintenance:
		return true
	case linkBoard:
		return l.BoardPolicy == "respect"
	case "flash", "control":
		return l.BoardPolicy == "respect" || slices.Contains(l.Conflicts, path)
	case "serial", "ssh", "adb", "desktop":
		return slices.Contains(l.Conflicts, path)
	default:
		return true
	}
}

func linkTaskPaths(kind string) []string {
	switch kind {
	case controlDownloadKind, "hardware-flash":
		return []string{"control", "flash"}
	case sshEnableKind:
		return []string{"ssh", "adb", "serial"}
	case shellBoardTask:
		return []string{"serial", "adb", "ssh"}
	case identifyBatchKind:
		return []string{linkMaintenance}
	}
	return []string{activityPath(kind)}
}

func transferPaths(channel string) []string {
	if channel == "" {
		// Legacy jobs have no persisted transport information.
		return []string{"serial", "adb", "ssh"}
	}
	return []string{channel}
}

// Inspect only the occupied portion of the table. A flash target with an
// unknown identity cannot be assumed to be on another board.
func checkLinkPaths(ctx context.Context, db journalReader, serial string, paths ...string) error {
	if serial == "" && !slices.Contains(paths, "flash") {
		return nil
	}
	rows, err := db.QueryContext(ctx, `SELECT board_policy,conflicts FROM link_leases
		WHERE state!='released' AND serial IS NOT NULL AND (serial=? OR ?='')`, serial, serial)
	if err != nil {
		return err
	}
	return checkOccupiedPaths(rows, paths)
}

func checkOccupiedPaths(rows *sql.Rows, paths []string) error {
	defer rows.Close()
	for rows.Next() {
		var l LinkLease
		var conflicts string
		if err := rows.Scan(&l.BoardPolicy, &conflicts); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(conflicts), &l.Conflicts); err != nil {
			return err
		}
		if slices.ContainsFunc(paths, l.Blocks) {
			return linkBusy
		}
	}
	return rows.Err()
}

// A managed port keeps its configuration ID when a cable is replugged.
// An old driver can still own the physical path until close is confirmed.
func checkPortLink(ctx context.Context, tx *sql.Tx, connection string, paths ...string) error {
	if connection == "" {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT board_policy,conflicts FROM link_leases
		WHERE state!='released' AND serial LIKE '@port:%'
			AND (connection_id=? OR serial=(SELECT '@port:'||id FROM managed_ports WHERE connection_id=?))`,
		connection, connection)
	if err != nil {
		return err
	}
	if len(paths) == 0 {
		paths = []string{linkMaintenance}
	}
	return checkOccupiedPaths(rows, paths)
}

func linkLeaseInputGuard(ctx context.Context, tx *sql.Tx, req boardLeaseRequest) error {
	switch req.Action {
	case "serial-access", "serial-write-access":
		if req.Serial == "" {
			return checkPortLink(ctx, tx, req.ConnectionID, "serial")
		}
		return checkLinkPaths(ctx, tx, req.Serial, "serial")
	case "remote-input":
		if req.RemoteChannel == "" {
			return checkLinkPaths(ctx, tx, req.Serial, "desktop", "adb", "ssh")
		}
		return checkLinkPaths(ctx, tx, req.Serial, req.RemoteChannel)
	case "claim", "renew", "check", "titanx-pc-round":
		if req.Channel != "" {
			return checkLinkPaths(ctx, tx, req.Serial, req.Channel)
		}
		if req.FleetClaim != nil || strings.HasPrefix(req.Actor, "fleet/") || req.PCRound != nil {
			return checkLinkPaths(ctx, tx, req.Serial, linkMaintenance)
		}
		if req.Action != "check" || req.Proof != nil || req.Required {
			return checkLinkPaths(ctx, tx, req.Serial, linkBoard)
		}
	}
	return nil
}

const linkColumns = `id,actor,client_id,coalesce(serial,''),connection_id,channel,resource,generation,
	mode,board_policy,conflicts,state,expires`

func scanLinkLease(row interface{ Scan(...any) error }) (LinkLease, error) {
	var l LinkLease
	var conflicts string
	err := row.Scan(&l.ID, &l.Actor, &l.ClientID, &l.Serial, &l.ConnectionID, &l.Channel, &l.Resource,
		&l.Generation, &l.Mode, &l.BoardPolicy, &conflicts, &l.State, &l.Expires)
	if err != nil {
		return LinkLease{}, err
	}
	if err := json.Unmarshal([]byte(conflicts), &l.Conflicts); err != nil {
		return LinkLease{}, err
	}
	return l, nil
}

func occupiedLinks(ctx context.Context, db journalReader) ([]LinkLease, error) {
	rows, err := db.QueryContext(ctx, "SELECT "+linkColumns+" FROM link_leases WHERE state!='released' ORDER BY resource,id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []LinkLease{}
	now := desktopJournalTime()
	for rows.Next() {
		l, err := scanLinkLease(rows)
		if err != nil {
			return nil, err
		}
		if l.Expires <= now {
			l.State = "recovery"
		}
		result = append(result, l)
	}
	return result, rows.Err()
}

func linkTarget(ctx context.Context, tx journalReader, l LinkLease) error {
	if l.Serial == "" {
		return nil
	}
	if IsPortControlKey(l.Serial) {
		var live string
		err := tx.QueryRowContext(ctx, `SELECT connection_id FROM managed_ports m WHERE id=?
			AND NOT EXISTS(SELECT 1 FROM connection_identities c WHERE c.connection_id=m.connection_id)
			AND NOT EXISTS(SELECT 1 FROM events WHERE action='serial-attachment-retired' AND detail=m.connection_id)`,
			strings.TrimPrefix(l.Serial, PortControlPrefix)).Scan(&live)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (!taskReceiptID.MatchString(l.ConnectionID) || live != l.ConnectionID) {
			return &QueueFailure{409, "serial port connection changed"}
		}
		return err
	}
	if !validRegistrySerial(l.Serial) {
		return linkInvalid
	}
	if l.ConnectionID == "" {
		return validateControlAttachment(ctx, tx, l.Serial, "", true)
	}
	return checkTeamAttachment(ctx, tx, teamRunPlan{Serial: l.Serial, ConnectionID: l.ConnectionID})
}

func linkAvailability(ctx context.Context, tx journalReader, l LinkLease, held []LinkLease, now float64) error {
	if !l.valid() {
		return linkInvalid
	}
	if err := linkTarget(ctx, tx, l); err != nil {
		return err
	}
	for _, other := range held {
		if l.conflictsWith(other, now) {
			return linkBusy
		}
	}
	if l.Serial == "" {
		return nil
	}
	if IsPortControlKey(l.Serial) {
		return checkLinkTasks(ctx, tx, l)
	}
	var owned bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM board_input_owners b
		WHERE serial=? AND state!='released' AND (? OR actor LIKE 'fleet/%'
			OR EXISTS(SELECT 1 FROM fleet_claims c WHERE c.id=b.id)))`, l.Serial, l.Blocks(linkBoard)).Scan(&owned)
	if err != nil {
		return err
	}
	if owned {
		return linkBusy
	}
	channels, err := readStrings(ctx, tx, "SELECT DISTINCT channel FROM channel_input_owners WHERE serial=? AND state!='released'", l.Serial)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(channels, l.Blocks) {
		return linkBusy
	}
	return checkLinkTasks(ctx, tx, l)
}

func checkLinkTasks(ctx context.Context, tx journalReader, l LinkLease) error {
	var port, pathResource string
	if IsPortControlKey(l.Serial) {
		var path string
		if err := tx.QueryRowContext(ctx, "SELECT path FROM managed_ports WHERE connection_id=?", l.ConnectionID).Scan(&path); err != nil {
			return err
		}
		port = l.ConnectionID
		pathResource = (uartIdentifyAttachment{Path: path}).pathResource()
	}
	rows, err := tx.QueryContext(ctx, occupiedBoardTasks+`,
		blocking(task_id) AS (
			SELECT task_id FROM targets WHERE serial=? OR serial=''
			UNION SELECT task_id FROM occupied JOIN task_targets USING(task_id) WHERE ?<>'' AND connection_id=?
			UNION SELECT task_id FROM flash_resource_holds WHERE ?<>'' AND resource IN (?,?)
		)
		SELECT x.task_id,coalesce(t.kind,''),coalesce(d.document,''),
			EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=x.task_id
				AND (h.resource='team-plan:'||? OR h.resource LIKE 'control-slot:%'))
		FROM blocking x LEFT JOIN tasks t ON t.id=x.task_id
		LEFT JOIN flash_details d ON d.task_id=x.task_id AND t.kind IN ('file-upload','file-download','file-copy')`,
		l.Serial, port, port, port, "control-uart:"+port, pathResource, l.Serial)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var task, kind, document string
		var maintenance bool
		if err := rows.Scan(&task, &kind, &document, &maintenance); err != nil {
			return err
		}
		paths := linkTaskPaths(kind)
		if transferTaskKind(kind) {
			var b transferLeaseBinding
			if document != "" {
				if err := json.Unmarshal([]byte(document), &b); err != nil {
					return err
				}
			}
			paths = transferPaths(b.Channels[l.Serial])
			if port != "" {
				paths = []string{"serial"}
			}
		}
		if maintenance || slices.ContainsFunc(paths, l.Blocks) {
			return &resourceTaskConflict{QueueFailure: linkBusy, TaskID: task}
		}
	}
	return rows.Err()
}

func acquireLink(ctx context.Context, tx *sql.Tx, l LinkLease, now float64) error {
	if !taskReceiptID.MatchString(l.ID) || l.Generation == "" || l.Actor == "" ||
		utf8.RuneCountInString(l.Actor) > 80 || utf8.RuneCountInString(l.ClientID) > 80 ||
		l.State != "" && l.State != "active" || !validLinkDeadline(l.Expires, now) {
		return linkInvalid
	}
	held, err := occupiedLinks(ctx, tx)
	if err != nil {
		return err
	}
	if err := linkAvailability(ctx, tx, l, held, now); err != nil {
		return err
	}
	conflicts, err := json.Marshal(l.Conflicts)
	if err != nil {
		return err
	}
	saved, err := tx.ExecContext(ctx, `INSERT INTO link_leases(id,actor,client_id,serial,connection_id,
		channel,resource,generation,mode,board_policy,conflicts,state,expires,updated)
		VALUES(?,?,?,nullif(?,''),?,?,?,?,?,?,?,'active',?,?) ON CONFLICT(id) DO NOTHING`,
		l.ID, l.Actor, l.ClientID, l.Serial, l.ConnectionID, l.Channel, l.Resource, l.Generation,
		l.Mode, l.BoardPolicy, string(conflicts), l.Expires, now)
	if err != nil {
		return err
	}
	n, err := saved.RowsAffected()
	if err == nil && n != 1 {
		return linkStale
	}
	return err
}

func checkActiveLink(ctx context.Context, tx *sql.Tx, id string, now float64) error {
	l, err := scanLinkLease(tx.QueryRowContext(ctx, "SELECT "+linkColumns+" FROM link_leases WHERE id=?", id))
	if errors.Is(err, sql.ErrNoRows) || err == nil && (l.State != "active" || l.Expires <= now) {
		return linkStale
	}
	if err != nil {
		return err
	}
	return linkTarget(ctx, tx, l)
}
