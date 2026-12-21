//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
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

// A task or round preview can include a concurrent serial command whose
// echo wrapped across lines. Return only the protected time ranges, never
// another caller's command. The archive has one-second timestamps.
func (r *LocalRegistry) PrivateSerialWindows(ctx context.Context, serial string, start, end float64) ([][2]float64, error) {
	return useLocal(ctx, r, false, func(ctx context.Context, c *sql.Conn) ([][2]float64, error) {
		rows, err := c.QueryContext(ctx, `SELECT t.created,
			COALESCE(json_extract(t.result,'$.serial_receipt.finished_at'),
				CASE WHEN t.state='running' THEN ? ELSE t.updated END),
			json_extract(t.result,'$.serial_receipt')
			FROM task_targets d JOIN `+commandHistory+` t ON t.owner_id=d.task_id
			WHERE d.serial=? AND t.kind='serial-command' AND t.created<?
			AND (t.updated>=? OR t.state='running')`, end, serial, math.Floor(end)+1, math.Floor(start))
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var spans [][2]float64
		for rows.Next() {
			var from, to float64
			var raw []byte
			if err := rows.Scan(&from, &to, &raw); err != nil {
				return nil, err
			}
			if len(raw) == 0 || to < math.Floor(start) {
				continue
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			if hideWirelessEvidence(fields) {
				spans = append(spans, [2]float64{from, to})
			}
		}
		return spans, rows.Err()
	})
}
