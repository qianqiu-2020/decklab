//go:build decklab_registry_slice

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/mcptasks"
	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	taskLifetime    = 7 * 24 * time.Hour
	taskRetention   = 24 * time.Hour
	taskAdmission   = 45 * time.Second
	taskSaveTimeout = 5 * time.Second
)

type taskPolicy uint8

const (
	synchronous taskPolicy = iota
	collectorTask
	webTask
)

// The existing catalog and schema are identical for all clients. Only an
// opted-in call gets here, and only an actual admission is a collector task.
func taskMode(name string, args stationapi.Object) taskPolicy {
	switch name {
	case "start_task":
		switch args["kind"] {
		case "identify", "ssh-connect", "adb-connect", "ssh-enable", "hardware-enter-download":
			return collectorTask
		}
	case "run_test_plan":
		if args["action"] == "start" {
			return collectorTask
		}
	case "download_image", "download_controller_image":
		if args["lookup_only"] != true {
			return collectorTask
		}
	case "execute_adb_command", "execute_session_command", "upload_file", "download_file", "copy_file",
		"run_local_test_case", "run_team_test_case", "reconnect_serial", "confirm_device_archive_association",
		"preview_flash", "start_flash", "stream_flash", "prepare_stream_flash", "confirm_prepared_stream_flash",
		"confirm_stream_flash_layout", "boot_ram", "inspect_flash_disks", "read_device_storage", "confirm_flash_selection",
		"read_board_eeprom", "save_board_eeprom", "set_boot_priority", "run_fastboot_sequence", "reboot_to_bootrom",
		"identify_board_at_control_slot", "identify_boards_at_control_slots",
		"import_controller_image", "prepare_cached_image", "edit_image_workspace", "select_image_partition_table":
		return collectorTask
	case "read_terminal", "get_task", "get_flash_events":
		if wait, _ := args["wait_seconds"].(float64); wait > 0 {
			return webTask
		}
	case "execute_command":
		// Preserve the station's SSH session reuse and close policy.
		// Never send an interrupt to a shared interactive terminal.
		if timeout, given := args["timeout"].(float64); !given || timeout > 10 {
			return webTask
		}
	}
	return synchronous
}

type stationTasks struct {
	catalog catalog
	journal *stationaccess.MCPJournal
	now     func() time.Time
	writes  sync.Map // same admission or handle only, never device scheduling
	mu      sync.Mutex
	live    map[string]context.CancelCauseFunc
	done    sync.WaitGroup
	closed  bool
}

func newStationTasks(c catalog, j *stationaccess.MCPJournal) *stationTasks {
	return &stationTasks{catalog: c, journal: j, now: time.Now, live: make(map[string]context.CancelCauseFunc)}
}

func (s *stationTasks) close() {
	s.mu.Lock()
	s.closed = true
	for _, stop := range s.live {
		stop(errWebStopped)
	}
	s.mu.Unlock()
	s.done.Wait()
}

// serialize prevents concurrent HTTP retries from issuing two submissions
// before the first one has published its durable receipt. Mutations on a
// handle also read a fresh receipt after the previous mutation finishes.
func (s *stationTasks) serialize(ctx context.Context, key string) (func(), error) {
	ready := make(chan struct{})
	for {
		active, loaded := s.writes.LoadOrStore(key, ready)
		if !loaded {
			return func() { s.writes.Delete(key); close(ready) }, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-active.(chan struct{}):
		}
	}
}

func (s *stationTasks) visible(h http.Header, tool string) bool {
	scope := h.Get("X-DeckLab-MCP-Grant-Scope")
	if h.Get("X-DeckLab-MCP-Owner") == "1" {
		scope = "owner"
	} else if scope == stationaccess.CaseMCP {
		return stationaccess.CaseTool(tool)
	} else if scope == stationaccess.CaseDebugMCP {
		return stationaccess.CaseDebugTool(tool)
	} else if slices.Contains(s.catalog.OwnerTools, tool) {
		return false
	}
	return !slices.Contains(s.catalog.ToolExclusions[scope], tool) &&
		slices.ContainsFunc(s.catalog.Tools, func(t *mcp.Tool) bool { return t.Name == tool })
}

func newTaskRecord(now time.Time, actor, name string) *stationaccess.MCPTask {
	lifetime := taskLifetime
	if name == "run_test_plan" {
		// The plan coordinator can run for seven days plus five minutes.
		// Allow for admission, reconnection and a full day of retention.
		lifetime = 9 * 24 * time.Hour
	}
	return &stationaccess.MCPTask{
		Actor: actor, Tool: name, Status: "working",
		Created: now.UnixMilli(), Updated: now.UnixMilli(), Expires: now.Add(lifetime).UnixMilli(),
	}
}

func (s *stationTasks) begin(ctx context.Context, h http.Header, name string, raw json.RawMessage, args stationapi.Object, structuredOnly bool) *mcp.CallToolResult {
	mode := taskMode(name, args)
	if mode == synchronous {
		return nil
	}
	actor := h.Get("X-DeckLab-MCP-Principal")
	if actor == "" || !callerID.MatchString(h.Get("X-DeckLab-MCP-Caller")) {
		return toolError("Missing station principal")
	}
	t := newTaskRecord(s.now(), actor, name)
	if mode == webTask {
		return s.startWeb(ctx, h, t, raw, structuredOnly)
	}
	if !s.visible(h, "get_task") || !s.visible(h, "cancel_task") {
		return nil
	}
	// A caller without form support must receive the ordinary storage
	// receipt so it can use preview/confirm and cancel_task itself.
	if name == "read_device_storage" && (!mcptasks.Elicitation(ctx) || !s.visible(h, "confirm_flash_selection")) {
		return nil
	}
	return s.admit(ctx, h, t, raw)
}

func taskState(t *stationaccess.MCPTask, id string) *mcptasks.State {
	format := func(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339Nano) }
	ttl := t.Expires - t.Created
	state := &mcptasks.State{TaskID: id, Status: t.Status, StatusMessage: t.Message, CreatedAt: format(t.Created), LastUpdatedAt: format(t.Updated), TTLms: &ttl}
	switch t.Status {
	case "working", "input_required":
		state.PollIntervalMs = 1000
	case "failed":
		state.Error = &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: t.Message}
	}
	return state
}

func createdTask(ctx context.Context, t *stationaccess.MCPTask, id string) *mcp.CallToolResult {
	mcptasks.Created(ctx, taskState(t, id))
	return &mcp.CallToolResult{Content: []mcp.Content{}}
}

func setTaskState(t *stationaccess.MCPTask, now time.Time, status, message string) {
	t.Status, t.Message = status, message
	t.Updated = max(t.Updated+1, now.UnixMilli())
	if status != "working" && status != "input_required" {
		t.Expires = min(t.Expires, t.Updated+taskRetention.Milliseconds())
	}
}

var taskHandle = regexp.MustCompile(`^(?:[a-f0-9]{32}|[a-f0-9]{64})$`)

func unknownTask() error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "Unknown or expired taskId"}
}

func (s *stationTasks) Manage(ctx context.Context, h http.Header, method, id string, responses map[string]any) (*mcptasks.State, error) {
	actor := h.Get("X-DeckLab-MCP-Principal")
	if actor == "" || !callerID.MatchString(h.Get("X-DeckLab-MCP-Caller")) || !taskHandle.MatchString(id) {
		return nil, unknownTask()
	}
	if method != "tasks/get" {
		unlock, err := s.serialize(ctx, "manage:"+actor+":"+id)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	key := id
	if len(id) == 64 {
		key = webKey(id)
	}
	t, err := s.journal.Lookup(ctx, actor, key, s.now())
	if errors.Is(err, sql.ErrNoRows) {
		return nil, unknownTask()
	}
	if err != nil {
		return nil, err
	}
	if !s.visible(h, t.Tool) {
		return nil, unknownTask()
	}
	if t.Receipts == "" {
		return s.manageWeb(ctx, t, id, method)
	}
	if !s.visible(h, "get_task") || method == "tasks/cancel" && !s.visible(h, "cancel_task") {
		return nil, unknownTask()
	}
	session, denied := stationSession(s.catalog.api, h, t.Tool)
	if denied != nil {
		return nil, unknownTask()
	}
	return s.manageCollector(ctx, h, session, t, method, responses)
}
