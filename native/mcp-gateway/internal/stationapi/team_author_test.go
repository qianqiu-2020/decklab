package stationapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

var authorRequest = strings.Repeat("a", 32)

const verifyID = "00000000-0000-0000-0000-000000000001"

func authorCreation() Object {
	return Object{"request_id": authorRequest, "code_prefix": "GUI-1", "name": "Menu",
		"level": "Basic", "domain": "Desktop", "module": "Shell", "submodule": "Menu",
		"case_type": "Functional", "priority": "High", "prerequisite": "Desktop open",
		"steps":    []any{Object{"command": "Open menu", "expected": "Menu appears"}},
		"projects": []any{"demo"}, "execution_mode": "ai_visual"}
}

func authorReview() Object {
	return Object{"request_id": authorRequest, "case_code": "GUI-1_0001", "revision": strings.Repeat("b", 64),
		"review_name": "Menu case", "reviewers": []any{"reviewer"}, "remark": "Please review"}
}

func authorSelfReview() Object {
	return Object{"request_id": authorRequest, "case_code": "GUI-1_0001", "revision": strings.Repeat("b", 64), "decision": "pass"}
}

func selfReviewReply(args Object) Object {
	status := 2
	if args["decision"] == "reject" {
		status = 3
	}
	return Object{"action": "self_review", "state": "accepted", "request_id": args["request_id"],
		"case_id": 45, "case_code": args["case_code"], "review_id": "96", "reviewed_draft": true,
		"review_url": "https://example.test/case/casereview/review/96?caseCode=GUI-1_0001",
		"revision":   args["revision"], "decision": args["decision"], "review_status": status}
}

func authorScript() Object {
	return Object{"request_id": authorRequest, "case_code": "GUI-1_0002", "script": "#!/bin/sh\necho '##CASE_RESULT## PASS'\n",
		"guide_commit": strings.Repeat("c", 40), "target": "board", "device_code": "auto"}
}

func TestTeamAuthorMCPRead(t *testing.T) {
	for _, args := range []Object{
		{"view": "options"}, {"view": "reviewers"}, {"view": "guide"},
		{"view": "case", "case_code": "P-1"}, {"view": "script", "case_code": "P-2"},
		{"view": "devices"}, {"view": "devices", "query": "板卡 + &filter=1", "page": json.Number("2")},
		{"view": "devices", "source": "room"}, {"view": "devices", "source": "personal", "query": "pc-demo:2"},
		{"view": "verification", "case_code": "P-1"}, {"view": "verification", "case_code": "P-1", "verify_id": verifyID},
		{"view": "verification", "case_code": "P-1", "verify_id": verifyID, "request_id": authorRequest},
		{"view": "receipt", "request_id": authorRequest},
	} {
		t.Run(str(args, "view"), func(t *testing.T) {
			want := url.Values{"view": {"authoring"}, "action": {str(args, "view")}}
			for k, v := range args {
				if k != "view" {
					want.Set(k, fmt.Sprint(v))
				}
			}
			calls := 0
			server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.Method != "GET" || r.URL.Path != teamAuthorPath || !reflect.DeepEqual(r.URL.Query(), want) {
					t.Error("wrong authoring query", r.Method, r.URL)
				}
				json.NewEncoder(w).Encode(Object{"action": "submit_review", "state": "pending", "request_id": authorRequest})
			}))
			out, err := server.Session("Bearer sample", "web", "").Case(t.Context(), Attachment{}, "get_team_test_case_authoring", args)
			if err != nil || out["state"] != "pending" || calls != 1 {
				t.Fatal("unexpected read", err, calls)
			}
		})
	}
}

func TestTeamAuthorMCPWrite(t *testing.T) {
	script := authorScript()
	script["target"], script["device_code"], script["guide_commit"] = "pc", "lab-01", strings.Repeat("b", 64)
	// Exercise JSON escaping at the exact script limit without running it.
	start := "#!/bin/sh\n# @case.target pc\n#"
	end := "\necho '##CASE_RESULT## PASS'\n"
	script["script"] = start + strings.Repeat("<", 61440-len(start)-len(end)) + end
	personal := maps.Clone(script)
	personal["device_code"], personal["board_sn"] = "pc-demo:2", "SAMPLE"
	reject := authorSelfReview()
	reject["decision"], reject["comment"] = "reject", strings.Repeat("𠮷", 128)
	for _, tc := range []struct {
		name, action string
		args         Object
	}{
		{"create_team_test_case", "create", authorCreation()},
		{"submit_team_test_case_review", "submit_review", authorReview()},
		{"self_review_team_test_case", "self_review", authorSelfReview()},
		{"self_review_team_test_case", "self_review", reject},
		{"submit_team_test_case_script", "submit_script", authorScript()},
		{"submit_team_test_case_script", "submit_script", script},
		{"submit_team_test_case_script", "submit_script", personal},
	} {
		t.Run(tc.action, func(t *testing.T) {
			want := maps.Clone(tc.args)
			want["actor"], want["action"] = "web", tc.action
			code := textOr(tc.args, "case_code", "GUI-1_0001")
			calls := 0
			server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var body Object
				if r.Method != "POST" || r.URL.Path != teamAuthorPath || r.URL.RawQuery != "" || json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, want) {
					t.Error("wrong team authoring submission")
				}
				reply := Object{"action": tc.action, "state": "accepted", "request_id": authorRequest, "case_code": code}
				switch tc.action {
				case "submit_review":
					reply["review_id"] = "32"
				case "self_review":
					reply = selfReviewReply(tc.args)
				case "submit_script":
					reply["verify_id"] = "00000000-0000-0000-0000-000000000001"
				}
				json.NewEncoder(w).Encode(reply)
			}))
			out, err := server.Session("Bearer sample", "web", "").Case(t.Context(), Attachment{}, tc.name, tc.args)
			if err != nil || calls != 1 || out["case_code"] != code || out["state"] != "accepted" || has(tc.args, "action") {
				t.Fatal("invalid write", err, calls)
			}
		})
	}
}

func TestTeamAuthorMCPReceipt(t *testing.T) {
	for _, tc := range []struct {
		mode          string
		status, reads int
		state         string
	}{
		{"conflict", 409, 0, ""}, {"forbidden", 403, 0, ""}, {"timeout", 408, 1, "accepted"},
		{"transport", 0, 1, "accepted"}, {"malformed", 200, 1, "pending"}, {"wrong post", 200, 1, "accepted"},
		{"missing", 503, 1, "unknown"}, {"wrong request", 502, 1, "unknown"}, {"wrong action", 503, 1, "unknown"},
		{"invalid state", 500, 1, "unknown"}, {"recovered rejection", 503, 1, "rejected"},
		{"missing code", 200, 1, "unknown"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			posts, reads := 0, 0
			server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != teamAuthorPath {
					t.Error("unrelated endpoint", r.URL)
				}
				out := Object{"request_id": authorRequest, "action": "create", "state": "accepted", "case_code": "GUI-1_0001"}
				if tc.mode == "missing code" {
					delete(out, "case_code")
				}
				if r.Method == "POST" {
					posts++
					if tc.mode == "transport" {
						return
					}
					w.WriteHeader(tc.status)
					if tc.mode == "malformed" {
						io.WriteString(w, "{}")
						return
					}
					out["request_id"] = strings.Repeat("b", 32)
					json.NewEncoder(w).Encode(out)
					return
				}
				reads++
				q := r.URL.Query()
				if r.Method != "GET" || len(q) != 3 || q.Get("view") != "authoring" || q.Get("action") != "receipt" || q.Get("request_id") != authorRequest {
					t.Error("incorrect reconciliation request", r.URL)
				}
				switch tc.mode {
				case "missing":
					w.WriteHeader(404)
					return
				case "malformed":
					out["state"] = "pending"
				case "wrong request":
					out["request_id"] = strings.Repeat("b", 32)
				case "wrong action":
					out["action"] = "submit_script"
				case "invalid state":
					out["state"] = "done"
				case "recovered rejection":
					out["state"] = "rejected"
				}
				json.NewEncoder(w).Encode(out)
			}))
			out, err := server.Session("Bearer sample", "web", "").Case(t.Context(), Attachment{}, "create_team_test_case", authorCreation())
			if posts != 1 || reads != tc.reads {
				t.Fatal("unexpected post or lookup count", posts, reads)
			}
			if tc.state == "" {
				var f *Failure
				if !errors.As(err, &f) || !f.Rejected || f.Status != tc.status || out != nil {
					t.Fatal("lost rejection", err)
				}
				return
			}
			if err != nil || out["state"] != tc.state || out["request_id"] != authorRequest || out["action"] != "create" ||
				tc.state == "unknown" && !strings.Contains(str(out, "message"), "view=receipt") {
				t.Fatal("unexpected receipt", out, err)
			}
		})
	}
}

func TestTeamAuthorMCPWrongReceipt(t *testing.T) {
	calls := 0
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		json.NewEncoder(w).Encode(Object{"request_id": authorRequest, "action": "submit_script", "case_code": "OTHER-1", "state": "accepted"})
	}))
	s := server.Session("Bearer sample", "web", "")
	out, err := s.Case(t.Context(), Attachment{}, "submit_team_test_case_script", authorScript())
	if err != nil || calls != 2 || out["state"] != "unknown" {
		t.Fatal("accepted a different script case", err)
	}
	out, err = s.Case(t.Context(), Attachment{}, "get_team_test_case_authoring", Object{"view": "receipt", "request_id": strings.Repeat("f", 32)})
	if err == nil || calls != 3 || out != nil {
		t.Fatal("accepted a different request")
	}
}

func TestTeamAuthorMCPSelfReviewReceipt(t *testing.T) {
	args := authorSelfReview()
	for _, tc := range []struct {
		name   string
		change Object
		want   string
	}{
		{"original", Object{"case_id": "9007199254740993", "reviewed_draft": false}, "accepted"},
		{"different decision", Object{"decision": "reject", "review_status": 3}, "unknown"},
		{"different version", Object{"revision": strings.Repeat("c", 64)}, "unknown"},
		{"different case", Object{"case_code": "GUI-1_0002"}, "unknown"},
		{"different operation", Object{"action": "submit_review"}, "unknown"},
		{"formal review", Object{"review_status": 1}, "unknown"},
		{"wrong status", Object{"review_status": 3}, "unknown"},
		{"text status", Object{"review_status": "2"}, "unknown"},
		{"invalid id", Object{"review_id": "0"}, "unknown"},
		{"number id", Object{"review_id": 96}, "unknown"},
		{"invalid case", Object{"case_id": -1}, "unknown"},
		{"unsafe numeric case", Object{"case_id": json.Number("9007199254740993")}, "unknown"},
		{"missing review link", Object{"review_url": ""}, "unknown"},
		{"missing version target", Object{"reviewed_draft": nil}, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			posts, reads := 0, 0
			server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "POST" {
					posts++
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				reads++
				if r.Method != "GET" || r.URL.Query().Get("action") != "receipt" || r.URL.Query().Get("request_id") != authorRequest {
					t.Error("expected only the original receipt lookup")
				}
				reply := selfReviewReply(args)
				maps.Copy(reply, tc.change)
				json.NewEncoder(w).Encode(reply)
			}))
			out, err := server.Session("Bearer sample", "web", "").Case(t.Context(), Attachment{}, "self_review_team_test_case", args)
			if err != nil || posts != 1 || reads != 1 || out["state"] != tc.want || out["request_id"] != authorRequest {
				t.Fatalf("unexpected recovery: %v %v, %d POSTs and %d lookups", out, err, posts, reads)
			}
		})
	}
}

func TestTeamAuthorMCPSelfReviewLookup(t *testing.T) {
	args := authorSelfReview()
	args["decision"] = "reject"
	reply := selfReviewReply(args)
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Query().Get("request_id") != authorRequest {
			t.Error("lookup must only read the original request")
		}
		json.NewEncoder(w).Encode(reply)
	}))
	owner := server.Session("Bearer sample", "web", "")
	query := Object{"view": "receipt", "request_id": authorRequest}
	out, err := owner.Case(t.Context(), Attachment{}, "get_team_test_case_authoring", query)
	if err != nil || out["state"] != "accepted" || out["decision"] != "reject" {
		t.Fatal("lost rejection decision", out, err)
	}
	reply["review_status"] = 2
	if _, err := owner.Case(t.Context(), Attachment{}, "get_team_test_case_authoring", query); err == nil {
		t.Fatal("accepted inconsistent stored decision")
	}
}

func TestTeamAuthorMCPOwnerAndPreflight(t *testing.T) {
	server := InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("unauthorized or invalid request reached Web", r.URL)
		w.WriteHeader(http.StatusForbidden)
	}))
	owner := server.Session("Bearer sample", "web", "")
	agent := server.Session("Bearer sample", "decklab-mcp", "")
	leased := server.Session("Bearer sample", "web", "")
	leased.proof = Object{"id": "board-lease"}
	for name, args := range map[string]Object{
		"get_team_test_case_authoring": {"view": "guide"}, "create_team_test_case": authorCreation(),
		"submit_team_test_case_review": authorReview(), "submit_team_test_case_script": authorScript(),
		"self_review_team_test_case": authorSelfReview(),
	} {
		if !CaseTool(name) {
			t.Fatal("missing tool", name)
		}
		for _, s := range []*Session{agent, leased} {
			if _, err := s.Case(t.Context(), Attachment{}, name, args); !errors.Is(err, errOwner) {
				t.Fatal("unscoped authoring", name, err)
			}
		}
		if _, err := owner.Case(t.Context(), Attachment{Key: "demo"}, name, args); !errors.Is(err, errOwner) {
			t.Fatal("board scope accepted", name, err)
		}
		bad := maps.Clone(args)
		bad["action"] = "create"
		if _, err := owner.Case(t.Context(), Attachment{}, name, bad); err == nil {
			t.Fatal("caller controlled action", name)
		}
		if name != "get_team_test_case_authoring" {
			bad = maps.Clone(args)
			bad["request_id"] = strings.Repeat("A", 32)
			if _, err := owner.Case(t.Context(), Attachment{}, name, bad); err == nil {
				t.Fatal("invalid request ID", name)
			}
		}
	}
	for _, args := range []Object{
		{"view": "unknown"}, {"view": "receipt"}, {"view": "case"}, {"view": "script"},
		{"view": "verification"}, {"view": "verification", "case_code": "P-1", "verify_id": "invalid"},
		{"view": "verification", "case_code": "P-1", "request_id": authorRequest},
		{"view": "verification", "case_code": "P-1", "verify_id": verifyID, "request_id": "invalid"},
		{"view": "guide", "query": "sample"}, {"view": "devices", "page": json.Number("0")},
		{"view": "guide", "source": "personal"}, {"view": "devices", "source": "other"},
		{"view": "devices", "query": strings.Repeat("x", 201)}, {"view": "case", "case_code": "P-1", "verify_id": "unused"},
	} {
		if _, err := owner.Case(t.Context(), Attachment{}, "get_team_test_case_authoring", args); err == nil {
			t.Fatal("accepted invalid query", args["view"])
		}
	}
	for _, tc := range []struct {
		name  string
		args  Object
		key   string
		value any
	}{
		{"create_team_test_case", authorCreation(), "prerequisite", " "},
		{"create_team_test_case", authorCreation(), "code_prefix", "not valid"},
		{"create_team_test_case", authorCreation(), "steps", []any{}},
		{"submit_team_test_case_review", authorReview(), "revision", "stale"},
		{"submit_team_test_case_review", authorReview(), "reviewers", []any{}},
		{"self_review_team_test_case", authorSelfReview(), "case_code", " "},
		{"self_review_team_test_case", authorSelfReview(), "revision", "other"},
		{"self_review_team_test_case", authorSelfReview(), "decision", "approve"},
		{"self_review_team_test_case", authorSelfReview(), "decision", "reject"},
		{"self_review_team_test_case", authorSelfReview(), "reviewers", []any{"sample"}},
		{"self_review_team_test_case", authorSelfReview(), "comment", nil},
		{"self_review_team_test_case", authorSelfReview(), "comment", "text\x00"},
		{"self_review_team_test_case", authorSelfReview(), "comment", strings.Repeat("𠮷", 128) + "1"},
		{"submit_team_test_case_script", authorScript(), "device_code", ""},
		{"submit_team_test_case_script", authorScript(), "device_code", "pc-demo:2"},
		{"submit_team_test_case_script", authorScript(), "board_sn", "SAMPLE"},
		{"submit_team_test_case_script", authorScript(), "guide_commit", strings.Repeat("a", 41)},
		{"submit_team_test_case_script", authorScript(), "script", strings.Repeat("字", 20480) + "\n"},
	} {
		tc.args[tc.key] = tc.value
		if _, err := owner.Case(t.Context(), Attachment{}, tc.name, tc.args); err == nil {
			t.Fatal("accepted invalid", tc.key)
		}
	}
	decision := authorSelfReview()
	delete(decision, "decision")
	if _, err := owner.Case(t.Context(), Attachment{}, "self_review_team_test_case", decision); err == nil {
		t.Fatal("implicit decision")
	}
	decision["decision"], decision["comment"] = "reject", " \t\n"
	if _, err := owner.Case(t.Context(), Attachment{}, "self_review_team_test_case", decision); err == nil {
		t.Fatal("no reason for rejection")
	}
	if _, err := owner.Post(t.Context(), Attachment{}, "/api/board-test-cases", Object{"data": strings.Repeat("a", 65536)}); err == nil {
		t.Fatal("unrelated request limit changed")
	}
}

// A new gateway cannot assume that an older collector implements pages.
// A missing release index does not disable paging on a paired installation.
func TestTeamAuthorDevicesRoundCapability(t *testing.T) {
	for _, marker := range []any{nil, false, true, "true"} {
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("action") != "devices" || r.Method != "GET" {
				t.Fatal(r.Method, r.URL)
			}
			reply := Object{"devices": []Object{}}
			if marker != nil {
				reply["debian_release_template"] = marker
				reply["debian_release_image"] = marker
				reply["debian_release_after_flash"] = marker
				reply["plan_temporary_upload"] = marker
				reply["plan_team_batch"] = marker
				reply["debian_release_batch"] = marker
				reply["debian_release_layers"] = marker
				reply["debian_release_full"] = marker
				for _, suite := range []string{"setup", "login", "desktop", "pinyin"} {
					reply["debian_release_k1_"+suite] = marker
				}
			}
			json.NewEncoder(w).Encode(reply)
		})
		s := PlanSession(handler, false, "")
		out, err := s.Case(t.Context(), Attachment{}, "get_team_test_case_authoring", Object{"view": "devices", "source": "personal"})
		if err != nil || out["team_round_status_only"] != (marker == true || marker == false) || out["debian_release_template"] != marker || out["plan_temporary_upload"] != (marker == true) ||
			out["plan_team_batch"] != (marker == true) || out["debian_release_batch"] != (marker == true) || out["debian_release_layers"] != (marker == true) ||
			out["debian_release_full"] != (marker == true) || out["debian_release_image"] != (marker == true) || out["debian_release_after_flash"] != (marker == true) ||
			out["debian_release_k1_setup"] != (marker == true) || out["debian_release_k1_login"] != (marker == true) ||
			out["debian_release_k1_desktop"] != (marker == true) || out["debian_release_k1_pinyin"] != (marker == true) {
			t.Fatalf("marker %v gave %v, err %v", marker, out, err)
		}
	}
}
