package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
)

// Older collectors ignore include_task. A terminal receipt may be newer
// than the event page, so re-read its tail from the same cursor before
// advertising that no more events remain. Never repeat a submission.
func (s *Session) legacyFlashEventStatus(ctx context.Context, v flashScope, query, page Object) (Object, error) {
	id := str(query, "id")
	reply, err := s.flashTask(ctx, v, id, "")
	if err != nil {
		return nil, err
	}
	task := obj(reply, "task")
	if task["id"] != id || str(task, "state") == "" {
		return nil, errReceipt
	}
	if !active(task) && page["has_more"] != true {
		page, err = s.Get(ctx, Attachment{}, "/api/flash-events", query)
		if err != nil {
			return nil, err
		}
		if !optional(page, "task_id", id) {
			return nil, errReceipt
		}
	}
	page["task_id"] = id
	maps.Copy(page, pick(task, "state", "outcome", "error"))
	return page, nil
}

// Public events can contain lengthy replies, selectors and material metadata.
// Keep the status fields at their original paths and mark shortened text so
// clients can fetch the same cursor range without compact mode.
func flashScalars(src Object, names ...string) Object {
	row := Object{}
	for _, k := range names {
		switch v := src[k].(type) {
		case nil:
			if has(src, k) {
				row[k] = nil
			}
		case bool:
			row[k] = v
		case json.Number:
			if len(v) <= 32 {
				row[k] = v
			}
		case string:
			value, cut := boundedText(v, 256)
			row[k] = value
			if cut {
				row["text_truncated"] = true
			}
		}
	}
	return row
}

// A bundle can finish one medium before failing on the next.
func copyFlashComponents(out, data Object) {
	if components := obj(data, "component_results"); components != nil {
		parts := Object{}
		for _, key := range []string{"nor", "system"} {
			if part := obj(components, key); part != nil {
				parts[key] = flashScalars(part, "write_result", "verify_result", "boot_result")
			}
		}
		out["component_results"] = parts
	}
}

func compactFlashDetails(f Object) Object {
	out := flashScalars(f, "request_id", "operation", "phase", "target_id", "target_generation", "board_serial",
		"storage_writes", "write_result", "verify_result", "boot_result", "ec_result", "cleanup_confirmed", "lease_released",
		"recovery_required", "steps_completed", "steps_truncated", "script_truncated", "failure", "error")
	copyFlashComponents(out, f)
	if failure := obj(f, "failure"); failure != nil {
		out["failure"] = flashScalars(failure, "step", "operation", "state", "command", "code", "error", "message", "reason", "write_started")
	}
	return out
}

// The collector's next_after covers its entire page. A smaller MCP page
// must resume at the last event actually delivered, even across holes where
// audit events outlived progress. Do not advance past an invalid record.
func flashEventPage(page Object, id string, after int64, limit int, compact bool) (Object, error) {
	events, ok := page["events"].([]any)
	if !ok || !optional(page, "task_id", id) || len(events) == 0 && page["has_more"] == true {
		return nil, errReceipt
	}
	out := page
	if compact {
		out = Object{"task_id": id, "details": compactFlashDetails(obj(page, "details"))}
		if page["task_id"] == id && str(page, "state") != "" {
			maps.Copy(out, flashScalars(page, "state", "outcome", "error"))
		}
	}
	gap := page["truncated_before"] == true || page["gap"] == true
	rows := make([]any, 0, min(len(events), limit))
	next := after
	budget := 8 << 10 // bound projected events before MCP text/structured framing
	for _, raw := range events[:min(len(events), limit)] {
		event, _ := raw.(Object)
		cursor, valid := number64(event, "cursor")
		if !valid || cursor <= next {
			return nil, errors.New("Invalid flash event cursor. Read the original task and full events before continuing")
		}
		if compact {
			event = flashScalars(event, "cursor", "event", "phase", "storage", "partition", "component", "done", "total",
				"step", "step_kind", "observed_stage", "command", "status", "state", "outcome", "redacted", "reply",
				"code", "error", "diagnostic_id", "boundary", "exit_status", "usb_port", "usb_link_speed", "lost", "dropped",
				"reason", "message", "write_result", "verify_result", "recovery_required")
			data, err := json.Marshal(event)
			if err != nil {
				return nil, errReceipt
			}
			budget -= len(data)
			if budget < 0 && len(rows) != 0 {
				break
			}
		}
		gap = gap || cursor != next+1
		rows = append(rows, event)
		next = cursor
	}
	out["events"], out["next_after"] = rows, json.Number(strconv.FormatInt(next, 10))
	out["has_more"] = len(rows) < len(events) || page["has_more"] == true
	out["truncated_before"] = gap
	if !compact {
		out["next_cursor"], out["gap"] = out["next_after"], gap
	}
	return out, nil
}
