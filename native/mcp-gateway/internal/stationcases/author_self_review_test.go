package stationcases

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

var reviewServerRevision = strings.Repeat("a", 64)

func reviewableCase(status int, draft bool) object {
	out := definitionDetail(status, draft)
	out["selfReview"] = object{"status": "available", "revision": reviewServerRevision}
	return out
}

func selfReviewRequest(t *testing.T, a *Authoring, p *Platform, w Workbench) object {
	t.Helper()
	snapshot, err := a.Read(t.Context(), p, w, url.Values{"action": {"case"}, "case_code": {definitionCode}})
	if err != nil || snapshot["self_review"].(object)["available"] != true ||
		!definitionRevision.MatchString(str(snapshot["revision"])) || strings.Contains(fmt.Sprint(snapshot), reviewServerRevision) {
		t.Fatalf("missing case or exposed private version: %v %v", snapshot, err)
	}
	return object{"action": "self_review", "case_code": definitionCode, "revision": snapshot["revision"],
		"decision": "pass", "request_id": strings.Repeat("b", 32)}
}

func TestAuthorSelfReviewReceipt(t *testing.T) {
	for _, tc := range []struct {
		decision string
		status   int64
		draft    bool
		comment  string
	}{
		{"pass", 2, false, ""},
		{"pass", 2, true, "内容已核对"},
		{"reject", 3, true, strings.Repeat("𠀋", 128)},
	} {
		t.Run(fmt.Sprintf("%s/draft-%t", tc.decision, tc.draft), func(t *testing.T) {
			var reads, writes atomic.Int32
			const caseID, reviewID = "9007199254740995", "9007199254740993"
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "getCase":
					reads.Add(1)
					out := reviewableCase(0, false)
					if tc.draft {
						out = reviewableCase(2, true)
						out["pendingDraft"].(object)["caseId"] = json.Number(caseID)
					}
					out["caseInfo"].(object)["caseId"] = json.Number(caseID)
					return out
				case "selfReviewCase":
					writes.Add(1)
					want := object{"caseCode": definitionCode, "decision": tc.decision, "revision": reviewServerRevision}
					if tc.comment != "" {
						want["comment"] = tc.comment
					}
					if !reflect.DeepEqual(args, want) {
						t.Errorf("wrong self-review payload: %v", args)
					}
					return object{"caseCode": definitionCode, "caseId": json.Number(caseID), "decision": tc.decision,
						"reviewedDraft": tc.draft, "reviewStatus": tc.status, "reviewId": json.Number(reviewID), "revision": reviewServerRevision}
				}
				t.Error("unexpected tool", name)
				return nil
			})
			var a, reopened Authoring
			w := LocalPaths(t.TempDir())
			d := selfReviewRequest(t, &a, p, w)
			d["decision"], d["comment"] = tc.decision, tc.comment
			id := str(d["request_id"])
			receipt, err := a.Submit(t.Context(), p, w, d, func(object) { t.Error("unexpected script authorization") })
			if err != nil || receipt["state"] != "accepted" || receipt["case_code"] != definitionCode || receipt["case_id"] != caseID ||
				receipt["decision"] != tc.decision || number(receipt["review_status"]) != tc.status ||
				receipt["revision"] != d["revision"] || receipt["reviewed_draft"] != tc.draft || receipt["review_id"] != reviewID ||
				receipt["review_url"] != p.origin+"/case/casereview/review/"+reviewID+"?caseCode="+definitionCode {
				t.Fatalf("wrong self-review receipt: %v %v", receipt, err)
			}
			if other, err := reopened.Read(t.Context(), p, w, url.Values{"action": {"receipt"}, "request_id": {id}}); err != nil || !reflect.DeepEqual(receipt, other) {
				t.Fatal("receipt lost after restart", other, err)
			}
			if other, err := reopened.Submit(t.Context(), p, w, d, nil); err != nil || !reflect.DeepEqual(receipt, other) {
				t.Fatal("duplicate request not reconciled", other, err)
			}
			d["comment"] = "different"
			if _, err := reopened.Submit(t.Context(), p, w, d, nil); !errors.Is(err, authorConflict) {
				t.Fatal("accepted a different comment for the same request", err)
			}
			if reads.Load() != 2 || writes.Load() != 1 {
				t.Fatalf("unexpected reads or writes: %d %d", reads.Load(), writes.Load())
			}
			raw, err := os.ReadFile(authorPath(w.Base, id))
			if err != nil || strings.Contains(string(raw), reviewServerRevision) || strings.Contains(string(raw), "comment") ||
				tc.comment != "" && strings.Contains(string(raw), tc.comment) {
				t.Error("receipt leaked comment or upstream version")
			}
		})
	}
}

func TestAuthorSelfReviewInput(t *testing.T) {
	var a Authoring
	p := personalFixture(t, func(name string, _ object) any { t.Errorf("invalid input reached %s", name); return nil })
	w := LocalPaths(t.TempDir())
	for i, patch := range []object{
		{"decision": nil}, {"decision": "approve"}, {"decision": 2}, {"decision": "reject"}, {"decision": "reject", "comment": " \n\t "},
		{"comment": nil}, {"comment": 1}, {"comment": "a\x00b"}, {"comment": strings.Repeat("𠀋", 128) + "a"},
		{"case_code": ""}, {"revision": strings.Repeat("A", 64)}, {"reviewers": []any{"example"}}, {"review_status": 2},
	} {
		d := object{"action": "self_review", "case_code": definitionCode, "revision": strings.Repeat("c", 64), "decision": "pass", "request_id": fmt.Sprintf("%032x", i)}
		maps.Copy(d, patch)
		_, err := a.Submit(t.Context(), p, w, d, nil)
		assertDefinitionFailure(t, err, 400)
	}
}

func TestAuthorSelfReviewEligibility(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		feature any
		want    int
		reason  string
	}{
		{"legacy", 0, nil, 409, "尚未开放"},
		{"wrong type", 0, "yes", 409, "暂时无法确认"},
		{"unrecognized", 0, object{"status": "other"}, 409, "暂时无法确认"},
		{"bad version", 0, object{"status": "available", "revision": "bad"}, 409, "暂时无法确认"},
		{"denied", 0, object{"status": "permission_denied"}, 403, "权限"},
		{"other owner", 0, object{"status": "not_owner"}, 403, "本人负责"},
		{"formal", 1, object{"status": "available", "revision": reviewServerRevision}, 409, "指定评审人"},
		{"passed", 2, object{"status": "available", "revision": reviewServerRevision}, 409, "没有新草稿"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := personalFixture(t, func(name string, _ object) any {
				if name != "getCase" {
					t.Errorf("unexpected %s", name)
				}
				out := definitionDetail(tc.status, false)
				if tc.feature != nil {
					out["selfReview"] = tc.feature
				}
				return out
			})
			snapshot, err := p.authorDefinition(t.Context(), "case", object{"case_code": definitionCode})
			if err != nil {
				t.Fatal("read blocked", err)
			}
			gate := snapshot["self_review"].(object)
			if gate["available"] != false || !strings.Contains(str(gate["reason"]), tc.reason) {
				t.Fatal("unclear self-review reason", gate)
			}
			_, err = p.authorDefinition(t.Context(), "self_review", object{"case_code": definitionCode, "revision": snapshot["revision"], "decision": "pass"})
			assertDefinitionFailure(t, err, tc.want)
		})
	}
}

func TestAuthorSelfReviewPreflight(t *testing.T) {
	for _, scenario := range []string{"revision", "permission", "formal", "draft", "labels", "missing draft", "offline"} {
		t.Run(scenario, func(t *testing.T) {
			var reads atomic.Int32
			p := personalFixture(t, func(name string, _ object) any {
				if name != "getCase" {
					t.Errorf("unexpected %s", name)
				}
				out := reviewableCase(2, true)
				if reads.Add(1) > 1 {
					switch scenario {
					case "revision":
						out["selfReview"].(object)["revision"] = strings.Repeat("d", 64)
					case "permission":
						out["selfReview"] = object{"status": "not_owner"}
					case "formal":
						out["caseInfo"].(object)["reviewStatus"] = 1
					case "draft":
						out["pendingDraft"].(object)["caseName"] = "changed"
					case "labels":
						out["caseLabels"].(object)["priorityLevel"] = "B"
					case "missing draft":
						delete(out, "pendingDraft")
					case "offline":
						return "drop"
					}
				}
				return out
			})
			var a Authoring
			w := LocalPaths(t.TempDir())
			d := selfReviewRequest(t, &a, p, w)
			receipt, err := a.Submit(t.Context(), p, w, d, nil)
			want := 409
			if scenario == "permission" {
				want = 403
			}
			assertDefinitionFailure(t, err, want)
			if receipt["state"] != "rejected" || reads.Load() != 2 {
				t.Fatal("bad preflight", receipt)
			}
		})
	}
}

func TestAuthorSelfReviewAmbiguousAndRejected(t *testing.T) {
	echo := object{"caseCode": definitionCode, "revision": reviewServerRevision, "decision": "pass"}
	response := func(patch object, denied bool) object {
		row := maps.Clone(echo)
		if !denied {
			row["caseId"], row["reviewId"], row["reviewStatus"], row["reviewedDraft"] = 42, 7, 2, false
		}
		maps.Copy(row, patch)
		return row
	}
	replies := map[string]any{
		"lost": "drop", "tool error": "hidden", "missing receipt": echo,
		"wrong case":            response(object{"caseCode": "OTHER"}, false),
		"wrong id":              response(object{"caseId": 43}, false),
		"wrong version":         response(object{"revision": strings.Repeat("e", 64)}, false),
		"wrong verdict":         response(object{"decision": "reject"}, false),
		"wrong status":          response(object{"reviewStatus": 3}, false),
		"invalid review id":     response(object{"reviewId": 0}, false),
		"wrong draft":           response(object{"reviewedDraft": true}, false),
		"no draft evidence":     response(object{"reviewedDraft": nil}, false),
		"conflicting rejection": response(object{"rejection": "stale_revision"}, false),
		"conflicting status":    response(object{"success": false}, false),
		"reported error":        response(object{"error": "failed"}, false),
		"rejection with id":     response(object{"rejection": "unavailable", "reviewId": 7}, true),
		"other request":         response(object{"rejection": "not_owner", "decision": "reject"}, true),
		"other revision":        response(object{"rejection": "not_owner", "revision": ""}, true),
		"other case":            response(object{"rejection": "not_owner", "caseCode": "OTHER"}, true),
		"unknown refusal":       response(object{"rejection": "private-field"}, true),
	}
	for _, reason := range []string{"stale_revision", "in_review", "approved", "permission_denied", "not_owner", "unavailable"} {
		replies[reason] = response(object{"rejection": reason}, true)
	}
	for name, reply := range replies {
		t.Run(name, func(t *testing.T) {
			var writes atomic.Int32
			p := personalFixture(t, func(tool string, _ object) any {
				switch tool {
				case "getCase":
					return reviewableCase(0, false)
				case "selfReviewCase":
					writes.Add(1)
					return reply
				}
				t.Error("unexpected tool", tool)
				return nil
			})
			var a, reopened Authoring
			w := LocalPaths(t.TempDir())
			d := selfReviewRequest(t, &a, p, w)
			receipt, err := a.Submit(t.Context(), p, w, d, nil)
			state, status := "unknown", 502
			if denial := selfReviewDenials[name]; denial != nil {
				state, status = "rejected", denial.Status
				if receipt["message"] != denial.Message {
					t.Fatal("missing rejection reason", receipt)
				}
			}
			assertDefinitionFailure(t, err, status)
			if receipt["state"] != state || receipt["review_id"] != nil || receipt["review_status"] != nil {
				t.Fatal("unverified result accepted", receipt)
			}
			if saved, err := reopened.Submit(t.Context(), p, w, d, nil); err == nil || !reflect.DeepEqual(saved, receipt) || writes.Load() != 1 {
				t.Fatal("retried or lost original outcome", saved, err)
			}
		})
	}
}
