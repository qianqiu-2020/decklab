package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
)

const staleConnection = "stale: Device connection changed; list_devices and inspect the new connection"
const invalidRequest = "request_id must contain 8–100 ASCII letters, digits, underscores or hyphens"

func integer(args Object, key string, def, min, max int) (int, error) {
	if !has(args, key) {
		return def, nil
	}
	n, ok := args[key].(json.Number)
	i, err := strconv.Atoi(n.String())
	if !ok || err != nil || i < min || i > max {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", key, min, max)
	}
	return i, nil
}

func pageBounds(args Object, defaultLimit int) (int, int, error) {
	offset, err := integer(args, "offset", 0, 0, 1<<31-1)
	if err != nil {
		return 0, 0, err
	}
	limit, err := integer(args, "limit", defaultLimit, 1, 50)
	return offset, limit, err
}

func (s *Session) ListTasks(ctx context.Context, a Attachment, args Object) (Object, error) {
	offset, limit, err := pageBounds(args, 20)
	if err != nil {
		return nil, err
	}
	target := str(args, "target_id")
	if target != "" && !receiptID.MatchString(target) {
		return nil, errors.New("Use the exact USB target ID from flash discovery or task history")
	}
	query := url.Values{"offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(limit)}}
	conn := str(args, "connection_id")
	if a.Serial != "" {
		query.Set("target_serial", a.Serial)
	} else if a.Key != "" {
		if a.Connection == "" || conn != "" && conn != a.Connection {
			return nil, errors.New(staleConnection)
		}
		conn = a.Connection
	}
	if conn != "" {
		query.Set("connection_id", conn)
	}
	if a.Key != "" {
		query.Set("key", a.Key)
	}
	if category := str(args, "category"); category != "" {
		query.Set("category", category)
		if category == "cases" && args["compact"] != false {
			query.Set("summary", "1")
		}
	}
	if target != "" {
		query.Set("target_id", target)
	}
	result, failure := s.read(ctx, "/api/tasks", query)
	if failure != nil {
		return nil, failure
	}
	if args["compact"] != false {
		rows := list(result, "tasks")
		for i, item := range rows {
			task, ok := item.(Object)
			if !ok {
				return nil, errors.New("Invalid task listing")
			}
			rows[i] = taskListRow(task)
		}
	}
	return a.WithSelection(result), nil
}

// Keep the failure location and observed exit without copying command
// text, script output or lease tags from a receipt into the summary.
func copyReceiptStatus(summary, data Object) {
	if issue := obj(data, "first_issue"); data["source"] == "titanx" && issue != nil {
		summary["first_issue"] = fields(issue, []string{"round", "status"})
	}
	for _, key := range []string{"serial_receipt", "ssh_receipt", "adb_receipt"} {
		if receipt := obj(data, key); receipt != nil {
			summary[key] = fields(receipt, []string{"state", "exit_code", "error", "command_redacted", "output_redacted", "wait_rx_bytes"})
		}
	}
}

// Keep receipt field paths stable in lists. Output, plans and per-round
// evidence belong to get_task, not every refresh of the task history.
func taskListRow(task Object) Object {
	row := fields(task, []string{
		"id", "request_id", "kind", "state", "outcome", "error", "created", "updated", "elapsed_seconds",
		"cancel_requested", "cancel_requested_at", "cancel_effective", "cancel_wait_seconds", "cancel_hint",
		"targets", "board_targets", "flash_targets", "plan_url",
	})
	if progress := obj(task, "progress"); progress != nil {
		row["progress"] = fields(progress, []string{"phase", "done", "total", "round", "storage", "partition", "step", "degraded", "name", "completed_rounds", "total_rounds", "channel", "task_id", "run_id", "platform_task_id", "status", "desktop_transport", "desktop_connection", "session_handoff", "session_handoff_confirmed", "desktop_cleanup_confirmed", "lease_released", "login_boot_id", "login_session", "dispatch_check", "directory_retries"})
	}
	if data := obj(task, "result"); data != nil {
		summary := fields(data, []string{
			"ok", "error", "exit_code", "serial", "cleanup_confirmed", "target_generation",
			"write_result", "verify_result", "boot_result", "ec_result", "component_results", "recovery_required",
			"source", "case_id", "case_name", "case_code", "case_revision", "target", "platform_task_id", "completed_rounds", "total_rounds", "execution_mode",
		})
		copyReceiptStatus(summary, data)
		if task["kind"] == "case-plan" && data["case_plan"] != nil {
			summary["case_name"] = obj(data, "case_plan")["name"]
		}
		if local := obj(obj(data, "serial_receipt"), "local_case"); local != nil {
			obj(summary, "serial_receipt")["local_case"] = fields(local, []string{"id", "name", "revision"})
		}
		row["result"] = summary
	}
	if flash := obj(task, "flash"); flash != nil {
		row["flash"] = fields(flash, []string{"prepared_target_generation", "write_result", "verify_result", "recovery_required", "failure"})
	}
	return row
}

func signature(task Object) [6]any {
	return [6]any{task["cancel_requested"], task["state"], obj(task, "progress")["phase"], task["outcome"], task["updated"], task["error"]}
}

func active(task Object) bool { return task["state"] == "queued" || task["state"] == "running" }

var flashFields = []string{"verify_result", "prepared_target_generation", "recovery_required", "storage_writes", "serial_evidence", "failure", "write_result", "steps_completed", "last_step", "steps_truncated", "script_truncated"}

func taskView(result Object, compact bool) Object {
	task := obj(result, "task")
	flash := obj(task, "flash")
	if script, ok := obj(flash, "fastboot_sequence")["script"].(string); ok && !has(flash, "storage_writes") {
		flash["storage_writes"] = stationflash.SequenceStorageWrites(script)
	}
	if !compact {
		return result
	}
	if task["kind"] == "case-plan" {
		row := taskListRow(task)
		row["phase"] = "case-plan"
		// The last step may be a version check. Return earlier round counts
		// and links to the original tasks once, without repeating their logs
		// in polling responses or every page of the task list.
		if !active(task) {
			var results []Object
			for _, raw := range list(obj(task, "result"), "report") {
				step, _ := raw.(Object)
				if !has(step, "total_rounds") && !has(step, "dispatch_check") && step["kind"] != "flash" && step["kind"] != "visual" {
					continue
				}
				entry := fields(step, []string{"step", "kind", "case_id", "case_code", "state", "platform_task_id", "completed_rounds", "total_rounds", "stage", "desktop_transport", "desktop_connection", "session_handoff", "session_handoff_confirmed", "desktop_cleanup_confirmed", "lease_released", "login_boot_id", "login_session", "dispatch_check", "directory_retries"})
				if step["kind"] == "flash" {
					for _, k := range []string{"target_storage", "skip_ec", "verify", "plan_id", "ec_state", "ec_result", "write_result", "verify_result", "component_results", "boot_result"} {
						if has(step, k) {
							entry[k] = step[k]
						}
					}
				}
				if attempts := list(step, "attempts"); len(attempts) > 0 {
					last, _ := attempts[len(attempts)-1].(Object)
					for _, k := range []string{"request_id", "task_id", "run_id", "outcome"} {
						if has(last, k) {
							entry[k] = last[k]
						}
					}
				}
				results = append(results, entry)
			}
			if len(results) > 0 {
				obj(row, "result")["case_results"] = results
			}
		}
		return row
	}
	data := obj(task, "result")
	summary := fields(data, []string{"flash_target", "target_generation", "write_result", "verify_result", "boot_result", "ec_result", "component_results", "serial_evidence", "steps_completed", "download_error"})
	if task["kind"] == "flash" || task["kind"] == "flash-preview" {
		for _, p := range []Object{obj(data, "plan"), obj(flash, "plan")} {
			for _, k := range []string{"skip_ec", "verify", "target_storage", "plan_id"} {
				if has(p, k) {
					summary[k] = p[k]
				}
			}
		}
	}
	if (task["kind"] == "team-plan" || task["kind"] == "board-test") && data["source"] == "titanx" {
		summary = fields(data, []string{"source", "case_id", "case_name", "case_code", "platform_task_id", "completed_rounds", "total_rounds", "target", "execution_mode", "script_sha256", "visual_sha256"})
	}
	copyReceiptStatus(summary, data)
	if observation, found := obj(data, "control")["observation"]; found {
		summary["control"] = Object{"observation": observation}
	} else if observation, ok := data["observation"].(string); ok {
		summary["control"] = Object{"observation": observation}
	}
	for _, key := range flashFields {
		if v, ok := flash[key]; ok {
			summary[key] = v
		}
	}
	out := Object{"request_id": task["request_id"], "updated": task["updated"], "result": summary,
		"phase": str(obj(task, "progress"), "phase")}
	for _, key := range []string{"id", "kind", "state", "outcome", "error"} {
		if v, ok := task[key]; ok {
			out[key] = v
		} else {
			out[key] = ""
		}
	}
	for _, key := range []string{"elapsed_seconds", "cancel_requested", "cancel_requested_at", "cancel_effective", "cancel_wait_seconds", "cancel_hint"} {
		if v, ok := task[key]; ok {
			out[key] = v
		}
	}
	return out
}

func (s *Session) GetTask(ctx context.Context, a Attachment, args Object) (Object, error) {
	id, request := str(args, "task_id"), str(args, "request_id")
	if (id == "") == (request == "") {
		return nil, errors.New("Choose task_id OR request_id; cancellation requires task_id")
	}
	if request != "" && !requestID.MatchString(request) {
		return nil, errors.New(invalidRequest)
	}
	wait, err := integer(args, "wait_seconds", 0, 0, 60)
	if err != nil {
		return nil, err
	}
	until := textOr(args, "until", "change")
	if until != "change" && until != "terminal" {
		return nil, errors.New("until must be change or terminal")
	}
	query := taskQuery(id, request, s.actor, "")
	if a.Key != "" {
		query.Set("key", a.Key)
	}
	read := func(ctx context.Context) (Object, error) {
		result, failure := s.read(ctx, "/api/task", query)
		if failure != nil {
			return nil, failure
		}
		if request != "" {
			if _, e := readReceipt(result, request); e != nil {
				return nil, errors.New("invalid-task-receipt: " + e.Error())
			}
		}
		return result, nil
	}
	result, err := read(ctx)
	if err != nil {
		return nil, err
	}
	task := obj(result, "task")
	initial := signature(task)
	changed := false
	if wait > 0 && active(task) {
		budget, cancel := context.WithTimeout(ctx, min(waitBudget, time.Duration(wait)*time.Second))
		defer cancel()
		for active(task) && waitTick(budget) {
			latest, e := read(budget)
			if e != nil {
				if budget.Err() != nil && ctx.Err() == nil {
					break
				}
				return nil, e
			}
			next := obj(latest, "task")
			if task["id"] != nil && next["id"] != str(task, "id") {
				return nil, errors.New("invalid-task-receipt: Task identity changed while waiting")
			}
			result, task = latest, next
			if until == "change" && !reflect.DeepEqual(initial, signature(task)) {
				changed = true
				break
			}
		}
	}
	reply := taskView(result, args["compact"] == true)
	if wait > 0 && !changed && active(task) {
		selector := fmt.Sprintf("task_id='%s'", str(task, "id"))
		if str(task, "id") == "" {
			selector = "device='', request_id=''"
		}
		reply["timed_out"] = true
		reply["hint"] = "任务仍在进行，本次调用已在 45 秒内返回。请调用 get_task(" + selector + ", until='terminal', wait_seconds=45) 继续等待"
	}
	return a.WithSelection(reply), nil
}
