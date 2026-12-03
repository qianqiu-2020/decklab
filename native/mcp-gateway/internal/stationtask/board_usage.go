package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

const maxBoardUsageSamples = 7*24*60 + 64

type boardUsageRequest struct {
	Action string          `json:"action"`
	Serial string          `json:"serial"`
	Sample json.RawMessage `json:"sample"`
	Start  float64         `json:"start"`
	End    float64         `json:"end"`
	Limit  int             `json:"limit"`
	Cutoff *float64        `json:"cutoff"`
}

type boardUsageReply struct {
	Samples *[]json.RawMessage `json:"samples,omitempty"`
	Changed *bool              `json:"changed,omitempty"`
}

func boardUsage(ctx context.Context, conn *sql.Conn, req boardUsageRequest) (boardUsageReply, error) {
	switch {
	case req.Action == "record" && validRegistrySerial(req.Serial) && req.Start == 0 &&
		req.End == 0 && req.Limit == 0 && req.Cutoff == nil:
		err := recordBoardUsage(ctx, conn, req.Serial, req.Sample)
		changed := err == nil
		return boardUsageReply{Changed: &changed}, err
	case req.Action == "list" && validRegistrySerial(req.Serial) && req.Sample == nil &&
		req.End >= req.Start && req.Limit > 0 && req.Limit <= maxBoardUsageSamples && req.Cutoff == nil:
		samples, err := listBoardUsage(ctx, conn, req)
		return boardUsageReply{Samples: &samples}, err
	case req.Action == "prune" && req.Serial == "" && req.Sample == nil && req.Start == 0 &&
		req.End == 0 && req.Limit == 0 && req.Cutoff != nil:
		_, err := conn.ExecContext(ctx, "DELETE FROM board_usage_history WHERE sampled_at < ?", *req.Cutoff)
		changed := err == nil
		return boardUsageReply{Changed: &changed}, err
	default:
		return boardUsageReply{}, &QueueFailure{400, "invalid board usage request"}
	}
}

func recordBoardUsage(ctx context.Context, conn *sql.Conn, serial string, document json.RawMessage) error {
	var sample struct {
		SampledAt *float64 `json:"sampled_at"`
	}
	if len(document) > 2048 || json.Unmarshal(document, &sample) != nil || sample.SampledAt == nil {
		return &QueueFailure{400, "invalid board usage sample"}
	}
	// The existing board key and sample time make this update idempotent.
	result, err := conn.ExecContext(ctx, `INSERT INTO board_usage_history(serial,sampled_at,document)
		SELECT serial,?,? FROM boards WHERE serial=?
		ON CONFLICT(serial,sampled_at) DO UPDATE SET document=excluded.document`,
		*sample.SampledAt, string(document), serial)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err == nil && count == 0 {
		return &QueueFailure{404, "no such board"}
	}
	return err
}

func listBoardUsage(ctx context.Context, conn *sql.Conn, req boardUsageRequest) ([]json.RawMessage, error) {
	rows, err := conn.QueryContext(ctx, `SELECT document FROM board_usage_history
		WHERE serial=? AND sampled_at BETWEEN ? AND ? ORDER BY sampled_at DESC LIMIT ?`,
		req.Serial, req.Start, req.End, req.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	samples := []json.RawMessage{}
	size := 0
	for rows.Next() {
		var document []byte
		if err := rows.Scan(&document); err != nil {
			return nil, err
		}
		value := bytes.TrimSpace(document)
		if len(value) == 0 || value[0] != '{' || !json.Valid(value) {
			return nil, &QueueFailure{503, "board usage history unavailable"}
		}
		size += len(value) + 1
		if size > MaxReceiptBytes-(64<<10) {
			return nil, &QueueFailure{413, "board usage history too large"}
		}
		samples = append(samples, value)
	}
	slices.Reverse(samples)
	return samples, rows.Err()
}
