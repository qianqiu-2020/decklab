//go:build decklab_registry_slice

package stationtask

import "context"

func (r *LocalRegistry) SettingsActivity(ctx context.Context) (stationActivity, error) {
	return useLocal(ctx, r, false, readStationActivity)
}

func (r *LocalRegistry) BoardTaskActivity(ctx context.Context) (map[string]BoardActivity, error) {
	return readLocal(ctx, r, "device-activity", readBoardTaskActivity)
}

// A recovery hold can outlive the latest page of receipts. Group by task
// because one operation can reserve the board and several USB resources.
type supportHold struct {
	ID    string `json:"id"`
	Kind  string `json:"kind"`
	State string `json:"state"`
}

func (r *LocalRegistry) SupportHolds(ctx context.Context) ([]supportHold, error) {
	return readLocal(ctx, r, "support-holds", func(ctx context.Context, db journalReader) ([]supportHold, error) {
		rows, err := db.QueryContext(ctx, `SELECT h.task_id,t.kind,
			CASE WHEN MAX(h.state='recovery') THEN 'recovery' ELSE 'active' END FROM flash_resource_holds h
			JOIN tasks t ON t.id=h.task_id WHERE h.state IN ('recovery','active')
			GROUP BY h.task_id,t.kind ORDER BY MAX(h.state='recovery') DESC, MIN(h.updated),h.task_id LIMIT 5`)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		holds := []supportHold{}
		for rows.Next() {
			var h supportHold
			if err := rows.Scan(&h.ID, &h.Kind, &h.State); err != nil {
				return nil, err
			}
			holds = append(holds, h)
		}
		return holds, rows.Err()
	})
}
