package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

var invalidFlashSequence = &QueueFailure{400, "invalid custom Fastboot sequence"}

type flashSequenceSource struct {
	ID     string `json:"artifact_id"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type flashSequence struct {
	Name     string                `json:"name"`
	Revision string                `json:"revision"`
	Script   string                `json:"script"`
	Steps    int                   `json:"step_count"`
	Sources  []flashSequenceSource `json:"sources,omitempty"`
}

func (s flashSequence) valid() bool {
	if name := strings.TrimSpace(s.Name); name == "" || name != s.Name || len(name) > 240 ||
		strings.ContainsFunc(name, func(r rune) bool { return r < 32 || r == 127 }) ||
		!desktopDigest.MatchString(s.Revision) || s.Steps < 1 || s.Steps > 100 ||
		len(s.Sources) > s.Steps || len(s.Script) == 0 || len(s.Script) > 32<<10 {
		return false
	}
	seen := make(map[string]bool)
	for _, source := range s.Sources {
		if !taskReceiptID.MatchString(source.ID) || source.Size <= 0 || source.Size > 1<<30 ||
			!desktopDigest.MatchString(source.SHA256) || seen[source.ID] {
			return false
		}
		seen[source.ID] = true
	}
	return true
}

func selectedSequenceAttachment(raw json.RawMessage) bool {
	var observation struct {
		Device flashUSBSelector `json:"device"`
	}
	return json.Unmarshal(raw, &observation) == nil &&
		observation.Device.USBAddress != nil && observation.Device.VendorID != nil && observation.Device.ProductID != nil
}

func matchFlashSequence(ctx context.Context, tx *sql.Tx, req flashProbeRequest) (*string, error) {
	if req.Actor != "web" && !boardGrantActor.MatchString(req.Actor) {
		return nil, &QueueFailure{403, "custom Fastboot requires a registered maintenance identity"}
	}
	if !requestIDPattern.MatchString(req.RequestID) || !desktopDigest.MatchString(req.InputDigest) {
		return nil, invalidFlashSequence
	}
	var id, digest, kind, operation string
	err := tx.QueryRowContext(ctx, `SELECT r.task_id,r.input_digest,t.kind,coalesce(json_extract(d.document,'$.operation'),'')
		FROM flash_requests r JOIN tasks t ON t.id=r.task_id JOIN flash_details d ON d.task_id=t.id
		WHERE r.actor=? AND r.request_id=?`, req.Actor, req.RequestID).Scan(&id, &digest, &kind, &operation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if digest != req.InputDigest || kind != flashProbeKind || operation != "fastboot-sequence" {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

func claimFlashSequenceSources(ctx context.Context, tx *sql.Tx, req flashProbeRequest, now float64) error {
	for _, source := range req.Sequence.Sources {
		result, err := tx.ExecContext(ctx, `UPDATE transfer_artifacts SET state='claimed',task_id=?,updated=?
			WHERE id=? AND direction='upload' AND state='ready' AND received=size AND size=? AND sha256=?
			AND (?='web' OR (actor=? AND serial=?))`,
			req.TaskID, now, source.ID, source.Size, source.SHA256, req.Actor, req.Actor, req.Serial)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count != 1 {
			return &QueueFailure{409, "Fastboot download file changed or is occupied"}
		}
	}
	return nil
}

func finishFlashSequence(ctx context.Context, tx *sql.Tx, req flashProbeRequest, d flashProbeDetails, now float64) error {
	issued := d.Phase == "inspection-issued"
	if req.Error != "" {
		state, outcome := "failed", "not-issued"
		if req.Cancelled {
			state = "cancelled"
		}
		if issued {
			d.Write, outcome = "unknown", "unknown"
		}
		return terminalFlashProbe(ctx, tx, req.TaskID, d, state, outcome, req.Error, req.Cleanup, now)
	}
	var result struct {
		Steps int `json:"steps_completed"`
	}
	if !issued || !req.Cleanup || json.Unmarshal(req.Document, &result) != nil || result.Steps != d.Sequence.Steps {
		return invalidFlashSequence
	}
	d.Write = ""
	if err := terminalFlashProbe(ctx, tx, req.TaskID, d, "completed", "observed", "", true, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.steps_completed',?) WHERE id=?`, result.Steps, req.TaskID)
	return err
}
