package stationtask

import (
	"context"
	"database/sql"
	"strings"
)

func changeWorkspaceOutput(ctx context.Context, tx *sql.Tx, req imagePrepareRequest, d imagePrepareDetails, serial string, now float64) (bool, error) {
	if !taskReceiptID.MatchString(req.ArtifactID) || req.ArtifactID == d.ArtifactID {
		return false, badImagePrepare
	}
	row, err := readArtifact(ctx, tx, req.ArtifactID)
	if err != nil {
		return false, err
	}
	if row.Actor != req.Actor || row.Serial != serial || row.Direction != "upload" ||
		!strings.HasSuffix(row.Name, ".directory") || row.TaskID == nil || *row.TaskID != req.TaskID {
		return false, staleImagePrepare
	}
	if req.Event == "discard-workspace-output" {
		if (d.OutputArtifactID != "" && d.OutputArtifactID != row.ID) ||
			(row.State != "receiving" && row.State != "writing" && row.State != "sealing" && row.State != "failed") {
			return false, staleImagePrepare
		}
		_, err = tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='failed',updated=? WHERE id=?`, now, row.ID)
		return err == nil, err
	}
	if d.OutputArtifactID != "" || row.State != "receiving" {
		return false, staleImagePrepare
	}
	d.OutputArtifactID = row.ID
	err = saveImagePreparation(ctx, tx, req.TaskID, d, false)
	return err == nil, err
}

func finalizeWorkspaceEdit(ctx context.Context, tx *sql.Tx, id string, d imagePrepareDetails, now float64) error {
	if err := releaseWorkspaceArtifacts(ctx, tx, id, d, now); err != nil {
		return err
	}
	return finalizeImagePrepareHold(ctx, tx, id, d, true, now)
}

func releaseWorkspaceArtifacts(ctx context.Context, tx *sql.Tx, id string, d imagePrepareDetails, now float64) error {
	row, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='ready',task_id=NULL,updated=?
		WHERE id=? AND task_id=? AND state='claimed' AND sha256=?`, now, d.ArtifactID, id, d.ImageSHA256)
	if err != nil {
		return err
	}
	count, err := row.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return staleImagePrepare
	}
	// Account for a reserved output even if its binding receipt was lost.
	_, err = tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state=CASE WHEN state='ready' THEN 'ready' ELSE 'failed' END,
		task_id=NULL,updated=? WHERE task_id=? AND id<>? AND direction='upload' AND state IN ('receiving','writing','sealing','ready')`,
		now, id, d.ArtifactID)
	return err
}
