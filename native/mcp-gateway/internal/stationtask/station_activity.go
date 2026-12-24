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
	var state stationActivity
	err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running') AND kind IS NOT 'command-session'),
		EXISTS(SELECT 1 FROM flash_resource_holds),
		EXISTS(SELECT 1 FROM `+executionOwners+` WHERE state <> 'released'),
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
	state, err := readStationActivity(ctx, db)
	if err != nil || state.ActiveTasks || state.BoardInputLeases || state.ResourceHolds {
		return false, err
	}
	var pending bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running') AND kind='command-session')").Scan(&pending)
	return !pending && err == nil, err
}

// A delegated plan may hold only team-plan:<serial>, even after interruption.
// Include all live tasks and unreleased holds in one snapshot, without reading
// task documents. As in checkBoardHolds, an unbound flash target cannot be
// proved to belong to a different board.
func readBoardTaskActivity(ctx context.Context, db journalReader) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `WITH occupied(task_id) AS MATERIALIZED (
		SELECT id FROM tasks WHERE state IN ('queued','running') AND kind IS NOT 'command-session'
		UNION SELECT task_id FROM flash_resource_holds
	), targets(serial) AS MATERIALIZED (
		SELECT b.serial FROM occupied JOIN task_board_targets b USING(task_id)
		UNION SELECT t.serial FROM occupied JOIN task_targets t USING(task_id) WHERE t.serial<>''
		UNION SELECT c.serial FROM occupied JOIN task_targets t USING(task_id)
			JOIN connection_identities c USING(connection_id)
		UNION SELECT coalesce(f.serial,'') FROM occupied JOIN task_flash_targets x USING(task_id)
			JOIN flash_targets f ON f.id=x.target_id
	)
	SELECT b.serial, b.serial IN (SELECT serial FROM targets) OR EXISTS(SELECT 1 FROM targets WHERE serial='')
		OR EXISTS(SELECT 1 FROM flash_resource_holds
			WHERE resource IN ('board:'||b.serial,'team-plan:'||b.serial))
	FROM boards b`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	activity := make(map[string]bool)
	for rows.Next() {
		var serial string
		var busy bool
		if err := rows.Scan(&serial, &busy); err != nil {
			return nil, err
		}
		activity[serial] = busy
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return activity, nil
}
