package stationapi

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
)

const visualRunPath = "/api/visual-case-run"
const visualAccountPath = "/api/visual-login-account"
const visualBoardPath = "/api/board-visual-test"
const visualDefinitionPath = "/api/visual-case-definition"

func VisualTool(name string) bool {
	switch name {
	case "check_board_visual_agent", "list_visual_cases", "start_visual_case_run", "get_visual_case_run", "list_visual_case_runs", "get_visual_case_replay", "draft_visual_case", "save_visual_case", "get_visual_login_account", "save_visual_login_account", "set_visual_login_access", "remove_visual_login_account", "run_board_visual_test", "get_board_visual_test":
		return true
	}
	return false
}

var visualRevision = regexp.MustCompile("^[a-f0-9]{64}$")
var visualRunID = regexp.MustCompile("^[a-f0-9]{32}$")

// Recovery and reuse are distinct read-only operations. An older server
// ignoring either selector must not be mistaken for a negative lookup.
func (s *Session) visualAccount(ctx context.Context, a Attachment, q Object) (Object, error) {
	setup, reuse := has(q, "initial_setup_boot_id"), has(q, "initial_user_run_id")
	if !setup && !reuse {
		return s.Get(ctx, a, visualAccountPath, nil)
	}
	if !s.managesCases() || setup == reuse || setup && !stationadb.ValidBoot(str(q, "initial_setup_boot_id")) || reuse && !visualRunID.MatchString(str(q, "initial_user_run_id")) {
		return nil, errors.New("Board maintenance access and exactly one original setup boot ID or initial-user run ID are required")
	}
	data, err := s.Get(ctx, a, visualAccountPath, q)
	if err != nil {
		return nil, err
	}
	prior, ok := data["initial_setup_run_id"].(string)
	if setup && (data["initial_setup_boot_id"] != q["initial_setup_boot_id"] || !ok || prior != "" && !visualRunID.MatchString(prior)) ||
		reuse && (data["initial_user_run_id"] != q["initial_user_run_id"] || !stationadb.ValidBoot(str(data, "initial_user_boot_id")) || data["can_start_login"] != true) {
		return nil, errors.New("The station could not verify the original initial-user request")
	}
	return data, nil
}

// The public tool schema has a flat object root for MCP clients. Require
// one complete form here, and pass both through when supplied so the Web
// catalogue can compare them using its own numbering and length rules.
func visualCaseDefinition(args Object) (Object, error) {
	d := Object{"action": "save"}
	for k, v := range args {
		switch k {
		case "title", "steps", "assertion":
			if strings.TrimSpace(str(args, k)) == "" {
				return nil, errors.New("Provide nonblank text for " + k)
			}
		case "step_pairs":
			if len(list(args, k)) == 0 {
				return nil, errors.New("Provide step_pairs as an array of operations and expected results")
			}
		case "case_id", "version", "desktop", "input_limits":
			if v == nil {
				continue
			}
		default:
			return nil, errors.New("Unexpected field for save_visual_case")
		}
		d[k] = v
	}
	if !has(d, "title") || !has(d, "step_pairs") && (!has(d, "steps") || !has(d, "assertion")) {
		return nil, errors.New("Provide a title and either step_pairs or both steps and assertion")
	}
	if d["case_id"] != nil {
		n, e := integer(d, "version", 0, 1, 1<<31-1)
		if e != nil || n < 1 || strings.TrimSpace(str(d, "case_id")) == "" {
			return nil, errors.New("Provide the custom case ID and its current version when updating")
		}
	} else if d["version"] != nil {
		return nil, errors.New("A version requires a custom case ID")
	}
	return d, nil
}

func (s *Session) Visual(ctx context.Context, name string, args Object) (Object, error) {
	if !VisualTool(name) {
		return nil, errors.New("unknown visual case tool")
	}
	if has(args, "desktop_transport") && (name != "start_visual_case_run" || args["desktop_transport"] != "usb" || !stationcases.USBDesktopStage(str(args, "stage"))) {
		return nil, errors.New("Use desktop_transport=usb only with initial-user, login-desktop, team-setup, team-login or team-login-desktop")
	}
	switch name {
	case "draft_visual_case", "save_visual_case", "save_visual_login_account", "set_visual_login_access", "remove_visual_login_account":
		if !s.managesCases() {
			return nil, errOwner
		}
	}
	fields := func(names ...string) Object {
		d := Object{}
		for _, k := range names {
			if args[k] != nil {
				d[k] = args[k]
			}
		}
		return d
	}
	var none Attachment
	switch name {
	case "list_visual_cases":
		return s.Get(ctx, none, "/api/visual-case-catalog", nil)
	case "get_visual_case_run":
		return s.Get(ctx, none, visualRunPath, fields("run_id"))
	case "get_board_visual_test":
		return s.Get(ctx, none, visualBoardPath, fields("chat_id", "turn_id", "frame_id", "serial"))
	case "get_visual_case_replay":
		q := fields("run_id", "case_id", "frame_id")
		if args["recorded"] == true {
			q["recorded"] = "1"
		}
		if args["before_input"] != nil {
			n, e := integer(args, "before_input", 0, 1, 4)
			if e != nil || q["recorded"] == nil || q["frame_id"] != nil {
				return nil, errors.New("Use before_input (1–4) with recorded=true and omit frame_id")
			}
			q["before"] = n
		}
		return s.Get(ctx, none, "/api/visual-case-replay", q)
	case "draft_visual_case":
		d := fields("description", "current")
		d["action"] = "draft"
		return s.Post(ctx, none, visualDefinitionPath, d)
	case "save_visual_case":
		d, err := visualCaseDefinition(args)
		if err != nil {
			return nil, err
		}
		return s.Post(ctx, none, visualDefinitionPath, d)
	}
	a, e := s.Select(ctx, str(args, "device"))
	if e != nil {
		return nil, e
	}
	if a.Serial == "" {
		return nil, errors.New("Graphical tests require an identified board")
	}
	if name == "list_visual_case_runs" {
		return s.Get(ctx, none, visualRunPath, Object{"serial": a.Serial, "before": str(args, "before")})
	}
	if str(args, "connection_id") == "" || a.Current(args) != nil {
		return nil, errors.New(staleConnection)
	}
	if name == "check_board_visual_agent" {
		return s.Post(ctx, a, "/api/device-agent/check", nil)
	}
	if name == "get_visual_login_account" {
		if (has(args, "initial_setup_boot_id") && args["initial_setup_boot_id"] == nil) || (has(args, "initial_user_run_id") && args["initial_user_run_id"] == nil) {
			return nil, errors.New("A setup selector must not be null")
		}
		return s.visualAccount(ctx, a, fields("initial_setup_boot_id", "initial_user_run_id"))
	}
	if name != "run_board_visual_test" && name != "start_visual_case_run" {
		d := fields("username", "allow_mcp")
		d["action"] = "save"
		d["password"] = ""
		switch name {
		case "remove_visual_login_account":
			d = Object{"action": "remove", "expected_username": str(args, "username")}
		case "save_visual_login_account":
			revision, ok := args["expected_revision"].(string)
			if !ok || revision != "" && !visualRevision.MatchString(revision) || str(args, "password") == "" {
				return nil, errors.New("Supply the new password and expected_revision from get_visual_login_account")
			}
			d["password"], d["expected_revision"] = args["password"], revision
		}
		result, err := s.Post(ctx, a, visualAccountPath, d)
		var f *Failure
		if err != nil && (!errors.As(err, &f) || !f.Rejected) {
			return nil, failure("visual-login-change-unconfirmed", "Read get_visual_login_account before making a new change")
		}
		return result, err
	}
	if name == "start_visual_case_run" {
		for _, key := range []string{"plan_task_id", "plan_step", "previous_run_id", "session_handoff", "session_handoff_confirmed", "handoff_uid", "initial_user_run_id", "initial_user_desktop_exit", "initial_user"} {
			if has(args, key) {
				return nil, errors.New("Session handoff is derived only by the plan runner")
			}
		}
		stage := str(args, "stage")
		initial := stage == "initial-user"
		if initial && !stationcases.InitialUserRequest(args, true) || !initial && has(args, "boot_id") {
			return nil, errors.New("For initial-user, confirm the current boot, account revision and USB setup without extra parameters")
		}
		team := stage == "team-desktop" || stage == "team-setup" || stage == "team-login" || stage == "team-login-desktop"
		group := stage == "login" || stage == "post-setup"
		bindAccount := initial || group && has(args, "login_account_revision") || stage == "team-login" || stage == "team-login-desktop" || stage == "login-desktop"
		if (team || bindAccount || args["preferred_app"] != nil || args["visual_sha256"] != nil) && !s.managesCases() {
			return nil, errOwner
		}
		if has(args, "case_code") && (!team || !stationcases.ValidCaseCode(str(args, "case_code"))) {
			return nil, errors.New("Use a valid case_code only for a team stage")
		}
		if team {
			if !stationcases.IsTeamVisualID(str(args, "case_id")) || !visualRevision.MatchString(str(args, "visual_sha256")) {
				return nil, errors.New("For a team stage, supply TX-<id> and visual_sha256 from get_team_test_case")
			}
		} else if args["visual_sha256"] != nil {
			return nil, errors.New("Only team stages accept visual_sha256")
		}
		if bindAccount && (!visualRevision.MatchString(str(args, "login_account_revision")) || !initial && !group && str(args, "case_id") == "") || !bindAccount && args["login_account_revision"] != nil {
			return nil, errors.New("For initial-user and sign-in runs supply login_account_revision from get_visual_login_account. A selected sign-in case also needs case_id")
		}
		desktop := stage == "desktop" || stage == "team-desktop" || stage == "login-desktop" || stage == "team-login-desktop"
		if args["preferred_app"] != nil && (!desktop || str(args, "case_id") == "" || strings.TrimSpace(str(args, "preferred_app")) == "") {
			return nil, errors.New("Supply preferred_app only for a selected desktop case")
		}
	}
	client, unlock, e := s.Write(a, args)
	if e != nil {
		return nil, e
	}
	defer unlock()
	if name == "run_board_visual_test" {
		if client.proof == nil {
			return nil, failure("lease-proof-unavailable", "Visual tests require the original board execution lease")
		}
		if args["request_id"] != nil && args["chat_id"] == nil {
			return nil, errors.New("Provide chat_id with request_id to track the visual test")
		}
		d := fields("message", "assertion", "include_screenshot", "initial_setup", "chat_id", "run_title", "request_id", "input_limits")
		d["desktop"] = textOr(args, "desktop", "observe")
		result, err := client.Post(ctx, a, visualBoardPath, d)
		var f *Failure
		if err != nil && (!errors.As(err, &f) || !f.Rejected) {
			return nil, failure("visual-result-unconfirmed", "Inspect the original board and desktop session before issuing another test. Use get_board_visual_test with the original chat_id and request_id if supplied.")
		}
		return result, err
	}
	d := fields("run_id", "revision", "stage", "camera_test_card", "preferred_app", "visual_sha256", "case_code", "login_account_revision", "desktop_transport")
	if d["stage"] == "initial-user" {
		if client.proof != nil {
			return nil, errors.New("Start initial-user without an existing lease")
		}
		d["boot_id"] = args["boot_id"]
	} else {
		d["case_id"] = args["case_id"]
		if d["camera_test_card"] == nil {
			d["camera_test_card"] = false
		}
	}
	var lease Object
	if client.proof != nil {
		lease = Object{"id": client.proof["id"], "generation": client.proof["generation"]}
	}
	matches := func(result Object) bool {
		if result["desktop_transport"] != d["desktop_transport"] {
			return false
		}
		if lease == nil && result["external_lease"] != nil || !reflect.DeepEqual(result["board"], Object{"key": a.Key, "serial": a.Serial, "connection_id": a.Connection}) || !reflect.DeepEqual(obj(result, "external_lease"), lease) {
			return false
		}
		for k, v := range d {
			// The service binds the account revision to the unique run ID,
			// but never returns the private revision in a run or replay.
			if k == "login_account_revision" {
				continue
			}
			if !reflect.DeepEqual(v, result[k]) {
				return false
			}
		}
		return true
	}
	result, err := client.Post(ctx, a, visualRunPath, d)
	if err == nil && matches(result) {
		return result, nil
	}
	var f *Failure
	if errors.As(err, &f) && f.Rejected {
		return nil, err
	}
	// An ambiguous submission is looked up once by its original ID. Never POST twice.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	result, err = s.Get(lookup, none, visualRunPath, fields("run_id"))
	if err == nil && matches(result) {
		return result, nil
	}
	return nil, failure("visual-run-unconfirmed", "Graphical run "+strings.TrimSpace(str(args, "run_id"))+" could not be confirmed. Inspect that run before submitting again.")
}
