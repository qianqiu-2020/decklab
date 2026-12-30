package stationapi

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationshell"
)

// BatchReceipt represents one independently admitted operation. Each write retains its own
// connection, proof, request ID and collector admission. There is no parent
// task whose success could be mistaken for completion on every board.
type BatchReceipt struct {
	Data Object
	Err  error
}

type batchItem struct {
	attachment Attachment
	args       Object
}

func (s *Session) Batch(ctx context.Context, name string, args Object) ([]BatchReceipt, error) {
	if s.actor == stationaccess.CaseMCP || s.actor == stationaccess.CaseDebugMCP {
		return nil, errors.New("Case grants do not support multi-device operations")
	}
	// Some clients materialize the single-device defaults from tools/list.
	// Discard only those inert defaults. Never inherit a selector or proof.
	common := maps.Clone(args)
	delete(common, "targets")
	maps.DeleteFunc(common, func(k string, v any) bool {
		switch k {
		case "connection_id", "control_id":
			return v == ""
		case "execution_lease":
			return v == nil
		case "sid":
			return name == "send_input" && v == "serial"
		case "request_id", "recover_from":
			return name == "start_task" && v == ""
		case "resolve_flash_target", "new_session":
			return name == "start_task" && v == false
		case "wiring_revision", "ssh_user", "ssh_password":
			return name == "start_task" && v == nil
		}
		return false
	})
	task := false
	switch name {
	case "start_task":
		if common["kind"] != "identify" || len(common) != 1 {
			return nil, errors.New("Batch start_task accepts only kind=identify and targets")
		}
		task = true
	case "run_test_plan":
		if common["action"] == "template" || has(common, "template") {
			return nil, errors.New("Generate a template for one selected board at a time")
		}
		if common["review"] != nil || !s.managesCases() {
			return nil, errors.New("Use a maintainer grant and put each preview review in its target")
		}
		if plan, err := ParseCasePlan(common["plan"]); err != nil {
			return nil, err
		} else if plan.hasUploads() {
			return nil, errors.New("Use one board for an upload bound to a single boot")
		}
		task = common["action"] == "start"
	case "execute_adb_command", "execute_session_command", "run_local_test_case", "run_team_test_case":
		if args["script_sha256"] != nil {
			return nil, errors.New("Confirm and run a workstation script on one device at a time")
		}
		task = true
	case "send_input", "execute_command", "execute_terminal_command":
	default:
		return nil, errors.New("This operation does not support targets")
	}
	for _, key := range []string{"device", "connection_id", "request_id", "execution_lease", "sid", "control_id"} {
		if has(common, key) {
			return nil, fmt.Errorf("Put %s inside each targets entry, not at the top level", key)
		}
	}
	targets := list(args, "targets")
	if len(targets) < 1 || len(targets) > 20 {
		return nil, errors.New("Provide 1–20 targets")
	}
	// Validate the full list before any side effects. Never let an item
	// replace the shared command, kind, case, script digest or revision.
	items := make([]batchItem, len(targets))
	rows := make([]BatchReceipt, len(targets))
	devices, connections, requests := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i, raw := range targets {
		target, _ := raw.(Object)
		device, conn, rid := str(target, "device"), str(target, "connection_id"), str(target, "request_id")
		if strings.TrimSpace(device) == "" || strings.TrimSpace(conn) == "" || devices[device] || connections[conn] {
			return nil, fmt.Errorf("targets[%d] requires a distinct device and current connection_id", i)
		}
		devices[device], connections[conn] = true, true
		if task && (!requestID.MatchString(rid) || requests[rid]) {
			return nil, fmt.Errorf("targets[%d] requires a unique request_id. %s", i, invalidRequest)
		}
		if name == "run_test_plan" && task && str(target, "review") == "" {
			return nil, fmt.Errorf("targets[%d] requires its preview review", i)
		}
		requests[rid] = true
		for k := range target {
			switch {
			case name == "start_task" && k == "login_os" && stationshell.LoginOS(str(target, k)):
			case k == "device", k == "connection_id", k == "request_id" && task,
				k == "execution_lease" && name != "run_team_test_case" && name != "run_test_plan", k == "review" && task && name == "run_test_plan",
				(k == "sid" || k == "control_id") && (name == "send_input" || name == "execute_terminal_command"):
			default:
				return nil, fmt.Errorf("Unexpected field in targets[%d]", i)
			}
		}
		items[i].args = maps.Clone(common)
		maps.Copy(items[i].args, target)
		rows[i].Data = pick(target, "device", "connection_id", "request_id", "sid")
	}
	dir, err := s.Get(ctx, Attachment{}, "/api/devices", nil)
	if err != nil {
		return nil, err
	}
	// Resolve aliases from one authorized snapshot. A stale or missing
	// connection fails only that row and is never looked up a second time.
	for i, item := range items {
		a, e := Select(dir, str(item.args, "device"))
		if e == nil {
			e = a.Current(item.args)
		}
		if e != nil {
			rows[i].Err = e
			continue
		}
		items[i].attachment = a
		rows[i].Data["key"], rows[i].Data["serial"] = a.Key, a.Serial
		a.WithSelection(rows[i].Data)
	}
	var group sync.WaitGroup
	queue := make(chan int)
	for range min(len(items), 4) {
		group.Go(func() {
			for i := range queue {
				if err := ctx.Err(); err != nil {
					rows[i].Err = failure("not-started", "Batch stopped before dispatch")
					continue
				}
				item := items[i]
				run := s.Action
				if CaseTool(name) {
					run = s.Case
				}
				reply, e := run(ctx, item.attachment, name, item.args)
				if e != nil {
					var f *Failure
					if name == "send_input" && InputNotIssued(e) {
						rows[i].Data["outcome"] = "not-issued"
					} else if errors.As(e, &f) && f.Attempted && !f.Rejected {
						rows[i].Data["outcome"] = "unknown"
					}
					rows[i].Err = e
					continue
				}
				rows[i].Err = batchResult(rows[i].Data, reply, name, item, task)
			}
		})
	}
	for i := range items {
		if rows[i].Err == nil {
			queue <- i
		}
	}
	close(queue)
	group.Wait()
	return rows, nil
}

func matchedAttachment(t Object, a Attachment) bool {
	targets := list(t, "targets")
	if len(targets) != 1 || a.Serial != "" && has(t, "board_targets") && !oneBoard(t, a.Serial) {
		return false
	}
	target, _ := targets[0].(Object)
	return a.Connection != "" && target["connection_id"] == a.Connection && str(target, "serial") == a.Serial
}

func batchResult(row, reply Object, name string, item batchItem, task bool) error {
	if name == "run_test_plan" {
		maps.Copy(row, reply)
		return nil
	}
	if task {
		t := obj(reply, "task")
		// Submit already checks kind equivalence (including TitanX plans).
		// Batches also need positive evidence of kind and attachment.
		if str(t, "kind") == "" || t["request_id"] != row["request_id"] || !receiptID.MatchString(str(t, "id")) || !matchedAttachment(t, item.attachment) {
			return unconfirmed(str(row, "request_id"), str(t, "id"), errReceipt)
		}
		row["task"] = taskView(reply, true)
		row["pending"] = active(t)
		row["ok"] = active(t) || t["state"] == "completed" && (t["outcome"] == "acknowledged" || t["outcome"] == "observed" || t["outcome"] == "verified")
		if name == "execute_session_command" && !active(t) {
			data := obj(t, "result")
			receipt := obj(data, str(item.args, "channel")+"_receipt")
			exit, known := number64(receipt, "exit_code")
			row["ok"] = t["state"] == "completed" && t["outcome"] == "observed" && data["cleanup_confirmed"] == true && receipt["state"] == "exited" && known && exit == 0
		}
		return nil
	}
	if name == "send_input" {
		expected := len(str(item.args, "data"))
		if item.args["enter"] == true {
			expected++
		}
		written, ok := number64(reply, "written")
		if ok {
			row["written"] = written
		}
		if !ok || written != int64(expected) || reply["ok"] != true || reply["outcome"] == "unknown" {
			return &Failure{Message: "Input delivery unconfirmed. Read the original terminal before any further input.", Detail: Object{"code": "input-unconfirmed", "outcome": "unknown"}, Attempted: true}
		}
		row["ok"], row["outcome"] = true, "written"
		return nil
	}
	// Keep the entire combined MCP receipt below the transport limit, even
	// when every terminal prints heavily. Preserve offsets and exit status.
	for _, key := range []string{"stdout", "output"} {
		if text, cut := boundedText(str(reply, key), 8192); cut {
			reply[key], reply["output_truncated"] = text, true
		}
	}
	maps.Copy(row, reply)
	if name == "execute_terminal_command" {
		row["ok"] = reply["outcome"] == "observed" && reply["exit_code"] == 0
	}
	return nil
}
