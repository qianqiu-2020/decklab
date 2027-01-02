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

	"decklab/mcp-gateway/internal/serialdriver"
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
	statusOnly := args["status_only"] == true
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
		// The case index omits exit and cleanup evidence. Project the same
		// authorized page once, without looking up each original task.
		if category == "cases" && !statusOnly && args["compact"] != false {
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
	if statusOnly || args["compact"] != false {
		rows := list(result, "tasks")
		for i, item := range rows {
			task, ok := item.(Object)
			if !ok || statusOnly && str(task, "id") == "" {
				return nil, errors.New("Invalid task listing")
			}
			if statusOnly {
				status := taskStatus(task)
				// Keep the target on a station-wide list and every multi-board
				// receipt. A device-filtered page already names the selection.
				for _, key := range []string{"targets", "board_targets", "flash_targets"} {
					if items := list(task, key); len(items) > 1 || len(items) > 0 && a.Key == "" {
						status[key] = items
					}
				}
				rows[i] = status
			} else {
				rows[i] = taskListRow(task)
			}
		}
	}
	return a.WithSelection(result), nil
}

// Keep the failure location and observed exit without copying command
// text, script output or lease tags from a receipt into the summary.
func copyReceiptStatus(summary, data Object, includeFirstIssue bool) {
	if issue := obj(data, "first_issue"); includeFirstIssue && issue != nil {
		summary["first_issue"] = fields(issue, []string{"round", "status"})
	}
	for _, key := range []string{"serial_receipt", "ssh_receipt", "adb_receipt"} {
		if receipt := obj(data, key); receipt != nil {
			summary[key] = fields(receipt, []string{"state", "exit_code", "error", "command_redacted", "output_redacted", "wait_rx_bytes", "transport_reused", "identity_channel"})
		}
	}
}

// Preserve the instrument's original decimal text and unit in compact views.
// The controller address is a separate numeric field. Never copy raw frames.
func copyDriverStatus(out, data Object) {
	control := obj(data, "control")
	if control["provider"] != "serial-driver" ||
		!serialdriver.ValidID(str(control, "driver")) || !serialdriver.ValidActionID(str(control, "driver_action")) {
		return
	}
	compact := flashScalars(control, "provider", "driver", "driver_action", "unit", "slot", "acknowledged", "observation")
	if label := str(control, "driver_action_label"); serialdriver.ValidActionLabel(label) && serialdriver.ValidCustomActionID(str(control, "driver_action")) {
		compact["driver_action_label"] = label
	}
	out["control"] = compact
	for k, value := range flashScalars(data, "action", "control_result") {
		out[k] = value
	}
	reading := obj(data, "reading")
	if control["acknowledged"] == true && serialdriver.ValidReading(str(reading, "value"), str(reading, "unit")) {
		out["reading"] = pick(reading, "value", "unit")
	}
}

// status_only uses the original receipt paths on both endpoints. Only copy
// observed values, including explicit false, zero and null. A task's state
// alone cannot attest to a command's exit, cleanup or verified round count.
func taskStatus(task Object) Object {
	row := fields(task, []string{
		"id", "request_id", "kind", "state", "outcome", "updated", "error", "command_session_id", "command_index", "lease_channel", "lease_generation", "session_name",
		"image_recovery_pending", "cancel_requested", "cancel_effective", "cancel_requested_at", "cancel_wait_seconds",
	})
	if row["error"] == "" {
		delete(row, "error")
	}
	if progress := fields(obj(task, "progress"), []string{
		"phase", "done", "total", "step", "round", "completed_rounds", "total_rounds", "channel",
		"task_id", "run_id", "platform_task_id", "status", "degraded", "dispatch_check", "directory_retries",
		"session_handoff_confirmed", "pinyin_input_confirmed", "desktop_cleanup_confirmed", "lease_released",
	}); len(progress) > 0 {
		row["progress"] = progress
	}
	if data := obj(task, "result"); data != nil {
		result := fields(data, []string{
			"ok", "error", "exit_code", "case", "case_id", "platform_task_id", "completed_rounds", "total_rounds", "in_flight",
			"cleanup_confirmed", "lease_released", "desktop_cleanup_confirmed", "download_error",
		})
		copyReceiptStatus(result, data, true)
		if observation, ok := data["observation"].(string); ok {
			result["observation"] = observation
		}
		if observation, ok := obj(data, "control")["observation"].(string); ok {
			result["control"] = Object{"observation": observation}
		}
		copyDriverStatus(result, data)
		copyOperationStatus(result, data)
		// Polls need only the current step. Include prior results once the
		// parent has stopped, as for the compact receipt.
		if task["kind"] == "case-plan" && !active(task) {
			copyPlanStatus(result, data)
		}
		if len(result) > 0 {
			row["result"] = result
		}
	}
	if flash := obj(task, "flash"); flash != nil {
		status := fields(flash, []string{"storage_writes", "steps_completed"})
		copyOperationStatus(status, flash)
		copyImageRetry(status, task)
		if len(status) > 0 {
			row["flash"] = status
		}
	}
	return row
}

// A final version check may follow a long test. Keep the original
// step numbers; never infer passed rounds from the current step.
func copyPlanStatus(result, data Object) {
	var report []Object
	for _, raw := range list(data, "report") {
		step, _ := raw.(Object)
		entry := fields(step, []string{
			"step", "kind", "state", "case_id", "exit_code", "platform_task_id", "completed_rounds", "total_rounds",
			"session_handoff_confirmed", "pinyin_input_confirmed", "desktop_cleanup_confirmed", "lease_released", "release_pending", "dispatch_check", "temporary_role", "temporary_stopped", "upload_task_id",
		})
		copyOperationStatus(entry, step)
		if has(step, "case_id") || step["state"] != "completed" {
			var attempts []Object
			for _, raw := range list(step, "attempts") {
				attempt, _ := raw.(Object)
				attempts = append(attempts, fields(attempt, []string{"task_id", "run_id", "request_id", "status", "outcome", "exit_code", "command_session_id", "command_index"}))
			}
			if len(attempts) > 0 {
				entry["attempts"] = attempts
			}
		}
		report = append(report, entry)
	}
	if len(report) != 0 {
		result["report"] = report
	}
}

func copyOperationStatus(out, data Object) {
	copyCommandStatus(out, data)
	for _, key := range []string{"write_result", "verify_result", "boot_result", "ec_result", "recovery_required"} {
		if value, ok := data[key]; ok {
			out[key] = value
		}
	}
	if evidence := obj(data, "serial_evidence"); has(evidence, "verified") {
		out["serial_evidence"] = fields(evidence, []string{"verified"})
	}
	copyFlashComponents(out, data)
	if failure := obj(data, "failure"); failure != nil {
		out["failure"] = fields(failure, []string{"step", "state", "operation", "code", "error", "write_started"})
	} else if message, ok := data["failure"].(string); ok {
		out["failure"] = message
	}
	if confirmation := obj(data, "recovery_confirmation"); confirmation != nil {
		out["recovery_confirmation"] = fields(confirmation, []string{"confirmed_stopped", "confirmed_at"})
	}
}

func isImagePreparation(task, f Object) bool {
	id := str(task, "id")
	return task["kind"] == "image-prepare" && receiptID.MatchString(id) && f["attempt_id"] == id &&
		f["operation"] == "image-preparation" && f["native_image_prepare"] == true && f["write_result"] == "not-started"
}

func imageRetryTaskID(task Object) string {
	f := obj(task, "flash")
	p := obj(f, "recovery_confirmation")
	next := str(p, "retry_task_id")
	if task["state"] == "interrupted" && isImagePreparation(task, f) && str(f, "retry_of") == "" &&
		f["cleanup_confirmed"] == true && f["recovery_required"] == false && p["actor"] == "collector" &&
		p["process_stopped_confirmed"] == true && p["attempt_id"] == task["id"] && next != task["id"] && receiptID.MatchString(next) {
		return next
	}
	return ""
}

// Preserve the link even in compact polling responses. Never include the
// recovery reason (free text), local workspace or an unverified task ID.
func copyImageRetry(out, task Object) {
	f := obj(task, "flash")
	if !isImagePreparation(task, f) {
		return
	}
	if id := str(f, "retry_of"); receiptID.MatchString(id) && id != task["id"] {
		out["retry_of"] = id
	}
	if p := obj(f, "recovery_confirmation"); p != nil && p["attempt_id"] == task["id"] {
		proof := fields(p, []string{"process_stopped_confirmed", "confirmed_at"})
		if id := imageRetryTaskID(task); id != "" {
			proof["retry_task_id"] = id
		}
		out["recovery_confirmation"] = proof
	}
}

func copyCommandStatus(out, data Object) {
	for _, key := range []string{"command_count", "successful_commands", "failed_commands", "unknown_commands", "cancelled_commands", "last_command_id", "active_command_id", "active_cancel_requested", "lease_released", "lease_state", "cleanup_confirmed"} {
		if v, ok := data[key]; ok {
			out[key] = v
		}
	}
}

// Keep receipt field paths stable in lists. Output, plans and per-round
// evidence belong to get_task, not every refresh of the task history.
func taskListRow(task Object) Object {
	row := fields(task, []string{
		"id", "request_id", "kind", "state", "outcome", "error", "created", "updated", "elapsed_seconds",
		"image_recovery_pending", "cancel_requested", "cancel_requested_at", "cancel_effective", "cancel_wait_seconds", "cancel_hint",
		"targets", "board_targets", "flash_targets", "plan_url", "command_session_id", "command_index", "lease_channel", "lease_generation", "session_name",
	})
	if progress := obj(task, "progress"); progress != nil {
		row["progress"] = fields(progress, []string{"phase", "done", "total", "round", "storage", "partition", "step", "degraded", "name", "completed_rounds", "total_rounds", "channel", "task_id", "run_id", "platform_task_id", "status", "desktop_transport", "desktop_connection", "session_handoff", "session_handoff_confirmed", "pinyin_input_confirmed", "desktop_cleanup_confirmed", "lease_released", "login_boot_id", "login_session", "dispatch_check", "directory_retries"})
	}
	if data := obj(task, "result"); data != nil {
		summary := fields(data, []string{
			"ok", "error", "exit_code", "serial", "cleanup_confirmed", "target_generation",
			"write_result", "verify_result", "boot_result", "ec_result", "component_results", "recovery_required",
			"source", "case_id", "case_name", "case_code", "case_revision", "target", "platform_task_id", "completed_rounds", "total_rounds", "execution_mode",
		})
		copyReceiptStatus(summary, data, data["source"] == "titanx")
		copyCommandStatus(summary, data)
		copyDriverStatus(summary, data)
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
		copyImageRetry(obj(row, "flash"), task)
	}
	return row
}

func signature(task Object) [6]any {
	return [6]any{task["cancel_requested"], task["state"], obj(task, "progress")["phase"], task["outcome"], task["updated"], task["error"]}
}

func active(task Object) bool { return task["state"] == "queued" || task["state"] == "running" }

var flashFields = []string{"verify_result", "prepared_target_generation", "recovery_required", "storage_writes", "serial_evidence", "failure", "write_result", "steps_completed", "last_step", "steps_truncated", "script_truncated"}

func compactEnvironment(dst, src Object) {
	if env := obj(src, "environment"); env != nil {
		dst["environment"] = fields(env, []string{"chip", "debian", "gnome", "boot_id", "medium", "memtester"})
	}
}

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
				if !has(step, "total_rounds") && !has(step, "dispatch_check") && !has(step, "temporary_role") && step["kind"] != "flash" && step["kind"] != "visual" && step["kind"] != "pc" {
					continue
				}
				entry := fields(step, []string{"step", "kind", "case_id", "case_code", "state", "platform_created", "platform_task_id", "completed_rounds", "total_rounds", "stage", "desktop_transport", "desktop_connection", "session_handoff", "session_handoff_confirmed", "pinyin_input_confirmed", "desktop_cleanup_confirmed", "lease_released", "login_boot_id", "login_session", "dispatch_check", "directory_retries", "temporary_role", "temporary_stopped", "upload_task_id", "release_pending"})
				if step["kind"] == "visual" && step["project"] == "Debian" {
					for _, k := range []string{"project", "chip", "device_code", "required_system", "required_desktop", "desktop_profile", "desktop_probe", "visual_sha256"} {
						if has(step, k) {
							entry[k] = step[k]
						}
					}
				}
				if has(step, "release_check") {
					for _, k := range []string{"project", "chip", "release_check", "required_system", "required_medium"} {
						if has(step, k) {
							entry[k] = step[k]
						}
					}
					compactEnvironment(entry, step)
				}
				if step["kind"] == "pc" {
					for _, k := range []string{"release_pending", "exit_code", "target", "script_sha256", "script_channels", "revision"} {
						if has(step, k) {
							entry[k] = step[k]
						}
					}
				}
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
		summary = fields(data, []string{"source", "case_id", "case_name", "case_code", "project", "platform_created", "platform_task_id", "completed_rounds", "total_rounds", "target", "execution_mode", "script_sha256", "visual_sha256"})
		compactEnvironment(summary, data)
	}
	copyReceiptStatus(summary, data, data["source"] == "titanx")
	copyCommandStatus(summary, data)
	if observation, found := obj(data, "control")["observation"]; found {
		summary["control"] = Object{"observation": observation}
	} else if observation, ok := data["observation"].(string); ok {
		summary["control"] = Object{"observation": observation}
	}
	copyDriverStatus(summary, data)
	copyImageRetry(summary, task)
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
	for _, key := range []string{"elapsed_seconds", "image_recovery_pending", "cancel_requested", "cancel_requested_at", "cancel_effective", "cancel_wait_seconds", "cancel_hint", "command_session_id", "command_index", "lease_channel", "lease_generation", "session_name"} {
		if v, ok := task[key]; ok {
			out[key] = v
		}
	}
	return out
}

// A partial or mismatched history must not look like the end of a run.
// Do this before any compact/status projection drops the parent fields.
func validCommandPage(reply Object, id string, after, limit int) bool {
	task, page := obj(reply, "task"), obj(reply, "command_page")
	total, ok := number64(obj(task, "result"), "command_count")
	items := list(page, "commands")
	next, cursor := number64(page, "next_after")
	if task["kind"] != "command-session" || task["id"] != id || !ok || total < 1 ||
		items == nil || int64(len(items)) != min(int64(limit), max(0, total-int64(after))) ||
		!cursor || next != int64(after)+int64(len(items)) || page["has_more"] != (next < total) {
		return false
	}
	for i, entry := range items {
		item, _ := entry.(Object)
		seq, valid := number64(item, "index")
		if !valid || seq != int64(after)+int64(i)+1 || !receiptID.MatchString(str(item, "id")) || item["id"] == id ||
			!requestID.MatchString(str(item, "request_id")) {
			return false
		}
	}
	return true
}

func (s *Session) GetTask(ctx context.Context, a Attachment, args Object) (Object, error) {
	id, request := str(args, "task_id"), str(args, "request_id")
	statusOnly := args["status_only"] == true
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
	var after, limit int
	page := has(args, "commands_after") || has(args, "commands_limit")
	if page {
		var e, f error
		after, e = integer(args, "commands_after", 0, 0, 1<<31-1)
		limit, f = integer(args, "commands_limit", 20, 1, 100)
		if !receiptID.MatchString(id) || e != nil || f != nil {
			return nil, errors.New("Use a command session task_id, commands_after >= 0 and commands_limit between 1 and 100")
		}
		query.Set("commands_after", strconv.Itoa(after))
		query.Set("commands_limit", strconv.Itoa(limit))
	}
	if a.Key != "" {
		query.Set("key", a.Key)
	}
	read := func(ctx context.Context) (Object, error) {
		result, failure := s.read(ctx, "/api/task", query)
		if failure != nil {
			return nil, failure
		}
		if page && !validCommandPage(result, id, after, limit) {
			return nil, errors.New("Missing or inconsistent command session page for the original task")
		}
		if request != "" {
			if _, e := readReceipt(result, request); e != nil {
				return nil, errors.New("invalid-task-receipt: " + e.Error())
			}
		} else if statusOnly && obj(result, "task")["id"] != id {
			return nil, errors.New("invalid-task-receipt: Task ID does not match the requested task")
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
	var reply Object
	if statusOnly {
		reply = Object{"task": taskStatus(task)}
	} else {
		reply = taskView(result, args["compact"] == true)
	}
	if page {
		reply["command_page"] = result["command_page"]
	}
	if wait > 0 && !changed && active(task) {
		reply["timed_out"] = true
		if statusOnly {
			reply["hint"] = "任务仍在进行，请用原编号继续等待"
		} else {
			selector := fmt.Sprintf("task_id='%s'", str(task, "id"))
			if str(task, "id") == "" {
				selector = "device='', request_id=''"
			}
			reply["hint"] = "任务仍在进行，本次调用已在 45 秒内返回。请调用 get_task(" + selector + ", until='terminal', wait_seconds=45) 继续等待"
		}
	}
	return a.WithSelection(reply), nil
}
