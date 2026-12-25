package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"decklab/mcp-gateway/internal/stationcases"
)

// MCP uses the very same preview stamp and per-board admission as Web.
// The only recovery for a lost start response is an actor-scoped read.
func (s *Session) submitCasePlan(ctx context.Context, a Attachment, args Object) (Object, error) {
	if !s.managesCases() || s.proof != nil || has(args, "execution_lease") {
		return nil, errOwner
	}
	if a.Serial == "" || a.Connection == "" || args["connection_id"] != a.Connection {
		return nil, errors.New(staleConnection)
	}
	if args["action"] == "template" {
		for k := range args {
			switch k {
			case "device", "connection_id", "action", "template":
			default:
				return nil, errors.New("Template takes only the current board selection and template")
			}
		}
		options, err := parseReleaseOptions(obj(args, "template"))
		if err != nil {
			return nil, err
		}
		reply, err := s.Post(ctx, a, "/api/case-plans", pick(args, "action", "template"))
		if err != nil {
			return nil, err
		}
		plan, err := ParseCasePlan(reply["plan"])
		if err != nil || plan.TeamBatches != nil || plan.WritesDisk() || plan.hasUploads() || reply["key"] != a.Key || reply["serial"] != a.Serial || reply["connection_id"] != a.Connection ||
			reply["template_id"] != "debian-release" || reply["suite"] != options.suite || reply["chip"] != options.chip || obj(reply, "coverage") == nil {
			return nil, errors.New("Unconfirmed release template or board selection")
		}
		reply["ok"] = true
		return reply, nil
	}
	if has(args, "template") {
		return nil, errors.New("Use action=template separately before previewing a plan")
	}
	plan, e := ParseCasePlan(args["plan"])
	if e != nil {
		return nil, e
	}
	action := textOr(args, "action", "preview")
	request := str(args, "request_id")
	body := Object{"plan": plan, "action": action}
	switch action {
	case "preview":
		if has(args, "review") || has(args, "request_id") || args["confirm_flash"] == true {
			return nil, errors.New("Preview takes only the plan and current board selection")
		}
	case "start":
		if !requestID.MatchString(request) || str(args, "review") == "" || plan.WritesDisk() && args["confirm_flash"] != true {
			return nil, errors.New("Use the board's preview review, a unique request_id and explicit confirm_flash for disk writes")
		}
		body["review"], body["request_id"], body["confirm_flash"] = args["review"], request, args["confirm_flash"] == true
	default:
		return nil, errors.New("Choose preview or start")
	}
	reply, e := s.Post(ctx, a, "/api/case-plans", body)
	match := e == nil && reply["key"] == a.Key && reply["serial"] == a.Serial && reply["connection_id"] == a.Connection
	if action == "preview" {
		if e != nil {
			return nil, e
		}
		expanded, groups, err := s.ExpandPlan(ctx, plan)
		if err != nil {
			return nil, err
		}
		if len(groups) > 0 || has(reply, "expanded_steps") {
			checked, err := ParseCasePlan(Object{"name": plan.Name, "steps": reply["expanded_steps"]})
			if err != nil || !reflect.DeepEqual(checked, expanded) {
				return nil, errors.New("Mixed case changed during preview")
			}
		}
		if !match || str(reply, "review") == "" || reply["writes_disk"] != plan.WritesDisk() || len(list(reply, "steps")) != len(expanded.Steps) {
			return nil, errors.New("Incomplete plan preview")
		}
		if got, want := jsonBatches(reply["team_batches"]), jsonBatches(plan.TeamBatches); got != want || has(reply, "team_batches") != (plan.TeamBatches != nil) {
			return nil, errors.New("Unconfirmed team batch selection")
		}
		device := ""
		for i, step := range expanded.Steps {
			info, _ := list(reply, "steps")[i].(Object)
			batch, index := stationcases.StepPlan(expanded).BatchAt(i)
			if batch > 0 {
				b, ok := number64(info, "team_batch")
				pos, valid := number64(info, "batch_index")
				rounds, hasCount := number64(info, "total_rounds")
				code := str(info, "device_code")
				if !ok || !valid || !hasCount || int(b) != batch || int(pos) != index || int(rounds) != step.Rounds ||
					code == "" || device != "" && code != device || info["kind"] != "titanx" || info["personal"] != true ||
					info["case_id"] != step.CaseID || info["code"] != step.CaseCode || info["project"] != step.Project ||
					info["target"] != "board" || info["execution_mode"] != "script" || info["script_sha256"] != step.BoardSHA {
					return nil, errors.New("Unconfirmed batch member or personal device")
				}
				device = code
			} else if has(info, "team_batch") || has(info, "batch_index") {
				return nil, errors.New("Unexpected team batch")
			}
			if !expanded.temporaryStep(i).matches(info) {
				return nil, errors.New("Temporary file steps differ from the requested upload")
			}
			if g, ok := groups[i]; ok {
				rev, _ := number64(info, "mixed_revision")
				n, _ := number64(info, "mixed_step")
				if info["mixed_id"] != g.ID || rev != g.Revision || int(n) != g.Index || info["kind"] != step.Kind {
					return nil, errors.New("Mixed case preview does not match the saved steps")
				}
			} else if has(info, "mixed_id") {
				return nil, errors.New("Unexpected mixed case in preview")
			}
			if expanded.loginStage(i) != "" && expanded.loginStage(i+1) != "" {
				h := str(info, "session_handoff")
				if h != stationcases.LoginHandoff("sign-in", expanded.loginStage(i+1)) && !(step.Stage == "team-login" && h == "verify-empty") {
					return nil, errors.New("Missing or invalid desktop session handoff in plan preview")
				}
			} else if has(info, "session_handoff") {
				return nil, errors.New("Unexpected desktop session handoff in plan preview")
			}
			if step.Kind == "pc" {
				rev, ok := number64(info, "revision")
				if !ok || rev != step.Revision || info["target"] != "pc" || !revisionHash.MatchString(str(info, "script_sha256")) {
					return nil, errors.New("Unconfirmed local PC script or revision")
				}
			}
			if step.Kind == "flash" && (info["skip_ec"] != step.SkipEC || info["target_storage"] != step.Storage ||
				obj(info, "image")["id"] != step.Artifact || str(obj(info, "firmware"), "id") != step.Firmware || info["verify"] != step.Verify) ||
				step.CaseCode != "" && info["code"] != step.CaseCode || str(info, "desktop_transport") != step.DesktopTransport ||
				str(info, "initial_user_run_id") != step.InitialUserRunID || has(info, "initial_user_run_id") != (step.InitialUserRunID != "") {
				return nil, errors.New("Plan preview does not match the requested case, desktop transport or flash scope")
			}
		}
		reply["ok"] = true
		return reply, nil
	}
	if match && reply["request_id"] == request && receiptID.MatchString(str(reply, "task_id")) {
		reply["ok"], reply["pending"] = true, true
		return reply, nil
	}
	var f *Failure
	if errors.As(e, &f) && f.Rejected {
		return nil, e
	}
	original, e := s.Original(ctx, a, request)
	t := obj(original, "task")
	prior, parseErr := ParseCasePlan(obj(t, "result")["case_plan"])
	if e != nil || parseErr != nil || !reflect.DeepEqual(prior, plan) || t["kind"] != "case-plan" || !matchedAttachment(t, a) || !receiptID.MatchString(str(t, "id")) {
		return nil, unconfirmed(request, "", errReceipt)
	}
	return Object{"ok": active(t) || t["state"] == "completed" && observed(t), "pending": active(t), "task_id": t["id"], "request_id": request, "state": t["state"], "replayed": true}, nil
}

// Reply numbers have been decoded with UseNumber. Compare their exact wire values.
func jsonBatches(in any) string { b, _ := json.Marshal(in); return string(b) }
