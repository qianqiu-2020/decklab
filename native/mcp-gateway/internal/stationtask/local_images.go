//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"errors"
)

type ImageDownload = imageDownloadRequest
type ImageDownloadReply = imageDownloadReply
type DownloadMatch = imageDownloadMatch
type ImagePrepare = imagePrepareRequest
type ImagePrepareReply = imagePrepareReply
type ImageCacheSnapshot = imageCacheSnapshot

// GuardImageCache serializes the final reference check and a bounded set of renames
// with task and plan admission. Do not scan files, delete trees, acquire
// artifact locks or make further registry calls inside detach.
func (r *LocalRegistry) GuardImageCache(ctx context.Context, digest string, detach func(ImageCacheSnapshot) bool) (bool, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (bool, error) {
		snapshot, err := readImageCache(ctx, c, digest, "")
		if err != nil || snapshot.Blocked || r.Degraded() || ctx.Err() != nil {
			return false, err
		}
		return detach(snapshot), nil
	})
}

func (r *LocalRegistry) ImageDownload(ctx context.Context, q ImageDownload) (ImageDownloadReply, error) {
	write := q.Action == "bind" || q.Action == "accept" || q.Action == "transition"
	return useLocal(ctx, r, write, func(ctx context.Context, c *sql.Conn) (ImageDownloadReply, error) {
		return imageDownloadJournal(ctx, c, q)
	})
}
func (r *LocalRegistry) ImagePrepare(ctx context.Context, q ImagePrepare) (ImagePrepareReply, error) {
	write := q.Action != "latest" && q.Action != "cache" && q.Action != "match" && q.Action != "match-workspace" && q.Action != "match-import"
	return useLocal(ctx, r, write, func(ctx context.Context, c *sql.Conn) (ImagePrepareReply, error) {
		return imagePrepareJournal(ctx, c, q)
	})
}

// InterruptedImages is local to the collector. Neither automatic release
// nor the association between attempts is a client-controlled operation.
func (r *LocalRegistry) InterruptedImages(ctx context.Context) ([]InterruptedImage, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) ([]InterruptedImage, error) {
		ids, err := readStrings(ctx, c, `SELECT h.task_id FROM flash_resource_holds h
             JOIN tasks t ON t.id=h.task_id WHERE h.state='recovery' AND h.resource LIKE 'flash-image:%'
             AND t.kind='image-prepare' AND t.state='interrupted'`)
		if err != nil {
			return nil, err
		}
		var items []InterruptedImage
		for _, id := range ids {
			attempt, _, err := interruptedImage(ctx, c, id)
			var invalid *QueueFailure
			if errors.As(err, &invalid) {
				continue
			}
			if err != nil {
				return nil, err
			}
			items = append(items, attempt)
		}
		return items, nil
	})
}

// ReleaseStoppedImage runs under the artifact lock after the collector has
// ruled out a live worker. Re-read the binding inside the write transaction.
func (r *LocalRegistry) ReleaseStoppedImage(ctx context.Context, item InterruptedImage) (bool, error) {
	return useLocal(ctx, r, true, func(ctx context.Context, c *sql.Conn) (bool, error) {
		return boardTransaction(ctx, c, func(tx *sql.Tx) (bool, error) {
			original, d, err := interruptedImage(ctx, tx, item.TaskID)
			if err != nil {
				return false, err
			}
			if original != item {
				return false, staleImagePrepare
			}
			return releaseImagePreparation(ctx, tx, d, "collector", "Collector confirmed the previous image preparation worker stopped")
		})
	})
}
