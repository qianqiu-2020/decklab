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
