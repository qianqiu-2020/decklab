package stationcases

import "context"

// GitLab can have merged a submission while the platform still serves the
// previous script. Tie the comparison to one local submission and verification,
// never to the most recent run or the repository-wide HEAD.
func (a *Authoring) verification(ctx context.Context, p *Platform, w Workbench, d object, actor string) (object, error) {
	if !authorFields(d, "case_code verify_id request_id") {
		return nil, invalidAuthorInput
	}
	if _, supplied := d["request_id"]; !supplied && actor == "" {
		return p.authorScript(ctx, w, "verification", d)
	}
	id, code, run := str(d["request_id"]), str(d["case_code"]), str(d["verify_id"])
	if !authorRequestID.MatchString(id) || !scriptVerificationID.MatchString(run) || !validDefinitionCode(code) {
		return nil, &Error{400, "请提供送验时的用例编号、request_id 和返回的 verify_id"}
	}
	ack, err := a.receipt(p, w.Base, id, "", actor)
	if err != nil || ack["action"] != "submit_script" || ack["state"] != "accepted" || ack["case_code"] != code || ack["verify_id"] != run {
		return nil, &Error{403, "仅可核对本次授权送验的原始记录，请确认请求编号、用例编号和验证编号"}
	}
	out, err := p.scriptVerification(ctx, code, run)
	if err != nil || out["status"] != "passed" || out["merge_status"] != "merged" {
		return out, err
	}
	// A temporary index error must not hide a successful verification or
	// suggest sending the same script a second time.
	out["script_sync"] = "unknown"
	expected := str(ack["content_sha"])
	if len(expected) != 64 || !scriptRevision.MatchString(expected) {
		return out, nil
	}
	out["submitted_sha256"] = expected
	current, err := p.currentScript(ctx, code)
	if err != nil {
		return out, nil
	}
	if current["found"] == false {
		out["script_sync"] = "missing"
		return out, nil
	}
	out["published_sha256"] = current["content_sha"]
	out["script_sync"] = "different"
	if current["engine"] == "shell" && current["content_sha"] == expected {
		out["script_sync"] = "ready"
	}
	return out, nil
}
