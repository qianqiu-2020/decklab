package stationcases

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Only TitanX can identify the MCP user and determine ownership. Never
// infer permission from a display name or the list of formal reviewers.
type selfReviewGate struct {
	revision string
	denied   *Error
}

var selfReviewDenials = map[string]*Error{
	"stale_revision":    changedDefinition,
	"in_review":         {409, "用例正在评审中，请由指定评审人投票。"},
	"approved":          {409, "用例已通过且没有新草稿，无需再次评审。"},
	"permission_denied": {403, "当前 TitanX 账号没有用例评审权限。"},
	"not_owner":         {403, "只能自评本人负责的用例和草稿。"},
	"unavailable":       {409, "暂时无法确认自评资格，请刷新用例。"},
}

func selfReviewAccess(raw any, status int64, hasDraft bool) selfReviewGate {
	row, _ := raw.(object)
	state, revision := str(row["status"]), str(row["revision"])
	switch {
	case status == 1:
		state = "in_review"
	case status == 2 && !hasDraft:
		state = "approved"
	case raw == nil:
		return selfReviewGate{denied: &Error{409, "当前 TitanX 版本尚未开放自评。"}}
	case state == "available" && definitionRevision.MatchString(revision):
		return selfReviewGate{revision: revision}
	}
	if denial := selfReviewDenials[state]; denial != nil {
		return selfReviewGate{denied: denial}
	}
	return selfReviewGate{denied: selfReviewDenials["unavailable"]}
}

func (p *Platform) sendSelfReview(ctx context.Context, d object) (object, error) {
	code, revision, decision := str(d["case_code"]), str(d["revision"]), str(d["decision"])
	if !validDefinitionCode(code) || !definitionRevision.MatchString(revision) || decision != "pass" && decision != "reject" {
		return nil, &Error{400, "请核对用例编号、版本和自评结论。"}
	}
	raw, supplied := d["comment"]
	comment, ok := raw.(string)
	if supplied && !ok || !utf8.ValidString(comment) || strings.ContainsRune(comment, 0) ||
		len(utf16.Encode([]rune(comment))) > 256 || decision == "reject" && strings.TrimSpace(comment) == "" {
		return nil, &Error{400, "评审意见不能超过 256 个字符，不通过时请填写原因。"}
	}
	snapshot, gate, err := p.definitionByCode(ctx, code)
	if gate.denied != nil {
		return nil, gate.denied
	}
	if err != nil || snapshot["revision"] != revision {
		return nil, changedDefinition
	}
	args := object{"caseCode": code, "revision": gate.revision, "decision": decision}
	if strings.TrimSpace(comment) != "" {
		args["comment"] = comment
	}
	result, err := p.authorWriter().tool(ctx, "selfReviewCase", args)
	if err != nil {
		return nil, err
	}
	// A mismatched or incomplete reply is ambiguous. The stored request
	// must stay unknown even if a later lookup shows the desired status.
	if result["caseCode"] != code || result["revision"] != gate.revision || result["decision"] != decision {
		return nil, invalid
	}
	if reason, rejected := result["rejection"]; rejected {
		// A definitive refusal echoes exactly the three fields above and
		// one known reason, with no evidence of a competing success.
		if denial := selfReviewDenials[str(reason)]; len(result) == 4 && denial != nil {
			return nil, denial
		}
		return nil, invalid
	}
	caseID := snapshot["case"].(object)["case_id"]
	draft := snapshot["draft"] != nil
	want := int64(2)
	if decision == "reject" {
		want = 3
	}
	// The success reply contains the same three echoes and exactly four
	// receipt fields. Never accept a conflicting error or status flag.
	if len(result) != 7 || number(result["caseId"]) < 1 || definitionID(result["caseId"]) != caseID ||
		number(result["reviewId"]) < 1 || number(result["reviewStatus"]) != want || result["reviewedDraft"] != draft {
		return nil, invalid
	}
	id := strconv.FormatInt(number(result["reviewId"]), 10)
	return object{
		"case_code": code, "case_id": caseID, "review_id": id, "review_url": p.reviewURL(code, id),
		"revision": revision, "decision": decision, "review_status": result["reviewStatus"], "reviewed_draft": draft,
	}, nil
}
