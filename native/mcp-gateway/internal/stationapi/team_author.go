package stationapi

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationaccess"
)

const teamAuthorPath = "/api/team-test-cases"

var teamAuthorTools = map[string]string{
	"get_team_test_case_authoring": "",
	"create_team_test_case":        "create",
	"update_team_test_case":        "update",
	"submit_team_test_case_review": "submit_review",
	"self_review_team_test_case":   "self_review",
	"submit_team_test_case_script": "submit_script",
}

var (
	teamWriteID     = regexp.MustCompile("^[0-9a-f]{32}$")
	teamVerifyID    = regexp.MustCompile("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$")
	teamPrefix      = regexp.MustCompile("^[A-Za-z0-9_-]{1,95}$")
	teamGuideCommit = regexp.MustCompile("^[0-9a-f]{40}([0-9a-f]{24})?$")
)

// Each view has a distinct set of fields. In particular, a misplaced verify_id
// must never silently select the latest run instead of the requested one.
func teamAuthorQuery(args Object) (Object, error) {
	view := str(args, "view")
	q := Object{}
	switch view {
	case "options", "guide", "reviewers":
		if len(args) != 1 {
			return nil, errors.New("Use only view=" + view + " for this lookup. Omit case_code and all other fields.")
		}
	case "case", "script", "verification":
		if strings.TrimSpace(str(args, "case_code")) == "" {
			return nil, errors.New("Provide the TitanX case_code for this view")
		}
		q["case_code"] = args["case_code"]
		if view == "verification" && has(args, "verify_id") {
			if !teamVerifyID.MatchString(str(args, "verify_id")) {
				return nil, errors.New("Use the original lowercase verification UUID")
			}
			q["verify_id"] = args["verify_id"]
			if has(args, "request_id") {
				if !teamWriteID.MatchString(str(args, "request_id")) {
					return nil, errors.New("Use the original script submission request_id")
				}
				q["request_id"] = args["request_id"]
			}
		}
	case "devices":
		q = pick(args, "query", "page", "source")
		if has(q, "source") && q["source"] != "room" && q["source"] != "personal" {
			return nil, errors.New("Use personal for local slots or room for lab boards")
		}
		if _, err := integer(q, "page", 1, 1, 999999); err != nil {
			return nil, err
		}
		if query, ok := q["query"].(string); has(q, "query") && (!ok || utf8.RuneCountInString(query) > 200) {
			return nil, errors.New("Use a device query of at most 200 characters")
		}
	case "receipt":
		if !teamWriteID.MatchString(str(args, "request_id")) {
			return nil, errors.New("Supply the original 32-character lowercase hex request_id")
		}
		q["request_id"] = args["request_id"]
	default:
		return nil, errors.New("Unknown team case authoring view")
	}
	if len(args) != len(q)+1 {
		return nil, errors.New("Unexpected field for this team case authoring view")
	}
	q["view"], q["action"] = "authoring", view
	return q, nil
}

// The browser and TitanX count UTF-16 units. JSON Schema counts code points.
func authorTextFits(value string, limit int) bool {
	if !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
		return false
	}
	for _, r := range value {
		limit -= utf16.RuneLen(r)
		if limit < 0 {
			return false
		}
	}
	return true
}

// Keep the public schema flat for MCP clients. The station validates live
// labels, revisions, reviewers and devices before any platform write.
func teamAuthorBody(action string, args Object) (Object, error) {
	if !teamWriteID.MatchString(str(args, "request_id")) {
		return nil, errors.New("Use a fresh 32-character lowercase hex request_id")
	}
	var body Object
	switch action {
	case "create":
		body = pick(args, "code_prefix", "name", "level", "domain", "module", "submodule", "case_type", "priority", "prerequisite", "steps", "projects", "execution_mode")
		mode := str(body, "execution_mode")
		if !teamPrefix.MatchString(str(body, "code_prefix")) || mode != "script" && mode != "ai_visual" || len(list(body, "steps")) == 0 {
			return nil, errors.New("Supply a code_prefix, execution_mode and at least one step")
		}
		for _, key := range []string{"name", "level", "domain", "module", "submodule"} {
			if strings.TrimSpace(str(body, key)) == "" {
				return nil, errors.New("Provide a nonblank " + key)
			}
		}
		if mode == "ai_visual" && strings.TrimSpace(str(body, "prerequisite")) == "" {
			return nil, errors.New("Provide prerequisite for ai_visual cases")
		}
	case "update":
		body = pick(args, "case_code", "revision", "name", "prerequisite", "steps")
		if strings.TrimSpace(str(body, "case_code")) == "" || !revisionHash.MatchString(str(body, "revision")) || len(body) < 3 {
			return nil, errors.New("Use the exact case_code, current revision and at least one of name, prerequisite or steps")
		}
		for k, limit := range map[string]int{"name": 200, "prerequisite": 500} {
			if has(body, k) && (strings.TrimSpace(str(body, k)) == "" || !authorTextFits(str(body, k), limit)) {
				return nil, errors.New("Provide a valid " + k)
			}
		}
		if has(body, "steps") && len(list(body, "steps")) == 0 {
			return nil, errors.New("Supply all replacement steps and expected results")
		}
	case "submit_review":
		body = pick(args, "case_code", "revision", "review_name", "reviewers", "remark")
		if strings.TrimSpace(str(body, "case_code")) == "" || !revisionHash.MatchString(str(body, "revision")) ||
			strings.TrimSpace(str(body, "review_name")) == "" || len(list(body, "reviewers")) == 0 {
			return nil, errors.New("Provide case_code, the current revision, review_name and reviewers")
		}
	case "self_review":
		body = pick(args, "case_code", "revision", "decision", "comment")
		code, decision := str(body, "case_code"), str(body, "decision")
		if code == "" || strings.TrimSpace(code) != code || strings.ContainsAny(code, "\r\n") || !authorTextFits(code, 100) ||
			!revisionHash.MatchString(str(body, "revision")) || decision != "pass" && decision != "reject" {
			return nil, errors.New("Provide the exact case_code, current revision and an explicit pass or reject decision")
		}
		comment, ok := body["comment"].(string)
		if has(body, "comment") && (!ok || !authorTextFits(comment, 256)) || decision == "reject" && strings.TrimSpace(comment) == "" {
			return nil, errors.New("Use a comment of at most 256 UTF-16 units and explain a rejection")
		}
	case "submit_script":
		body = pick(args, "case_code", "script", "guide_commit", "target", "device_code", "board_sn")
		script, target := str(body, "script"), str(body, "target")
		device, serial := str(body, "device_code"), str(body, "board_sn")
		if strings.TrimSpace(str(body, "case_code")) == "" || !teamGuideCommit.MatchString(str(body, "guide_commit")) ||
			target != "board" && target != "pc" || strings.TrimSpace(device) == "" {
			return nil, errors.New("Provide case_code, the current guide_commit, target and a device_code or auto")
		}
		personal := strings.HasPrefix(device, "pc-") && strings.Contains(device, ":")
		if personal != has(body, "board_sn") || personal && (strings.TrimSpace(serial) == "" || utf8.RuneCountInString(serial) > 128) {
			return nil, errors.New("Include the original board_sn only for a personal slot")
		}
		if strings.TrimSpace(script) == "" || len(script) > 61440 || !utf8.ValidString(script) {
			return nil, errors.New("Supply a complete script of at most 61440 UTF-8 bytes")
		}
	default:
		return nil, errors.New("Unknown team case operation")
	}
	if len(args) != len(body)+1 {
		return nil, errors.New("Unexpected field for this team case operation")
	}
	body["action"], body["request_id"] = action, args["request_id"]
	return body, nil
}

func positiveReviewID(id string) bool {
	n, err := strconv.ParseInt(id, 10, 64)
	return err == nil && n > 0 && strconv.FormatInt(n, 10) == id
}

func selfReviewReceipt(reply, args Object) bool {
	decision, revision := str(reply, "decision"), str(reply, "revision")
	if !revisionHash.MatchString(revision) || has(args, "revision") && args["revision"] != revision ||
		has(args, "decision") && args["decision"] != decision {
		return false
	}
	// TitanX IDs above the browser's safe integer range use decimal strings.
	caseID, numeric := number64(reply, "case_id")
	validCaseID := numeric && caseID > 0 && caseID <= 1<<53-1 || positiveReviewID(str(reply, "case_id"))
	_, hasDraftFlag := reply["reviewed_draft"].(bool)
	status, validStatus := number64(reply, "review_status")
	return validCaseID && positiveReviewID(str(reply, "review_id")) &&
		strings.TrimSpace(str(reply, "review_url")) != "" && hasDraftFlag && validStatus &&
		(decision == "pass" && status == 2 || decision == "reject" && status == 3)
}

func teamAuthorReceipt(reply Object, action string, args Object) bool {
	actual := str(reply, "action")
	if reply["request_id"] != str(args, "request_id") || action != "" && action != actual {
		return false
	}
	if code := str(args, "case_code"); code != "" && has(reply, "case_code") && reply["case_code"] != code {
		return false
	}
	switch actual {
	case "create", "update", "submit_review", "self_review", "submit_script":
		switch str(reply, "state") {
		case "accepted":
			if strings.TrimSpace(str(reply, "case_code")) == "" {
				return false
			}
			switch actual {
			case "update":
				id, ok := number64(reply, "case_id")
				return ok && id > 0 && id <= 1<<53-1 || positiveReviewID(str(reply, "case_id"))
			case "submit_review":
				return str(reply, "review_id") != ""
			case "self_review":
				return selfReviewReceipt(reply, args)
			case "submit_script":
				return teamVerifyID.MatchString(str(reply, "verify_id"))
			}
			return true
		case "rejected", "pending", "unknown":
			return true
		}
	}
	return false
}

func (s *Session) teamAuthor(ctx context.Context, a Attachment, action string, args Object) (Object, error) {
	authorized := s.managesCases() || s.actor == stationaccess.CaseMCP && (action == "create" || action == "" && stationaccess.CaseView(str(args, "view")))
	debug := s.actor == stationaccess.CaseDebugMCP
	if debug {
		authorized = action == "create" || action == "update" || action == "submit_script" || action == "" && stationaccess.CaseDebugView(str(args, "view"))
	}
	if !authorized || s.proof != nil || a.Key != "" || a.Connection != "" || a.Serial != "" {
		return nil, errOwner
	}
	request := str(args, "request_id")
	// Delegation references are separate from platform arguments. They
	// cannot alter an owner operation or turn a read into a different view.
	extra := Object{}
	if debug {
		if action == "update" || action == "submit_script" || action == "" && args["view"] == "script" {
			if has(args, "creation_request_id") {
				if !teamWriteID.MatchString(str(args, "creation_request_id")) {
					return nil, errors.New("Supply the original creation_request_id")
				}
				extra["creation_request_id"] = args["creation_request_id"]
			}
		}
		if action == "" && args["view"] == "verification" {
			if !teamWriteID.MatchString(request) || !teamVerifyID.MatchString(str(args, "verify_id")) {
				return nil, errors.New("Use the original script request_id and verify_id")
			}
		}
		if action == "submit_script" && str(args, "board_sn") == "" || action == "" && args["view"] == "devices" && has(args, "source") && args["source"] != "personal" {
			return nil, errors.New("This grant can verify only on its personal board")
		}
		args = maps.Clone(args)
		for field := range extra {
			delete(args, field)
		}
	}
	if action == "" {
		q, err := teamAuthorQuery(args)
		if err != nil {
			return nil, err
		}
		maps.Copy(q, extra)
		out, err := s.Get(ctx, Attachment{}, teamAuthorPath, q)
		// Compact pages are projected by this MCP adapter. Advertise them
		// only to a case manager using a paired, capability-aware collector.
		if err == nil && q["action"] == "devices" && out != nil {
			_, paired := out["debian_release_template"].(bool)
			out["team_round_status_only"] = paired && s.managesCases()
			out["debian_release_image"] = s.managesCases() && out["debian_release_template"] == true && out["debian_release_image"] == true
			out["debian_release_after_flash"] = s.managesCases() && out["debian_release_template"] == true && out["debian_release_after_flash"] == true
			out["desktop_checks_supported"] = s.managesCases() && out["debian_release_template"] == true && out["desktop_checks_supported"] == true
			out["plan_team_batch"] = paired && s.managesCases() && out["plan_team_batch"] == true
			out["debian_release_batch"] = out["plan_team_batch"] == true && out["debian_release_template"] == true && out["debian_release_batch"] == true
			out["debian_release_layers"] = out["debian_release_batch"] == true && out["debian_release_layers"] == true
			out["debian_release_full"] = out["debian_release_layers"] == true && out["debian_release_full"] == true
			for _, suite := range []string{"setup", "login", "desktop", "pinyin"} {
				k := "debian_release_k1_" + suite
				out[k] = s.managesCases() && out["debian_release_template"] == true && out[k] == true
			}
			out["plan_temporary_upload"] = s.managesCases() && out["plan_temporary_upload"] == true
		}
		if err == nil && q["action"] == "receipt" && !teamAuthorReceipt(out, "", args) {
			return nil, errors.New("The station did not return the requested team case receipt")
		}
		return out, err
	}
	body, err := teamAuthorBody(action, args)
	if err != nil {
		return nil, err
	}
	maps.Copy(body, extra)
	out, err := s.Post(ctx, Attachment{}, teamAuthorPath, body)
	if err == nil && teamAuthorReceipt(out, action, args) {
		return out, nil
	}
	var f *Failure
	if err != nil && (!errors.As(err, &f) || f.Rejected || !f.Attempted) {
		// In particular, a 409 may be a request ID reused with different
		// arguments. Its previous receipt cannot confirm the new operation.
		return nil, err
	}
	// Reconcile an ambiguous submission once. This never repeats the POST.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	out, err = s.Get(lookup, Attachment{}, teamAuthorPath, Object{"view": "authoring", "action": "receipt", "request_id": request})
	if err == nil && teamAuthorReceipt(out, action, args) {
		return out, nil
	}
	return Object{"action": action, "request_id": request, "state": "unknown",
		"message": "Use get_team_test_case_authoring with view=receipt and this request_id. Do not resubmit."}, nil
}
