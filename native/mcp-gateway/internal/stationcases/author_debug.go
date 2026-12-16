package stationcases

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"net/url"
	"slices"

	"decklab/mcp-gateway/internal/stationaccess"
)

// An existing case must have been selected by the owner. For new cases,
// require a successful creation receipt from this exact grant and site.
// A case code supplied by the caller alone never establishes authorship.
func (a *Authoring) debugCase(p *Platform, base, actor string, d stationaccess.CaseDebug, code, creation string) bool {
	if code == "" {
		return false
	}
	if creation == "" {
		return code == d.CaseCode
	}
	if !authorRequestID.MatchString(creation) {
		return false
	}
	ack, err := a.receipt(p, base, creation, "", actor)
	return err == nil && ack["action"] == "create" && ack["state"] == "accepted" && ack["case_code"] == code
}

var debugCaseDenied = &Error{403, "请使用本次授权选定的用例，或提供本次创建该用例的 creation_request_id"}

// ByDebugger uses the same per-request journal and upstream verification
// as the owner. No part of the local delegation is sent to the platform.
func (a *Authoring) ByDebugger(ctx context.Context, p *Platform, w Workbench, actor string, d stationaccess.CaseDebug, q url.Values, body object, after func(object)) (object, error) {
	if actor == "" || !d.Allows("team-test-cases", q, body) {
		return nil, invalidAuthorInput
	}
	if p == nil || !p.personal {
		return nil, configError
	}
	if body != nil {
		if body["action"] == "create" {
			return a.submit(ctx, p, w, body, nil, actor)
		}
		code := str(body["case_code"])
		id, provided := body["creation_request_id"]
		if provided && str(id) == "" || !a.debugCase(p, w.Base, actor, d, code, str(id)) {
			return nil, debugCaseDenied
		}
		if body["action"] == "submit_script" && body["target"] == "pc" {
			digest := fmt.Sprintf("%x", sha256.Sum256([]byte(NormalizeShellScript(str(body["script"])))))
			if !d.AllowsPC(code, digest) {
				return nil, &Error{403, "脚本与工位主用户确认的上位机脚本不一致，请重新核对脚本和授权"}
			}
		}
		data := maps.Clone(body)
		delete(data, "creation_request_id")
		return a.submit(ctx, p, w, data, after, actor)
	}
	if q.Get("view") != "authoring" {
		return nil, invalidAuthorInput
	}
	query := maps.Clone(q)
	switch q.Get("action") {
	case "devices":
		if q.Has("query") && q.Get("query") != d.Serial || q.Has("page") && q.Get("page") != "1" {
			return nil, invalidAuthorInput
		}
		query.Set("source", "personal")
		query.Set("query", d.Serial)
	case "script":
		if !a.debugCase(p, w.Base, actor, d, q.Get("case_code"), q.Get("creation_request_id")) {
			return nil, debugCaseDenied
		}
		query.Del("creation_request_id")
	case "verification":
		// Only read the original verification of this grant. A case may have
		// other runs from a different board or workstation.
		id := q.Get("request_id")
		if !authorRequestID.MatchString(id) || !scriptVerificationID.MatchString(q.Get("verify_id")) {
			return nil, &Error{400, "请提供送验时的 request_id 和返回的 verify_id"}
		}
		ack, err := a.receipt(p, w.Base, id, "", actor)
		if err != nil || ack["action"] != "submit_script" || ack["state"] != "accepted" || ack["case_code"] != q.Get("case_code") || ack["verify_id"] != q.Get("verify_id") {
			return nil, &Error{403, "仅可查看本次授权送验的原始记录"}
		}
		query.Del("request_id")
	}
	out, err := a.read(ctx, p, w, query, actor)
	if err != nil {
		return nil, err
	}
	switch q.Get("action") {
	case "options":
		delete(out, "library_url")
		delete(out, "verification_url")
	case "devices":
		devices, ok := out["devices"].([]object)
		if !ok {
			return nil, invalid
		}
		devices = slices.DeleteFunc(devices, func(m object) bool { return m["board_sn"] != d.Serial })
		out["devices"], out["total"] = devices, len(devices)
	case "case":
		item, _ := out["case"].(object)
		delete(item, "owner")
		delete(item, "review_comment")
		return object{"case": item, "revision": out["revision"], "has_draft": out["draft"] != nil}, nil
	}
	return out, nil
}
