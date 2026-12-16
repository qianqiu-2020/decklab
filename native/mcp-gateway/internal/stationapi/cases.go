package stationapi

import (
	"context"
	"errors"

	"decklab/mcp-gateway/internal/stationaccess"
)

func CaseTool(name string) bool {
	switch name {
	case "list_local_test_cases", "get_local_test_round", "save_local_test_case", "delete_local_test_case", "run_local_test_case",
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
	if a.Key != "" || str(args, "connection_id") != "" || str(args, "device") != "" {
		if err := a.Current(args); err != nil {
			return nil, err
		}
	} else if s.actor != "web" && s.actor != stationaccess.CaseMCP && !(debug && name == "list_team_test_cases") {
		return nil, errOwner
	}
	switch name {
	case "list_team_test_groups", "list_team_test_group_members", "save_local_test_case", "delete_local_test_case", "inspect_team_test_failure", "retry_team_test_case":
		if s.actor != "web" {
			return nil, errOwner
		}
	}
	path := team
	var q Object
	switch name {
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
	case "list_team_test_cases":
		q = Object{"view": "cases", "name": str(args, "name"), "page": args["page"]}
	case "get_team_test_case":
		q = Object{"view": "detail", "id": args["case_id"]}
	case "list_team_test_groups":
		q = Object{"view": "groups"}
	case "list_team_test_group_members":
		q = Object{"view": "members", "id": args["group_id"]}
	case "inspect_team_test_failure":
		if str(args, "connection_id") == "" || a.Serial == "" {
			return nil, errors.New(staleConnection)
		}
		q = pick(args, "plan_id", "job_id", "record_id")
		q["view"] = "retry"
	case "run_team_test_case", "retry_team_test_case", "run_local_test_case":
		if has(args, "script_sha256") {
			if s.actor != "web" && !debug || s.proof != nil || has(args, "execution_lease") {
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
				for _, key := range []string{"visual_sha256", "script_sha256", "project"} {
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
	if path == local && name == "list_local_test_cases" && a.Key != "" && !has(result, "test_cases") {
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
