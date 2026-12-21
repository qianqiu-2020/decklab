package stationcases

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/strictjson"
)

// Authoring only records submission receipts. The definition, review and
// verification state always come from TitanX, including on a fresh station.
type Authoring struct {
	active sync.Map
}

var authorRequestID = regexp.MustCompile("^[0-9a-f]{32}$")
var authorStorage = &Error{503, "无法核对本机提交记录，请先按原请求编号查询，勿重复提交"}
var authorConflict = &Error{409, "该请求编号已用于其他内容或其他 TitanX 接入，请核对原记录"}

func authorPath(base, id string) string {
	return filepath.Join(base, "team-case-requests", id+".json")
}

func authorDigest(p *Platform, value any) string {
	// Bind receipts to this individual MCP identity, even when two profiles
	// point at the same site. Neither credentials nor script bodies go to disk.
	h := hmac.New(sha256.New, []byte(p.token))
	h.Write([]byte(p.fingerprint))
	_ = json.NewEncoder(h).Encode(value)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// ByAgent binds writes and receipt recovery to a single temporary author.
// The owner can still reconcile the original request after the grant expires.
func (a *Authoring) ByAgent(ctx context.Context, p *Platform, w Workbench, actor string, q url.Values, body object) (object, error) {
	if actor == "" || !stationaccess.CaseRequest(q, body) {
		return nil, invalidAuthorInput
	}
	if body != nil {
		return a.submit(ctx, p, w, body, nil, actor)
	}
	if q.Get("view") != "authoring" {
		return nil, invalidAuthorInput
	}
	data, err := a.read(ctx, p, w, q, actor)
	if err != nil {
		return nil, err
	}
	// The client only needs the current definition, not another user's
	// draft, reviewer details, or private navigation links.
	switch q.Get("action") {
	case "options":
		delete(data, "library_url")
		delete(data, "verification_url")
	case "case":
		item, _ := data["case"].(object)
		delete(item, "owner")
		delete(item, "review_comment")
		return object{"case": item, "has_draft": data["draft"] != nil}, nil
	}
	return data, nil
}

// ByMaintainer shares definitions with the owner, but keeps receipts tied
// to their actual author. A device grant never selects a lab or another PC.
func (a *Authoring) ByMaintainer(ctx context.Context, p *Platform, w Workbench, actor, serial string, q url.Values, body object, after func(object)) (object, error) {
	if actor == "" || serial != "" && !stationaccess.ValidCaseSerial(serial) {
		return nil, invalidAuthorInput
	}
	if body != nil {
		if serial != "" && body["action"] == "submit_script" && body["board_sn"] != serial {
			return nil, &Error{403, "单板维护者只能在授权的个人板上送验脚本"}
		}
		return a.submit(ctx, p, w, body, after, actor)
	}
	if q.Get("view") != "authoring" {
		return nil, invalidAuthorInput
	}
	if q.Get("action") == "verification" && !q.Has("request_id") && serial == "" {
		return a.Read(ctx, p, w, q)
	}
	return a.readScoped(ctx, p, w, q, actor, serial)
}

func (a *Authoring) Read(ctx context.Context, p *Platform, w Workbench, q url.Values) (object, error) {
	return a.read(ctx, p, w, q, "")
}
func (a *Authoring) read(ctx context.Context, p *Platform, w Workbench, q url.Values, actor string) (object, error) {
	return a.readScoped(ctx, p, w, q, actor, "")
}

func (a *Authoring) readScoped(ctx context.Context, p *Platform, w Workbench, q url.Values, actor, serial string) (object, error) {
	if p == nil || p.token == "" {
		return nil, configError
	}
	action := q.Get("action")
	d := object{}
	for key, values := range q {
		if len(values) != 1 {
			return nil, invalidAuthorInput
		}
		if key != "action" && key != "view" {
			d[key] = values[0]
		}
	}
	if _, err := p.authorResponse(d, nil); err != nil {
		return nil, invalidAuthorInput
	}
	switch action {
	case "options", "reviewers", "case":
		if !authorFields(d, map[string]string{"case": "case_code"}[action]) {
			return nil, invalidAuthorInput
		}
		return p.authorResponse(p.authorDefinition(ctx, action, d))
	case "verification":
		return p.authorResponse(a.verification(ctx, p, w, d, actor))
	case "guide", "script", "devices":
		if !authorFields(d, map[string]string{"script": "case_code", "devices": "source query page"}[action]) {
			return nil, invalidAuthorInput
		}
		if action == "devices" {
			return p.authorResponse(p.verifyDevices(ctx, w, d, serial))
		}
		return p.authorResponse(p.authorScript(ctx, w, action, d))
	case "receipt":
		if !authorFields(d, "request_id") || !authorRequestID.MatchString(q.Get("request_id")) {
			return nil, invalidAuthorInput
		}
		return a.receipt(p, w.Base, q.Get("request_id"), "", actor)
	}
	return nil, invalidAuthorInput
}

// Do not relay credentials accidentally echoed in remote diagnostics or output.
func (p *Platform) authorResponse(data object, err error) (object, error) {
	if err != nil {
		return nil, err
	}
	raw, e := json.Marshal(data)
	secret, _ := json.Marshal(p.token)
	if e != nil || bytes.Contains(raw, secret[1:len(secret)-1]) {
		return nil, invalid
	}
	return data, nil
}

var invalidAuthorInput = &Error{400, "请核对团队用例操作和字段"}

func authorFields(d object, names string) bool {
	allowed := strings.Fields(names)
	for k := range d {
		if !slices.Contains(allowed, k) {
			return false
		}
	}
	return true
}

func (a *Authoring) receipt(p *Platform, base, id, signature, actor string) (object, error) {
	raw, err := stationowner.ReadPrivate(authorPath(base, id), 16<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, &Error{404, "找不到原请求，请先在 TitanX 核对记录，勿重复提交"}
	}
	if err != nil {
		return nil, authorStorage
	}
	decoded, e := strictjson.Decode(raw)
	record, _ := decoded.(object)
	result, _ := record["receipt"].(object)
	if e != nil || result["request_id"] != id || str(result["action"]) == "" || str(record["digest"]) == "" {
		return nil, authorStorage
	}
	if actor != "" && record["author"] != actor || record["scope"] != authorDigest(p, id) || signature != "" && record["digest"] != signature {
		return nil, authorConflict
	}
	if result["state"] == "unknown" {
		if _, ok := a.active.Load(id); ok {
			result["state"] = "pending"
			result["message"] = "请求正在处理，请按原编号查询"
		}
	}
	return result, nil
}

// Reserve the request ID before making any upstream call. An interrupted
// writer leaves an unknown receipt, never permission to repeat a mutation.
func reserveAuthor(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	return closeErr
}

func (a *Authoring) Submit(ctx context.Context, p *Platform, w Workbench, body object, after func(object)) (object, error) {
	return a.submit(ctx, p, w, body, after, "")
}
func (a *Authoring) submit(ctx context.Context, p *Platform, w Workbench, body object, after func(object), actor string) (object, error) {
	if p == nil || p.token == "" {
		return nil, configError
	}
	d := maps.Clone(body)
	action, id := str(d["action"]), str(d["request_id"])
	if !authorRequestID.MatchString(id) {
		return nil, &Error{400, "请求编号需为 32 位小写十六进制字符串"}
	}
	delete(d, "actor")
	delete(d, "request_id")
	delete(d, "action")
	fields := map[string]string{
		"update":        "case_code revision name prerequisite steps",
		"create":        "code_prefix name level domain module submodule case_type priority prerequisite steps projects execution_mode",
		"submit_review": "case_code revision review_name reviewers remark",
		"self_review":   "case_code revision decision comment",
		"submit_script": "case_code script guide_commit target device_code board_sn",
	}[action]
	if fields == "" || !authorFields(d, fields) {
		return nil, invalidAuthorInput
	}
	if _, err := p.authorResponse(d, nil); err != nil {
		return nil, invalidAuthorInput
	}
	path := authorPath(w.Base, id)
	signature := authorDigest(p, []any{action, d})
	result := object{"request_id": id, "action": action, "state": "unknown", "message": "未能确认 TitanX 的提交结果，请核对原用例、评审或验证记录，勿重复提交"}
	record := object{"digest": signature, "scope": authorDigest(p, id), "receipt": result}
	if actor != "" {
		record["author"] = actor
	}
	initial, _ := json.Marshal(record)
	if err := reserveAuthor(path, initial); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, authorStorage
		}
		original, e := a.receipt(p, w.Base, id, signature, actor)
		if e != nil {
			return nil, e
		}
		switch original["state"] {
		case "accepted":
			return original, nil
		case "rejected":
			return original, &Error{409, str(original["message"])}
		default:
			return original, &Error{502, str(original["message"])}
		}
	}
	a.active.Store(id, true)
	defer a.active.Delete(id)
	var out object
	var err error
	if action == "update" {
		// TitanX accepts a full replacement without a conditional revision.
		// Do not let concurrent editors here both pass the same read check.
		key := "update/" + str(d["case_code"])
		if _, busy := a.active.LoadOrStore(key, true); busy {
			err = &Error{409, "本工位正在修改该用例，请等待原请求完成后重新读取"}
		} else {
			defer a.active.Delete(key)
			out, err = p.authorResponse(p.authorDefinition(ctx, action, d))
		}
	} else if action == "submit_script" {
		out, err = p.authorResponse(p.authorScript(ctx, w, action, d))
	} else {
		out, err = p.authorResponse(p.authorDefinition(ctx, action, d))
	}
	if err != nil {
		var issue *Error
		if !errors.As(err, &issue) || issue.Status < 400 || issue.Status >= 500 {
			return result, &Error{502, str(result["message"])}
		}
		result["state"], result["message"] = "rejected", issue.Message
	} else {
		result["state"] = "accepted"
		delete(result, "message")
		// Store only public identifiers needed for recovery. Neither the request
		// nor arbitrary upstream responses are written to the receipt.
		for _, key := range []string{
			"case_code", "case_id", "effective", "review_id", "review_url", "verify_id", "content_sha", "status", "accepted", "message",
			"revision", "decision", "review_status", "reviewed_draft",
		} {
			if v, ok := out[key]; ok {
				result[key] = v
			}
		}
		// Only this fresh, accepted submission can authorize the exact
		// personal host script. A finished run or a receipt lookup cannot
		// create another opportunity to execute it.
		if after != nil && action == "submit_script" && d["target"] == "pc" && str(d["board_sn"]) != "" &&
			(result["status"] == "queued" || result["status"] == "running") {
			after(maps.Clone(result))
		}
	}
	final, e := json.Marshal(record)
	save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if e != nil || len(final) > 16<<10 || stationowner.ReplaceRecord(save, path, final, nil) != nil {
		// Return the actual receipt to the connected client. The on-disk reservation
		// still prevents resending when the final record cannot be written.
		result["receipt_warning"] = "本机未能更新回执，请保留本次返回的编号"
	}
	return result, err
}
