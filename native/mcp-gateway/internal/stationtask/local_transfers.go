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

type TransferTarget = transferTarget
type TransferAdmission = transferAdmission
type TransferTransition = transferTransition

func (r *LocalRegistry) MatchTransfer(ctx context.Context, q Prior) (*string, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (*string, error) { return matchTransferRequest(ctx, c, q) })
}
func (r *LocalRegistry) AdmitTransfer(ctx context.Context, q TransferAdmission) (Accepted, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (Accepted, error) { return acceptTransfer(ctx, c, q) })
}
func (r *LocalRegistry) ChangeTransfer(ctx context.Context, q TransferTransition) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) { return changeTransfer(ctx, c, q) })
}
