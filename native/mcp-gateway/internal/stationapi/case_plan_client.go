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
		if err != nil {
			return nil, err
		}
		coverage := obj(reply, "coverage")
		if !options.bindTemplateImage(&plan, coverage) {
			return nil, errPlanImageChanged
		}
		valid := false
		if options.full() {
			cat, e := s.Visual(ctx, "list_visual_cases", nil)
			valid = e == nil && options.validFullPlan(plan, coverage, cat)
		} else {
			valid = options.validTemplatePlan(plan, coverage)
		}
		if !valid || plan.WritesDisk() || plan.hasUploads() || reply["key"] != a.Key || reply["serial"] != a.Serial || reply["connection_id"] != a.Connection ||
			reply["template_id"] != "debian-release" || !options.matchesSuite(str(reply, "suite")) || reply["chip"] != options.chip || obj(reply, "coverage") == nil {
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
			// Local clients may supply just the selected key, serial and
			// connection. ReviewPlan always validates the live registry row.
			// When we also have a snapshot, reject a conflicting reply.
			chip := str(info, "chip")
			if has(info, "after_flash") != step.AfterFlash || step.AfterFlash &&
				(info["kind"] != "check" || info["after_flash"] != true || chip != "K1" && chip != "K3" ||
					a.RegistryDegraded() || a.Row != nil && !a.releaseBoard(chip)) {
				return nil, errors.New("Plan preview does not confirm the requested post-flash check")
			}
			if step.Kind == "check" && (step.ImageTaskID != "" || has(info, "image")) {
				image, err := DecodePlanImage(info["image"])
				if i != 0 || err != nil || !image.Matches(expanded.Steps) {
					return nil, errPlanImageChanged
				}
			}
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

func (o releaseOptions) matchesSuite(got string) bool {
	return got == o.suite || o.suite == "local-desktop" && got == "desktop-basics"
}

// Additional batches are meaningful only for the full, ordered daily set.
// The collector binds every hash to the installed index again at preview.
func (o releaseOptions) validTemplatePlan(plan CasePlan, coverage Object) bool {
	if !o.layered() {
		return plan.TeamBatches == nil
	}
	group, ok := number64(coverage, "group_id")
	rows := list(coverage, "selected")
	daily := o.suite == "daily-batch"
	if !ok || group < 1 || len(rows) == 0 || len(plan.Steps) == 0 || coverage["verify_case"] != (o.verify != nil) ||
		!reflect.DeepEqual(plan.Steps[0], debianGate()) || daily != (plan.TeamBatches != nil) ||
		daily && (len(rows) != 8 || len(plan.TeamBatches) != 1 || len(plan.TeamBatches[0]) != len(rows)) ||
		o.suite == "board" && (coverage["layer"] != o.layer || len(rows) > 16) ||
		o.suite == "system" && len(rows) != 2 || len(o.checks) > 0 && len(o.checks) != len(rows) {
		return false
	}
	next := 1
	verify := func() bool {
		if o.verify == nil {
			return true
		}
		if next >= len(plan.Steps) || !reflect.DeepEqual(plan.Steps[next], *o.verify) {
			return false
		}
		next++
		return true
	}
	if !verify() {
		return false
	}
	seen := map[string]bool{}
	for i, raw := range rows {
		row, _ := raw.(Object)
		n, valid := number64(row, "step")
		id := str(row, "id")
		host := o.suite == "system" && i == 1
		if host && !verify() || !valid || int(n) != next+1 || next >= len(plan.Steps) || id == "" || seen[id] ||
			row["project"] != "Debian" || (o.layer == "desktop") != (row["required_desktop"] == "gnome") ||
			len(o.checks) > 0 && id != o.checks[i] || daily && plan.TeamBatches[0][i] != next+1 {
			return false
		}
		seen[id] = true
		step := plan.Steps[next]
		if step.Kind != "titanx" || step.Project != "Debian" || step.Rounds != 1 || step.CaseCode == "" || step.Temporary != nil ||
			host != (step.ScriptSHA != "") || host == (step.BoardSHA != "") ||
			(o.suite == "system" || daily && i >= 3) && id != "TX-"+step.CaseID {
			return false
		}
		next++
	}
	return verify() && next == len(plan.Steps)
}
