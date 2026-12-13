//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
)

func (r *LocalRegistry) TransferActivity(ctx context.Context, serial, actor, action, detail string) error {
	_, e := useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		return recordTransferActivity(ctx, c, desktopActivity{Serial: serial, Actor: actor, Action: action, Detail: detail})
	})
	return e
}
