package stationtask

import (
	"context"
	"database/sql"
	"errors"
)

// InterruptedImage identifies one host-only cache hold. No caller-supplied
// actor, path or board is used to reconstruct a preparation.
type InterruptedImage struct {
	TaskID, ArtifactID, SHA256 string
	Actor, ClientID, Serial    string
	TrackedWorker, Retry       bool
}

func interruptedImage(ctx context.Context, db artifactQueryer, id string) (InterruptedImage, imagePrepareDetails, error) {
	var item InterruptedImage
	d, err := nativeImagePrepareBinding(ctx, db, id)
	if err != nil {
		return item, d, err
	}
	if d.Operation != "image-preparation" || !d.Dispatched || d.CleanupConfirmed || !d.RecoveryRequired || d.RecoveryConfirmation != nil {
		return item, d, staleImagePrepare
	}
	var cancelled bool
	err = db.QueryRowContext(ctx, `SELECT t.actor,t.client_id,s.serial,t.cancel_requested
        FROM tasks t JOIN task_targets s ON s.task_id=t.id
        JOIN flash_resource_holds h ON h.task_id=t.id
        WHERE t.id=? AND t.state='interrupted' AND h.state='recovery' AND h.resource=?
        AND (SELECT count(*) FROM task_targets WHERE task_id=t.id)=1
        AND (SELECT count(*) FROM flash_resource_holds WHERE task_id=t.id)=1
        AND NOT EXISTS (SELECT 1 FROM task_board_targets WHERE task_id=t.id)
        AND NOT EXISTS (SELECT 1 FROM task_flash_targets WHERE task_id=t.id)`,
		id, imageCacheResource+d.ImageSHA256).Scan(&item.Actor, &item.ClientID, &item.Serial, &cancelled)
	if errors.Is(err, sql.ErrNoRows) {
		return item, d, staleImagePrepare
	}
	if err != nil {
		return item, d, err
	}
	item.TaskID, item.ArtifactID, item.SHA256 = id, d.ArtifactID, d.ImageSHA256
	item.TrackedWorker = d.TrackedWorker
	item.Retry = !cancelled && d.RetryOf == ""
	return item, d, nil
}

// Check the original request, not just the filename. Link both receipts in
// the admission transaction. Never restart a retry, a cancelled request or
// an attempt which was superseded while waiting for its worker to exit.
func linkImageRetry(ctx context.Context, tx *sql.Tx, req imagePrepareRequest, next string, row *artifactRecord) error {
	if req.Action != "accept" || row.State != "ready" || row.TaskID != nil {
		return staleImagePrepare
	}
	d, err := nativeImagePrepareBinding(ctx, tx, req.RetryOf)
	if err != nil {
		return err
	}
	proof := d.RecoveryConfirmation
	if d.Operation != "image-preparation" || d.RetryOf != "" || d.ArtifactID != row.ID || d.ImageSHA256 != row.SHA256 ||
		!d.CleanupConfirmed || d.RecoveryRequired || proof == nil || !proof.Stopped || proof.Actor != "collector" || proof.AttemptID != req.RetryOf || proof.RetryTaskID != "" {
		return staleImagePrepare
	}
	var current bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t
        JOIN flash_requests r ON r.task_id=t.id AND r.actor=t.actor
        JOIN task_targets s ON s.task_id=t.id
        WHERE t.id=? AND t.actor=? AND t.client_id=? AND s.serial=? AND r.input_digest=?
          AND t.state='interrupted' AND t.cancel_requested=0
          AND t.id=(SELECT p.id FROM tasks p JOIN task_targets x ON x.task_id=p.id
            WHERE x.connection_id=s.connection_id AND p.kind='image-prepare'
            ORDER BY p.created DESC,p.id DESC LIMIT 1))`,
		req.RetryOf, req.Actor, req.ClientID, req.Serial, req.InputDigest).Scan(&current)
	if err != nil {
		return err
	}
	if !current {
		return staleImagePrepare
	}
	proof.RetryTaskID = next
	if err = saveImagePreparation(ctx, tx, d.AttemptID, d, false); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET updated=? WHERE id=?`, desktopJournalTime(), d.AttemptID)
	return err
}
