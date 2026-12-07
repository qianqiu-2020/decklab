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
		EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running')),
		EXISTS(SELECT 1 FROM flash_resource_holds),
		EXISTS(SELECT 1 FROM board_input_owners WHERE state <> 'released'),
		COALESCE((SELECT task_id FROM flash_resource_holds
			ORDER BY (state = 'recovery') DESC, updated, task_id LIMIT 1), '')`).
		Scan(&state.ActiveTasks, &state.ResourceHolds, &state.BoardInputLeases, &state.BlockingTaskID)
	if !taskReceiptID.MatchString(state.BlockingTaskID) {
		state.BlockingTaskID = ""
	}
	return state, err
}
