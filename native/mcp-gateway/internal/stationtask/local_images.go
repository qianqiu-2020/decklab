//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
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
