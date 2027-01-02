package stationtask

import (
	"context"
	"database/sql"
)

type stationActivity struct {
	ActiveTasks      bool   `json:"active_tasks"`
	ResourceHolds    bool   `json:"resource_holds"`
	BoardInputLeases bool   `json:"board_input_leases"`
	BlockingTaskID   string `json:"blocking_task_id,omitempty"`
}

func readStationActivity(ctx context.Context, db *sql.Conn) (stationActivity, error) {
	return stationActivityWithOwners(ctx, db, executionOwners)
}

func stationActivityWithOwners(ctx context.Context, db *sql.Conn, owners string) (stationActivity, error) {
	var state stationActivity
	err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running') AND kind IS NOT 'command-session'),
		EXISTS(SELECT 1 FROM flash_resource_holds),
		EXISTS(SELECT 1 FROM `+owners+` WHERE state <> 'released'),
		COALESCE((SELECT task_id FROM flash_resource_holds
			ORDER BY (state = 'recovery') DESC, updated, task_id LIMIT 1), '')`).
		Scan(&state.ActiveTasks, &state.ResourceHolds, &state.BoardInputLeases, &state.BlockingTaskID)
	if !taskReceiptID.MatchString(state.BlockingTaskID) {
		state.BlockingTaskID = ""
	}
	return state, err
}

// IdleForRemoval checks the original journal while the caller holds the
// collector lock. A stopped host cannot finish a pending command session.
func IdleForRemoval(ctx context.Context, db *sql.Conn) (bool, error) {
	// Administrative removal opens the original database read-only, even
	// when the user never started the collector after an upgrade. A partial
	// link schema must still fail closed when the lease table is missing.
	var links bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
		WHERE type='table' AND name IN ('link_leases','link_requests','link_bindings'))`).Scan(&links); err != nil {
		return false, err
	}
	owners := commandOwners
	if links {
		owners = executionOwners
	}
	state, err := stationActivityWithOwners(ctx, db, owners)
	if err != nil || state.ActiveTasks || state.BoardInputLeases || state.ResourceHolds {
		return false, err
	}
	var pending bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running') AND kind='command-session')").Scan(&pending)
	return !pending && err == nil, err
}

// BoardActivity is an owner-only display snapshot. Do not expose task
// documents, arguments, endpoints or a task ID as part of device discovery.
type BoardActivity struct {
	Busy      bool
	Exclusive bool
	Recovery  bool
	Paths     map[string]string
}

func activityPath(kind string) string {
	switch kind {
	case flashPrepareKind, flashPreviewKind, flashProbeKind, ramBootKind:
		return "flash"
	case sshBoardTask, sshOpenTask, sshEnableKind:
		return "ssh"
	case adbBoardTask, adbOpenTask:
		return "adb"
	case serialBoardTask, uartIdentifyKind, serialRescueKind, identifyBatchKind:
		return "serial"
	case desktopTaskKind:
		return "desktop"
	}
	if transferTaskKind(kind) {
		return "transfer"
	}
	if controlTaskKind(kind) {
		return "control"
	}
	return ""
}

// Host image jobs record a serial for artifact visibility and task history.
// Serial migration can also index their synthetic connection IDs. Ignore both
// in task_targets, while keeping explicit board, USB and resource bindings.
const boardTaskTarget = "coalesce(t.kind,'') NOT IN ('image-download','image-prepare')"

// A delegated plan may hold only team-plan:<serial>, even after interruption.
// A target without a serial can conflict with every board, but is not evidence
// that any particular board is being flashed.
const occupiedBoardTasks = `WITH occupied(task_id) AS MATERIALIZED (
		SELECT id FROM tasks WHERE state IN ('queued','running') AND kind IS NOT 'command-session'
		UNION SELECT task_id FROM flash_resource_holds
	), physical_targets AS MATERIALIZED (
		SELECT x.serial,x.connection_id,x.task_id FROM occupied JOIN task_targets x USING(task_id)
			LEFT JOIN tasks t ON t.id=x.task_id WHERE ` + boardTaskTarget + `
	), targets(serial,task_id) AS MATERIALIZED (
		SELECT b.serial,task_id FROM occupied JOIN task_board_targets b USING(task_id)
		UNION SELECT serial,task_id FROM physical_targets WHERE serial<>''
		UNION SELECT c.serial,task_id FROM physical_targets JOIN connection_identities c USING(connection_id)
		UNION SELECT coalesce(f.serial,''),task_id FROM occupied JOIN task_flash_targets x USING(task_id)
			JOIN flash_targets f ON f.id=x.target_id
		UNION SELECT b.serial,h.task_id FROM boards b JOIN flash_resource_holds h
			ON h.resource IN ('board:'||b.serial,'team-plan:'||b.serial)
	)`

func readBoardTaskActivity(ctx context.Context, db journalReader) (map[string]BoardActivity, error) {
	rows, err := db.QueryContext(ctx, occupiedBoardTasks+`
	SELECT b.serial,x.task_id IS NOT NULL,x.serial IS '',coalesce(t.kind,''),coalesce(t.state,''),
		EXISTS(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=x.task_id AND h.state='recovery'),
		EXISTS(SELECT 1 FROM flash_resource_holds h JOIN channel_input_owners o
			ON h.resource='channel:'||o.channel||':'||o.id||':'||o.serial
			WHERE h.task_id=x.task_id AND h.state='active' AND o.serial=b.serial AND o.state='active' AND t.kind=o.channel||'-command')
	FROM boards b LEFT JOIN targets x ON x.serial=b.serial OR x.serial='' LEFT JOIN tasks t ON t.id=x.task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activity := make(map[string]BoardActivity)
	for rows.Next() {
		var serial, kind, state string
		var busy, unbound, recovery, scoped bool
		if err := rows.Scan(&serial, &busy, &unbound, &kind, &state, &recovery, &scoped); err != nil {
			return nil, err
		}
		a := activity[serial]
		a.Busy = a.Busy || busy
		a.Recovery = a.Recovery || recovery
		a.Exclusive = a.Exclusive || busy && (!scoped && kind != desktopTaskKind || recovery || unbound)
		if path := activityPath(kind); path != "" && !unbound {
			if a.Paths == nil {
				a.Paths = make(map[string]string)
			}
			// A recovery hold takes precedence over pending and running work.
			switch {
			case recovery:
				a.Paths[path] = "recovery"
			case a.Paths[path] == "recovery":
			case state == "running":
				a.Paths[path] = "running"
			case state == "queued" && a.Paths[path] != "running":
				a.Paths[path] = "queued"
			case a.Paths[path] == "":
				a.Paths[path] = "held"
			}
		}
		activity[serial] = a
	}
	return activity, rows.Err()
}
