//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
)

// Use the same quota, actor binding and transition checks for local and IPC
// calls. Filesystem writes never run while holding the registry connection.
type Artifact = artifactRecord
type ArtifactRequest = artifactJournalRequest
type ArtifactReply = artifactJournalReply
type Reservation = artifactReservation
type ArtifactChange = artifactChanges
type ArtifactVersion = artifactVersion

func (r *LocalRegistry) Artifact(ctx context.Context, q ArtifactRequest) (ArtifactReply, error) {
	return useLocal(ctx, r, q.Action == "reserve" || q.Action == "change", func(ctx context.Context, c *sql.Conn) (ArtifactReply, error) { return artifactJournal(ctx, c, q) })
}

// ArtifactUsage reports the same logical slots and bytes as reserveArtifact,
// including ongoing transfers and archives referenced in place.
type ArtifactUsage struct{ Count, Used, Pending int64 }

func (r *LocalRegistry) ArtifactUsage(ctx context.Context) (ArtifactUsage, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (ArtifactUsage, error) {
		var u ArtifactUsage
		err := c.QueryRowContext(ctx, artifactUsageSQL).Scan(&u.Count, &u.Used, &u.Pending)
		return u, err
	})
}
