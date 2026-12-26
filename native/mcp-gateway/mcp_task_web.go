//go:build decklab_registry_slice

package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

var (
	errWebStopped    = errors.New("Web service stopped")
	errTaskCancelled = errors.New("task cancellation requested")
)

const webInterrupted = "Web 执行中断，未确认原操作结果。请核对原会话，勿重复发送命令"

// A terminal wait or execute_command has no durable collector command job.
// The caller holds a random 256-bit handle. Store only its hash and a sealed,
// bounded reply so terminal output never appears in the grants DB in clear.
// Authorization is still checked independently for every operation.
func webKey(id string) string {
	digest := sha256.Sum256([]byte(id))
	return hex.EncodeToString(digest[:])
}

func webCipher(id string) (cipher.AEAD, error) {
	key, err := hex.DecodeString(id)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func (s *stationTasks) startWeb(ctx context.Context, h http.Header, t *stationaccess.MCPTask, raw json.RawMessage, structuredOnly bool) *mcp.CallToolResult {
	id := stationapi.RandomID(32)
	t.ID = webKey(id)
	budget := 90 * time.Second
	header := h.Clone()
	execute := func(ctx context.Context) *mcp.CallToolResult {
		result := stationTool(ctx, s.catalog.api, header, t.Tool, raw)
		return toolPresentation(t.Tool, boundedWait(t.Tool, raw, result), structuredOnly)
	}
	switch t.Tool {
	case "read_terminal":
		t.Message = "等待串口或终端输出"
		// Bound before the terminal window is calculated, so off, more and
		// truncated_bytes always describe the actual bytes received.
		args, err := stationapi.Decode(raw)
		if err != nil {
			return toolError("Invalid tool arguments")
		}
		if n, ok := args["limit"].(json.Number); ok {
			if size, err := n.Int64(); err == nil && size > 16384 && size <= 65536 {
				args["limit"] = 16384
				raw, _ = json.Marshal(args)
			}
		}
	case "get_task":
		t.Message = "等待原任务状态变化"
	case "get_flash_events":
		t.Message = "等待刷机事件"
	case "execute_command":
		t.Message = "等待 SSH 会话和命令回执"
		budget = time.Hour + 2*time.Minute
		args, err := stationapi.Decode(raw)
		if err != nil {
			return toolError("Invalid tool arguments")
		}
		// Batches already require a connection per row and validate all
		// targets against a single directory snapshot before any dispatch.
		if _, batch := args["targets"]; !batch {
			session, denied := stationSession(s.catalog.api, header, t.Tool)
			if denied != nil {
				return denied
			}
			a, err := stationAttachment(ctx, s.catalog.api, header, args)
			if err == nil {
				err = a.Current(args)
			}
			if err != nil {
				return toolFailure(err)
			}
			// Resolve the exact attachment before returning an SSH handle.
			// Session.Action still validates the lease, access and connection.
			execute = func(ctx context.Context) *mcp.CallToolResult {
				reply, err := session.Action(ctx, a, t.Tool, args)
				if err != nil {
					return toolFailure(err)
				}
				return stationResult(a.WithSelection(reply))
			}
		}
	}
	// Separate from the HTTP request slots. This is only a cap on pending
	// waits, never another queue or a substitute for collector reservations.
	s.mu.Lock()
	if s.closed || len(s.live) >= 16 {
		s.mu.Unlock()
		return toolError("Web task capacity unavailable")
	}
	active, release := context.WithTimeout(context.WithoutCancel(ctx), budget)
	run, stop := context.WithCancelCause(active)
	s.live[t.ID] = stop
	s.done.Add(1)
	s.mu.Unlock()
	finish := func() {
		stop(nil)
		release()
		s.mu.Lock()
		delete(s.live, t.ID)
		s.mu.Unlock()
		s.done.Done()
	}
	if _, err := s.journal.Bind(ctx, t); err != nil {
		finish()
		return toolError("Could not save task handle")
	}
	seed := createdTask(ctx, t, id)
	go func() {
		defer finish()
		s.runWeb(run, t, id, func() *mcp.CallToolResult { return execute(run) })
	}()
	return seed
}

// Never advance a log/event cursor past omitted data. A large wait response
// points back to the original read and offset with a smaller page size.
func boundedWait(tool string, raw json.RawMessage, result *mcp.CallToolResult) *mcp.CallToolResult {
	if tool != "get_task" && tool != "get_flash_events" || result == nil || result.IsError {
		return result
	}
	data, _ := result.StructuredContent.(json.RawMessage)
	if len(data) <= 32<<10 {
		return result
	}
	args, err := stationapi.Decode(raw)
	if err != nil {
		return toolError("Invalid read selector")
	}
	reply, err := stationapi.Decode(data)
	if err != nil {
		return toolError("Invalid read result")
	}
	selector := stationapi.Object{"task_id": args["task_id"], "compact": true}
	out := stationapi.Object{"summary": "刷机事件较多，请从原游标分页读取", "truncated": true}
	if tool == "get_flash_events" {
		selector["limit"] = 5
		for _, key := range []string{"after", "target"} {
			if value, ok := args[key]; ok {
				selector[key] = value
			}
		}
	} else {
		task := taskObject(reply["task"])
		if !collectorID.MatchString(taskString(task["id"])) {
			return toolError("Check the original task with status_only=true")
		}
		selector["task_id"] = task["id"]
		if args["commands_after"] != nil || args["commands_limit"] != nil {
			selector["commands_limit"] = 1
			if cursor := args["commands_after"]; cursor != nil {
				selector["commands_after"] = cursor
			}
		} else {
			selector["status_only"] = true
			delete(selector, "compact")
		}
		if taskRunning(task) {
			out["summary"] = stationapi.MCPTaskProgress(task)
			out["task"] = stationapi.Object{"id": task["id"], "state": task["state"], "kind": task["kind"]}
		} else {
			out, _ = stationapi.MCPTaskResult(task)
			out["truncated"] = true
		}
	}
	if timed, ok := reply["timed_out"].(bool); ok {
		out["timed_out"] = timed
	}
	out["receipt"] = stationapi.Object{"tool": tool, "arguments": selector}
	return stationResult(out)
}

func (s *stationTasks) runWeb(ctx context.Context, t *stationaccess.MCPTask, id string, run func() *mcp.CallToolResult) {
	previous := t.Updated
	status, message := "failed", webInterrupted
	defer func() {
		// A worker failure is a protocol execution failure. Never disclose a
		// panic payload or treat an interrupted command as safe to replay.
		if recover() != nil {
			status, message, t.Sealed = "failed", webInterrupted, nil
		}
		setTaskState(t, s.now(), status, message)
		save, stop := context.WithTimeout(context.Background(), taskSaveTimeout)
		defer stop()
		if saved, err := s.journal.Save(save, t, previous); err != nil || !saved {
			log.Print("MCP task final state was not persisted. Check the access database.")
		}
	}()
	if ctx.Err() != nil {
		if context.Cause(ctx) == errTaskCancelled {
			status, message = "cancelled", "已取消，未开始执行"
		}
		return
	}
	result := run()
	if result == nil {
		return
	}
	if t.Tool == "execute_command" {
		data, _ := result.StructuredContent.(json.RawMessage)
		row, err := stationapi.Decode(data)
		if err == nil {
			rows, batch := row["results"].([]any)
			if !batch {
				rows = []any{row}
			}
			unsent := len(rows) > 0
			limit := (16 << 10) / max(1, len(rows))
			for _, v := range rows {
				item := taskObject(v)
				if output, ok := item["output"].(string); ok && len(output) > limit {
					item["output"] = strings.ToValidUTF8(output[:limit], "")
					item["output_truncated"] = true
					item["hint"] = "Inspect the original session with list_archived_commands"
				}
				unsent = unsent && item["sent"] == false && item["session_closed"] == true
			}
			result = stationResult(row)
			result.IsError = result.IsError || row["ok"] != true
			if context.Cause(ctx) == errTaskCancelled && unsent {
				status, message = "cancelled", "已关闭 SSH 会话，未发送命令"
				return
			}
		}
		// An interrupt after session-send can leave a remote process alive.
		// Deliver its real completion/cleanup evidence, never a false stop.
	} else if context.Cause(ctx) == errTaskCancelled {
		status, message = "cancelled", "已停止等待，原设备操作不受影响"
		return
	} else if context.Cause(ctx) == errWebStopped {
		return
	} else if context.Cause(ctx) == context.DeadlineExceeded {
		result = toolError("The wait expired. Read the original operation before retrying.")
	}
	b, err := json.Marshal(result)
	if err != nil {
		return
	}
	if len(b) > 256<<10 {
		result = toolError("Task output exceeded the reply limit. Read the original record with a smaller page or compact mode.")
		b, _ = json.Marshal(result)
	}
	box, err := webCipher(id)
	if err != nil {
		return
	}
	t.Sealed = box.Seal(nil, nil, b, []byte(t.Actor))
	status, message = "completed", "已完成"
	if result.IsError {
		message = "操作未成功，请核对原回执"
	}
}

func (s *stationTasks) manageWeb(ctx context.Context, t *stationaccess.MCPTask, id, method string) (*mcptasks.State, error) {
	if t.Status == "working" {
		s.mu.Lock()
		stop := s.live[t.ID]
		if method == "tasks/cancel" && stop != nil {
			stop(errTaskCancelled)
		}
		s.mu.Unlock()
		if stop == nil {
			// Recover on first access. Re-read on a race with normal exit.
			previous := t.Updated
			setTaskState(t, s.now(), "failed", webInterrupted)
			saved, err := s.journal.Save(ctx, t, previous)
			if err != nil {
				return nil, err
			}
			if !saved {
				t, err = s.journal.Lookup(ctx, t.Actor, t.ID, s.now())
				if err != nil {
					return nil, err
				}
			}
		}
	}
	state := taskState(t, id)
	if method == "tasks/get" && t.Status == "completed" {
		box, err := webCipher(id)
		if err != nil {
			return nil, err
		}
		b, err := box.Open(nil, nil, t.Sealed, []byte(t.Actor))
		if err != nil {
			return nil, err
		}
		state.Result = new(mcp.CallToolResult)
		if err = json.Unmarshal(b, state.Result); err != nil {
			return nil, err
		}
	}
	return state, nil
}
