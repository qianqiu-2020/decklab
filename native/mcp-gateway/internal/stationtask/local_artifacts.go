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
