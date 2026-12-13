//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
)

// The collector and the pipe worker must agree on the transaction that
// actually owns a slot, a UART or an EEPROM reader.
type BatchRequest = identifyBatchRequest
type BatchReply = identifyBatchReply
type BatchSlot = identifyBatchSlotRequest
type BatchReceipt = identifyBatchReceipt
type BatchRestore = identifyBatchRestore

func (r *LocalRegistry) Batch(ctx context.Context, q BatchRequest, valid func() bool) (BatchReply, error) {
	return useLocal(ctx, r, q.Action != "match", func(ctx context.Context, db *sql.Conn) (BatchReply, error) {
		if valid != nil && !valid() {
			return BatchReply{}, identifyBatchStale
		}
		return identifyBatchJournal(ctx, db, q)
	})
}
