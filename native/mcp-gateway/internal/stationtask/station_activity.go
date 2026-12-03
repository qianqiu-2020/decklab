package stationtask

import (
	"context"
	"database/sql"
)

type stationActivity struct {
	ActiveTasks      bool `json:"active_tasks"`
	ResourceHolds    bool `json:"resource_holds"`
	BoardInputLeases bool `json:"board_input_leases"`
}

func readStationActivity(ctx context.Context, db *sql.Conn) (stationActivity, error) {
	var state stationActivity
	err := db.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM tasks WHERE state IN ('queued','running')),
		EXISTS(SELECT 1 FROM flash_resource_holds),
		EXISTS(SELECT 1 FROM board_input_owners WHERE state <> 'released')`).
		Scan(&state.ActiveTasks, &state.ResourceHolds, &state.BoardInputLeases)
	return state, err
}
