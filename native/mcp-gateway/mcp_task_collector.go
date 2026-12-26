//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"

	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type taskLink struct {
	ID      string `json:"id"`
	Request string `json:"request,omitempty"`
	Kind    string `json:"kind,omitempty"`
}

type receiptGroup struct {
	Batch bool       `json:"batch,omitempty"`
	Links []taskLink `json:"links"`
}

var collectorID = regexp.MustCompile(`^[0-9a-f]{24}$`)

func taskObject(v any) stationapi.Object { o, _ := v.(stationapi.Object); return o }
func taskString(v any) string            { s, _ := v.(string); return s }

// Bind only positive receipts from the original, validated tool. Partial
// submissions keep their full immediate result, including rejected targets
// and recovery instructions. Never turn a partial POST into a retry.
func receiptLinks(t *stationaccess.MCPTask, reply, args stationapi.Object) []taskLink {
	rows := []any{reply}
	if targets, batch := args["targets"].([]any); batch {
		rows, _ = reply["results"].([]any)
		if reply["ok"] != true || len(rows) != len(targets) || len(rows) > 20 {
			return nil
		}
	}
	links := make([]taskLink, 0, len(rows))
	for _, v := range rows {
		row := taskObject(v)
		task := taskObject(row["task"])
		if subject := taskString(task["actor"]); subject != "" && subject != t.Actor {
			return nil
		}
		link := taskLink{taskString(task["id"]), taskString(task["request_id"]), taskString(task["kind"])}
		if t.Tool == "download_image" || t.Tool == "download_controller_image" {
			// A completed hit can carry a newer preparation receipt that
			// exists only on the response to this particular alias.
			if row["cache_hit"] == true && task["state"] == "completed" {
				return nil
			}
			if request := taskString(row["request_id"]); request != "" && request == args["request_id"] {
				link.Request = request
			}
		}
		if link.ID == "" {
			switch t.Tool {
			case "run_test_plan":
				link = taskLink{taskString(row["task_id"]), taskString(row["request_id"]), "case-plan"}
			case "reboot_to_bootrom":
				link = taskLink{taskString(row["task_id"]), taskString(args["request_id"]), "hardware-enter-download"}
			}
		}
		if !collectorID.MatchString(link.ID) || link.Request == "" || link.Kind == "" {
			return nil
		}
		links = append(links, link)
	}
	return links
}

// A fast path for exact network retries. The registry still enforces the
// actor/request_id and operation digest, including across Web restarts,
// changed arguments, lost admissions and calls through the regular API.
func replayKey(h http.Header, t *stationaccess.MCPTask, args stationapi.Object) string {
	if taskString(args["request_id"]) == "" && args["targets"] == nil {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(h.Get("Authorization")))
	_ = json.NewEncoder(mac).Encode([]any{"DeckLab MCP task", t.Actor, t.Tool, args})
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *stationTasks) admit(ctx context.Context, h http.Header, t *stationaccess.MCPTask, raw json.RawMessage) *mcp.CallToolResult {
	args, err := stationapi.Decode(raw)
	if err != nil {
		return toolError("Invalid tool arguments")
	}
	t.Replay = replayKey(h, t, args)
	if t.Replay != "" {
		unlock, err := s.serialize(ctx, "admit:"+t.Replay)
		if err != nil {
			return toolError("Check the original request_id before retrying")
		}
		defer unlock()
		existing, err := s.journal.Replay(ctx, t.Actor, t.Replay, s.now())
		if err == nil {
			return createdTask(ctx, existing, existing.ID)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return toolError("Task journal unavailable. No operation submitted")
		}
	}
	// These two tools optionally wait after admission. Only replace the
	// wait, preserving validation and the exact command/target arguments.
	if t.Tool == "run_fastboot_sequence" || t.Tool == "reboot_to_bootrom" {
		if value, ok := args["wait_seconds"]; ok {
			n, valid := value.(json.Number)
			wait, e := n.Int64()
			if !valid || e != nil || wait < 0 || wait > 60 {
				return toolError("wait_seconds must be an integer between 0 and 60")
			}
		}
		args["wait_seconds"] = json.Number("0")
		raw, _ = json.Marshal(args)
	}
	// Wait only for admission. The collector detaches on commit. A lost
	// response cannot cancel a write or cause a second POST here.
	submit, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskAdmission)
	defer cancel()
	result := stationTool(submit, s.catalog.api, h, t.Tool, raw)
	if result == nil {
		return toolError("Tool unavailable for this credential")
	}
	if result.IsError {
		return result
	}
	data, _ := result.StructuredContent.(json.RawMessage)
	reply, err := stationapi.Decode(data)
	if err != nil {
		return result
	}
	links := receiptLinks(t, reply, args)
	if len(links) == 0 {
		return result
	}
	encoded, _ := json.Marshal(receiptGroup{Batch: args["targets"] != nil, Links: links})
	t.ID, t.Receipts, t.Message = stationapi.RandomID(16), string(encoded), "采集器已受理"
	if task := taskObject(reply["task"]); task != nil {
		t.Message = stationapi.MCPTaskProgress(task)
	}
	save, stop := context.WithTimeout(context.WithoutCancel(ctx), taskSaveTimeout)
	defer stop()
	bound, err := s.journal.Bind(save, t)
	if err != nil || bound.Receipts != t.Receipts {
		// A real job exists. Its ordinary receipt is the safe recovery path.
		return result
	}
	return createdTask(ctx, bound, bound.ID)
}

func readLinked(ctx context.Context, session *stationapi.Session, t *stationaccess.MCPTask, links []taskLink) ([]stationapi.Object, error) {
	rows := make([]stationapi.Object, 0, len(links))
	for _, link := range links {
		if !collectorID.MatchString(link.ID) {
			return nil, unknownTask()
		}
		var reply stationapi.Object
		var err error
		if t.Tool == "download_image" || t.Tool == "download_controller_image" {
			// Several request IDs can resolve to the same cached download.
			// An ID-only lookup would lose the accepting request's identity.
			reply, err = session.Original(ctx, stationapi.Attachment{}, link.Request)
		} else {
			reply, err = session.Get(ctx, stationapi.Attachment{}, "/api/task", stationapi.Object{"id": link.ID})
		}
		if err != nil {
			var f *stationapi.Failure
			if errors.As(err, &f) && (f.Status == 401 || f.Status == 403 || f.Status == 404) {
				return nil, unknownTask()
			}
			return nil, err
		}
		task := taskObject(reply["task"])
		if task["id"] != link.ID || task["request_id"] != link.Request || task["kind"] != link.Kind || task["actor"] != t.Actor {
			return nil, unknownTask()
		}
		switch task["state"] {
		case "queued", "running", "completed", "cancelled", "failed", "interrupted":
		default:
			return nil, errors.New("invalid collector state")
		}
		rows = append(rows, task)
	}
	return rows, nil
}

func taskRunning(task stationapi.Object) bool {
	return task["state"] == "queued" || task["state"] == "running"
}

func safelyCancelled(task stationapi.Object) bool {
	if task["state"] != "cancelled" || task["cancel_effective"] != true || task["outcome"] == "unknown" {
		return false
	}
	for _, field := range []string{"result", "flash"} {
		d := taskObject(task[field])
		if d["cleanup_confirmed"] == false || d["desktop_cleanup_confirmed"] == false || d["recovery_required"] == true || d["may_still_be_running"] == true {
			return false
		}
	}
	return true
}

func cancelLinked(ctx context.Context, session *stationapi.Session, rows []stationapi.Object) error {
	var first error
	for _, task := range rows {
		if !taskRunning(task) || task["cancel_requested"] == true {
			continue
		}
		_, err := session.Action(ctx, stationapi.Attachment{}, "cancel_task", stationapi.Object{"task_id": task["id"]})
		if err == nil || first != nil {
			continue
		}
		var f *stationapi.Failure
		if errors.As(err, &f) && f.Status == 409 {
			refused := &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "当前操作不支持安全停止。请继续查询原任务"}
			if f.Detail["code"] == "unsafe-task-cancel" {
				refused.Message = "设备写入已派发，无法安全取消。请继续查询原任务，勿重复写入"
				refused.Data = json.RawMessage(`{"code":"unsafe-task-cancel"}`)
			}
			first = refused
		} else {
			first = err
		}
	}
	return first
}

func (s *stationTasks) manageCollector(ctx context.Context, h http.Header, session *stationapi.Session, t *stationaccess.MCPTask, method string, responses stationapi.Object) (*mcptasks.State, error) {
	var group receiptGroup
	if json.Unmarshal([]byte(t.Receipts), &group) != nil || len(group.Links) < 1 || len(group.Links) > 20 || !group.Batch && len(group.Links) != 1 {
		return nil, errors.New("invalid stored task binding")
	}
	rows, err := readLinked(ctx, session, t, group.Links)
	if err != nil {
		return nil, err
	}
	if method == "tasks/cancel" {
		return nil, cancelLinked(ctx, session, rows)
	}
	form := t.Tool == "read_device_storage" && len(rows) == 1 && s.visible(h, "confirm_flash_selection")
	if method == "tasks/update" {
		// A retry with only previously answered or unknown keys is a no-op.
		if !form || t.Status != "input_required" {
			return nil, nil
		}
		if !mcptasks.Elicitation(ctx) {
			for key := range stationapi.MCPTaskInput(rows[0]) {
				if _, ok := responses[key]; ok {
					return nil, mcptasks.MissingForm()
				}
			}
			return nil, nil
		}
		cancel, err := session.UpdateMCPTaskInput(ctx, rows[0], responses)
		if errors.Is(err, stationapi.ErrMCPTaskInput) {
			return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: err.Error()}
		}
		if err != nil {
			return nil, err
		}
		if cancel {
			if !s.visible(h, "cancel_task") {
				return nil, unknownTask()
			}
			return nil, cancelLinked(ctx, session, rows)
		}
		return nil, nil
	}
	snapshot := projectTasks(t, rows, form, group.Batch)
	if snapshot.Status != t.Status || snapshot.StatusMessage != t.Message {
		previous := t.Updated
		setTaskState(t, s.now(), snapshot.Status, snapshot.StatusMessage)
		saved, err := s.journal.Save(ctx, t, previous)
		if err != nil {
			return nil, err
		}
		if !saved {
			// Another poll observed the same transition or a later one.
			current, err := s.journal.Lookup(ctx, t.Actor, t.ID, s.now())
			if err != nil {
				return nil, err
			}
			if current.Status != snapshot.Status {
				rows, err = readLinked(ctx, session, current, group.Links)
				if err != nil {
					return nil, err
				}
				snapshot = projectTasks(current, rows, form, group.Batch)
			}
			t = current
		}
		base := taskState(t, t.ID)
		snapshot.LastUpdatedAt, snapshot.TTLms = base.LastUpdatedAt, base.TTLms
	}
	return snapshot, nil
}

func projectTasks(t *stationaccess.MCPTask, rows []stationapi.Object, form, batch bool) *mcptasks.State {
	state := taskState(t, t.ID)
	running, cancelled := 0, 0
	for _, row := range rows {
		if taskRunning(row) {
			running++
		}
		if safelyCancelled(row) {
			cancelled++
		}
	}
	if running > 0 {
		state.Status, state.PollIntervalMs = "working", 1000
		state.StatusMessage = fmt.Sprintf("已结束 %d/%d，当前执行或排队 %d", len(rows)-running, len(rows), running)
		if len(rows) == 1 {
			state.StatusMessage = stationapi.MCPTaskProgress(rows[0])
			if form {
				if input := stationapi.MCPTaskInput(rows[0]); input != nil {
					state.Status, state.InputRequests, state.StatusMessage = "input_required", input, "等待核对写入范围和预览计划"
				}
			}
		}
		return state
	}
	state.PollIntervalMs = 0
	if cancelled == len(rows) {
		state.Status, state.StatusMessage = "cancelled", "已取消"
		return state
	}
	state.Status = "completed"
	if !batch {
		result, failed := stationapi.MCPToolTaskResult(t.Tool, rows[0])
		state.StatusMessage = taskString(result["summary"])
		state.Result = stationResult(result)
		state.Result.IsError = state.Result.IsError || failed
		return state
	}
	var results []stationapi.Object
	failures := 0
	for _, task := range rows {
		result, failed := stationapi.MCPToolTaskResult(t.Tool, task)
		if failed {
			failures++
		}
		// A batch can span 20 verbose reports. Return one summary per
		// board and preserve the exact receipt selector for drill-down.
		row := stationapi.Object{"ok": !failed, "task_id": task["id"], "request_id": task["request_id"], "state": task["state"], "summary": result["summary"], "receipt": result["receipt"]}
		if key := taskString(task["key"]); key != "" {
			row["key"] = key
		}
		if targets, ok := task["targets"].([]any); ok && len(targets) == 1 {
			target := taskObject(targets[0])
			for _, name := range []string{"key", "serial", "connection_id"} {
				if value := taskString(target[name]); value != "" {
					row[name] = value
				}
			}
		}
		results = append(results, row)
	}
	state.StatusMessage = fmt.Sprintf("已结束 %d/%d，失败或取消 %d", len(rows), len(rows), failures)
	state.Result = stationResult(stationapi.Object{"ok": failures == 0, "total": len(rows), "ok_count": len(rows) - failures, "failed_count": failures, "pending_count": 0, "results": results})
	state.Result.IsError = failures > 0
	return state
}
