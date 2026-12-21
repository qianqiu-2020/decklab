package stationapi

import (
	"context"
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
		if !match || str(reply, "review") == "" || reply["writes_disk"] != plan.WritesDisk() || len(list(reply, "steps")) != len(plan.Steps) {
			return nil, errors.New("Incomplete plan preview")
		}
		for i, step := range plan.Steps {
			info, _ := list(reply, "steps")[i].(Object)
			if plan.loginStage(i) != "" && plan.loginStage(i+1) != "" {
				h := str(info, "session_handoff")
				if h != stationcases.LoginHandoff("sign-in", plan.loginStage(i+1)) && !(step.Stage == "team-login" && h == "verify-empty") {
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
				step.CaseCode != "" && info["code"] != step.CaseCode || str(info, "desktop_transport") != step.DesktopTransport {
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
