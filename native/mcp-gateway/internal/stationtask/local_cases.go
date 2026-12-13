//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
)

type CaseAttempt = shellCaseAttempt
type LibraryRequest = boardCaseLibraryRequest
type LibraryReply = boardCaseLibraryReply
type BoardCase = shellBoardCase
type TeamRun = teamRunRequest
type TeamReply = teamRunReply
type TeamDetails = teamRunDetails
type TeamEvidence = titanxEvidenceRequest
type TeamReservation = titanxReservation
type TeamReceipts = titanxEvidenceReply
type CaseMedia = rebootMedia

func (run shellCaseAttempt) Valid() bool { return run.valid() }
func (media rebootMedia) Valid() bool    { return media.valid() }
func RTCConfirmed(serial, boot string, observation map[string]any) bool {
	raw, e := json.Marshal(observation)
	var report rtcObservation
	return e == nil && json.Unmarshal(raw, &report) == nil && report.confirmed(serial, boot)
}

func (r *LocalRegistry) CaseLibrary(ctx context.Context, q LibraryRequest) (LibraryReply, error) {
	return useLocal(ctx, r, q.Action == "save" || q.Action == "delete", func(ctx context.Context, c *sql.Conn) (LibraryReply, error) { return handleBoardCaseLibrary(ctx, c, q) })
}
func (r *LocalRegistry) Team(ctx context.Context, q TeamRun) (TeamReply, error) {
	return useLocal(ctx, r, q.Action != "match", func(ctx context.Context, c *sql.Conn) (TeamReply, error) { return teamRunJournal(ctx, c, q) })
}
func (r *LocalRegistry) Evidence(ctx context.Context, q TeamEvidence) (TeamReceipts, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) (TeamReceipts, error) { return readTitanxEvidence(ctx, c, q) })
}
