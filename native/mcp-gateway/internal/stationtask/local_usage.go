//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
)

type UsageRequest = boardUsageRequest
type UsageReply = boardUsageReply

func (r *LocalRegistry) Usage(ctx context.Context, q UsageRequest) (UsageReply, error) {
	return useLocalOp(ctx, r, q.Action != "list", "usage", func(ctx context.Context, c *sql.Conn) (UsageReply, error) {
		return boardUsage(ctx, c, q)
	})
}
