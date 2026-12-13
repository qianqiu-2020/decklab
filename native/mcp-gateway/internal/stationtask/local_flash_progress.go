//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
)

// PreviewHistory uses the existing task journal, never scanning the image
// cache or reopening a device to compute a cost estimate.
func (r *LocalRegistry) PreviewHistory(ctx context.Context, actor string) ([]json.RawMessage, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) ([]json.RawMessage, error) {
		rows, err := c.QueryContext(ctx, `SELECT json_extract(f.document,'$.preview_progress')
     FROM tasks t JOIN flash_details f ON t.id=f.task_id
     WHERE t.kind IN ('flash-preview','image-prepare') AND t.actor=? AND t.state='completed'
     ORDER BY t.updated DESC LIMIT 20`, actor)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []json.RawMessage
		for rows.Next() {
			var raw []byte
			if err = rows.Scan(&raw); err != nil {
				return nil, err
			}
			if len(raw) > 0 && len(raw) <= 8192 {
				out = append(out, raw)
			}
		}
		return out, rows.Err()
	})
}
