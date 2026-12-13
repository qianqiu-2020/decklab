//go:build decklab_registry_slice

package stationtask

import "testing"

func TestEEPROMMemberRequiresBoardAtAdmission(t *testing.T) {
	db, req := flashEEPROMFixture(t)
	ctx := t.Context()
	if err := db.QueryRowContext(ctx, "SELECT serial FROM flash_targets WHERE id=?", req.TargetID).Scan(&req.Serial); err != nil {
		t.Fatal(err)
	}
	req.Maintainer, req.Action, req.EEPROMOperation = true, "accept", flashEEPROMRead
	if _, err := db.ExecContext(ctx, "UPDATE flash_targets SET serial=NULL WHERE id=?", req.TargetID); err != nil {
		t.Fatal(err)
	}
	_, err := flashEEPROMJournal(ctx, db, req)
	checkDesktopFailure(t, err, 409)
}
