package stationapi

import (
	"context"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationcases"
)

func CaseTool(name string) bool {
	switch name {
	case "run_test_plan", "list_local_test_cases", "get_local_test_round", "save_local_test_case", "delete_local_test_case", "run_local_test_case",
		"list_team_test_cases", "get_team_test_case", "list_team_test_groups", "list_team_test_group_members", "get_team_test_round", "inspect_team_test_failure", "run_team_test_case", "retry_team_test_case":
		return true
	}
	_, ok := teamAuthorTools[name]
	return ok
}

func (s *Session) Case(ctx context.Context, a Attachment, name string, args Object) (Object, error) {
	debug := s.actor == stationaccess.CaseDebugMCP
	if debug && (!stationaccess.CaseDebugTool(name) || s.proof != nil || has(args, "execution_lease")) {
		return nil, errOwner
	}
	if s.actor == stationaccess.CaseMCP && (!stationaccess.CaseTool(name) || a.Key != "" || a.Connection != "" || a.Serial != "" || s.proof != nil || has(args, "device") || has(args, "connection_id")) {
		return nil, errOwner
	}
	if action, ok := teamAuthorTools[name]; ok {
		return s.teamAuthor(ctx, a, action, args)
	}
	const local = "/api/board-test-cases"
	const team = "/api/team-test-cases"
	if has(args, "case_code") && (name != "get_team_test_case" && name != "run_team_test_case" ||
		!stationcases.ValidCaseCode(str(args, "case_code"))) {
		return nil, errors.New("Use a valid case_code together with its TitanX case_id")
	}
	if a.Key != "" || str(args, "connection_id") != "" || str(args, "device") != "" {
		if err := a.Current(args); err != nil {
			return nil, err
		}
	} else if !s.managesCases() && s.actor != stationaccess.CaseMCP {
		switch name {
		case "list_local_test_cases", "list_team_test_cases", "list_team_test_groups", "list_team_test_group_members", "save_local_test_case", "delete_local_test_case":
			// Board-scoped grants still need a target. Web checks the grant
			// before forwarding station-wide library operations.
		default:
			return nil, errOwner
		}
	}
	switch name {
	case "list_team_test_groups", "list_team_test_group_members", "save_local_test_case", "delete_local_test_case":
		if a.Key != "" || a.Connection != "" || a.Serial != "" || has(args, "device") || has(args, "connection_id") {
			return nil, errors.New("This operation accepts no board selector")
		}
	case "inspect_team_test_failure", "retry_team_test_case":
		if a.Serial == "" || str(args, "connection_id") == "" {
			return nil, errors.New(staleConnection)
		}
	}
	path := team
	var q Object
	switch name {
	case "run_test_plan":
		return s.submitCasePlan(ctx, a, args)
	case "save_local_test_case":
		body := pick(args, "name", "commands", "timeout")
		if args["case_id"] != nil || args["revision"] != nil {
			body["id"], body["revision"] = args["case_id"], args["revision"]
		}
		return s.Post(ctx, Attachment{}, local, body)
	case "delete_local_test_case":
		return s.Post(ctx, Attachment{}, local, Object{"action": "delete", "id": args["case_id"], "revision": args["revision"]})
	case "list_local_test_cases":
		path = local
	case "get_local_test_round", "get_team_test_round":
		if a.Serial == "" || !receiptID.MatchString(str(args, "task_id")) {
			return nil, errors.New("Use an identified board and the original task ID")
		}
		if name == "get_local_test_round" {
			path = local
		}
		q = Object{"view": "round", "round": args["round_number"], "task_id": args["task_id"]}
		if name == "get_team_test_round" {
			for _, key := range []string{"page_size", "log_cursor"} {
				if args[key] != nil {
					q[key] = args[key]
				}
			}
		}
	case "list_team_test_cases":
		if args["view"] == "plans" {
			if !s.managesCases() || s.proof != nil || a.Key != "" && (a.Serial == "" || a.Connection == "" || str(args, "connection_id") != a.Connection) {
				return nil, errOwner
			}
			if str(args, "name") != "" {
				return nil, errors.New("Use plan_id or status to filter assigned plans")
			}
			q = pick(args, "page", "plan_id", "status")
			q["view"] = "plans"
		} else {
			if str(args, "plan_id") != "" || str(args, "status") != "" {
				return nil, errors.New("Use view=plans for assigned plans")
			}
			q = Object{"view": "cases", "name": str(args, "name"), "page": args["page"]}
		}
	case "get_team_test_case":
		q = Object{"view": "detail", "id": args["case_id"]}
		if has(args, "case_code") {
			q["case_code"] = args["case_code"]
		}
	case "list_team_test_groups":
		q = Object{"view": "groups"}
	case "list_team_test_group_members":
		q = Object{"view": "members", "id": args["group_id"]}
	case "inspect_team_test_failure":
		q = pick(args, "plan_id", "job_id", "record_id")
		q["view"] = "retry"
	case "run_team_test_case", "retry_team_test_case", "run_local_test_case":
		if name == "run_local_test_case" && args["channel"] == "serial" {
			return s.serialCase(ctx, a, args)
		}
		if has(args, "board_script_sha256") && (name != "run_team_test_case" || has(args, "script_sha256") || has(args, "visual_sha256") || !revisionHash.MatchString(str(args, "board_script_sha256"))) {
			return nil, errors.New("Use board_script_sha256 only for a board script")
		}
		if has(args, "script_sha256") {
			if !s.managesCases() && !debug || s.proof != nil || has(args, "execution_lease") {
				return nil, errOwner
			}
			if name != "run_team_test_case" || has(args, "visual_sha256") || !revisionHash.MatchString(str(args, "script_sha256")) {
				return nil, errors.New("Use script_sha256 only for a reviewed personal pc script")
			}
		}
		if str(args, "connection_id") == "" || a.Serial == "" {
			return nil, errors.New(staleConnection)
		}
		w, done, e := s.Write(a, args)
		if e != nil {
			return nil, e
		}
		defer done()
		body := Object{"case": args["case_id"]}
		if args["rounds"] != nil {
			body["rounds"] = args["rounds"]
		}
		if name == "run_local_test_case" {
			for _, key := range []string{"seconds", "case_revision"} {
				if args[key] != nil {
					body[key] = args[key]
				}
			}
		} else {
			body["source"] = "titanx"
			if name == "run_team_test_case" {
				for _, key := range []string{"case_code", "visual_sha256", "script_sha256", "board_script_sha256", "project"} {
					if args[key] != nil {
						body[key] = args[key]
					}
				}
			}
			if name == "retry_team_test_case" {
				body["retry"] = pick(args, "plan_id", "job_id", "record_id")
			}
		}
		rid := str(args, "request_id")
		result, e := w.Submit(ctx, a, "board-test", rid, body)
		if e != nil {
			return nil, e
		}
		task := obj(result, "task")
		if !oneBoard(task, a.Serial) || !receiptID.MatchString(str(task, "id")) || task["kind"] == nil {
			return nil, unconfirmed(rid, str(task, "id"), errReceipt)
		}
		return a.WithSelection(result), nil
	default:
		return nil, errors.New("unsupported board test operation")
	}
	result, e := s.Get(ctx, a, path, q)
	if e != nil {
		return nil, e
	}
	if name == "get_team_test_case" && has(args, "case_code") {
		item := obj(result, "case")
		want, ok := number64(args, "case_id")
		got, valid := number64(item, "id")
		if !ok || !valid || want != got || item["code"] != args["case_code"] {
			return nil, errors.New("TitanX case_id and case_code do not match")
		}
	}
	if path == local && name == "list_local_test_cases" && a.Key != "" && a.Row["management_mode"] != "port" && !has(result, "test_cases") {
		hardware, e := s.Get(ctx, a, "/api/hardware", Object{"test_cases": 1})
		if e != nil {
			return nil, e
		}
		for _, key := range []string{"test_cases", "test_cases_reason", "test_case_connection"} {
			if v, ok := hardware[key]; ok {
				result[key] = v
			}
		}
	}
	return a.WithSelection(result), nil
}

// A port case uses only the current logged-in shell, never credentials,
// leases or board-specific transports from a previous attachment.
func (s *Session) serialCase(ctx context.Context, a Attachment, args Object) (Object, error) {
	if a.Row["management_mode"] != "port" || a.Serial != "" || a.Connection == "" || args["connection_id"] != a.Connection {
		return nil, errors.New("Serial cases require a current port-mode connection from list_devices")
	}
	revision, ok := number64(args, "case_revision")
	if str(args, "case_id") == "" || !ok || revision < 1 || args["seconds"] != nil ||
		args["rounds"] != nil && args["rounds"] != json.Number("1") || args["execution_lease"] != nil || s.proof != nil {
		return nil, errors.New("Choose a saved Shell case and case_revision for one serial run without a board lease")
	}
	w, done, err := s.Write(a, args)
	if err != nil {
		return nil, err
	}
	defer done()
	rid := str(args, "request_id")
	result, err := w.Submit(ctx, a, "serial-command", rid, Object{"serial": "", "serial_case": args["case_id"], "revision": revision})
	if err != nil {
		return nil, err
	}
	t := obj(result, "task")
	if t["kind"] != "serial-command" || !receiptID.MatchString(str(t, "id")) || !matchedAttachment(t, a) || len(list(t, "board_targets")) != 0 {
		return nil, unconfirmed(rid, str(t, "id"), errReceipt)
	}
	return a.WithSelection(result), nil
}
