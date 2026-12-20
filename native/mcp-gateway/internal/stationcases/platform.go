// Package stationcases handles TitanX requests made by the collector. The
// browser and MCP receive selected catalogue fields, never the site token.
package stationcases

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

var (
	invalid     = &Error{502, "测试平台返回了无效的用例数据"}
	configError = &Error{503, "无法读取 TitanX 工位配置"}
)

type Platform struct {
	personal                   bool
	origin, token, fingerprint string
	client                     http.Client
	// A current physical attachment can confirm presence if the personal
	// catalogue omits that field. It does not grant PC Shell capability.
	LocalBoardPresent func(serial string) bool
	// LocalPCShell checks the collector's live worker for older catalogues
	// that omit the node capabilities. Only called for an owned board.
	LocalPCShell func(ctx context.Context, serial, device string) bool
}

func NewPlatform(origin, token string) (*Platform, error) {
	u, e := url.Parse(origin)
	if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Trim(u.Path, "/") != "" || strings.HasSuffix(u.Host, ":") {
		return nil, &Error{503, "测试平台地址须为 HTTPS 站点"}
	}
	port := 443
	if u.Port() != "" {
		port, e = strconv.Atoi(u.Port())
		if e != nil || port < 1 || port > 65535 {
			return nil, &Error{503, "测试平台地址无效"}
		}
	}
	if token == "" || len(token) > 4096 || strings.ContainsFunc(token, func(r rune) bool { return r < 32 || r > 126 }) {
		return nil, &Error{503, "测试平台令牌无效"}
	}
	// Retain the platform identity stored in pre-migration recovery holds.
	host, _ := json.Marshal(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."))
	key := sha256.Sum256([]byte(fmt.Sprintf("[%s, %d]", host, port)))
	return &Platform{origin: "https://" + u.Host, token: token, fingerprint: fmt.Sprintf("%x", key),
		client: http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (p *Platform) Fingerprint() string { return p.fingerprint }

// Disable automatic retries, including for the platform's state-changing
// GET /taskInfo/start. An ambiguous reply is resolved by reading that plan.
func (p *Platform) request(ctx context.Context, path string, body object) (any, error) {
	if p.personal {
		return nil, configError
	}
	method := http.MethodGet
	var input io.Reader
	if body != nil {
		method = http.MethodPost
		data, e := json.Marshal(body)
		if e != nil {
			return nil, invalid
		}
		input = bytes.NewReader(data)
	}
	fail := &Error{502, "读取测试平台响应失败"}
	req, e := http.NewRequestWithContext(ctx, method, p.origin+"/api"+path, input)
	if e != nil {
		return nil, fail
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", p.token)
	res, e := p.client.Do(req)
	if e != nil {
		return nil, fail
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, &HTTPError{res.StatusCode, &Error{502, fmt.Sprintf("测试平台返回 HTTP %d", res.StatusCode)}}
	}
	const limit = 4 << 20
	raw, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil || len(raw) > limit || !utf8.Valid(raw) {
		return nil, fail
	}
	v, e := strictjson.Decode(raw)
	m, ok := v.(object)
	if e != nil || !ok {
		return nil, fail
	}
	if number(m["code"]) != 20000 {
		return nil, &Error{502, "测试平台未接受请求，请检查平台权限"}
	}
	data, ok := m["data"]
	if !ok {
		return nil, fail
	}
	return data, nil
}
func number(v any) int64 {
	n, ok := v.(json.Number)
	if ok {
		if i, e := n.Int64(); e == nil {
			return i
		}
	}
	return -1 << 63
}
func str(v any) string { s, _ := v.(string); return s }
func objects(v any) ([]object, error) {
	rows, ok := v.([]any)
	if !ok {
		return nil, invalid
	}
	list := make([]object, 0, len(rows))
	for _, raw := range rows {
		row, ok := raw.(object)
		if !ok {
			return nil, invalid
		}
		list = append(list, row)
	}
	return list, nil
}
func (p *Platform) one(ctx context.Context, path string, body object) (object, error) {
	v, e := p.request(ctx, path, body)
	if e != nil {
		return nil, e
	}
	m, ok := v.(object)
	if !ok {
		return nil, invalid
	}
	return m, nil
}
func (p *Platform) many(ctx context.Context, path string, body object) ([]object, error) {
	v, e := p.request(ctx, path, body)
	if e != nil {
		return nil, e
	}
	return objects(v)
}

func summary(row object) (object, error) {
	if number(row["id"]) <= 0 || row["caseName"] == nil || row["caseCode"] == nil {
		return nil, invalid
	}
	auto := row["isAutomated"] == true && row["isAutomationCompleted"] == true
	status := number(row["reviewStatus"])
	result := object{"id": row["id"], "name": row["caseName"], "code": row["caseCode"], "automated": auto,
		"review_status": nil, "reviewed": status == 2, "runnable": auto && status >= 0 && status <= 2}
	if status >= 0 && status <= 3 {
		result["review_status"] = status
	}
	return result, nil
}
func (p *Platform) Detail(ctx context.Context, id int64) (object, error) {
	return p.DetailWithCode(ctx, id, "")
}

// ValidCaseCode uses the same limit as the authoring API. Catalogue codes
// can include non-ASCII characters and spaces, but never control characters.
func ValidCaseCode(code string) bool {
	return validDefinitionCode(code) && !strings.ContainsFunc(code, unicode.IsControl)
}

// DetailWithCode resolves an exported reference without relying on list
// history. A supplied code and ID are a pair, never alternative selectors.
func (p *Platform) DetailWithCode(ctx context.Context, id int64, code string) (object, error) {
	if code != "" && !ValidCaseCode(code) {
		return nil, &Error{400, "TitanX 用例代码无效"}
	}
	if p.personal {
		return p.personalDetail(ctx, id, code)
	}
	key := strconv.FormatInt(id, 10)
	row, e := p.one(ctx, "/caseInfo/"+key, nil)
	if e != nil {
		return nil, e
	}
	if number(row["id"]) != id || code != "" && row["caseCode"] != code {
		return nil, invalid
	}
	item, e := summary(row)
	if e != nil {
		return nil, e
	}
	items, e := p.many(ctx, "/caseInfo/caseStep?caseId="+key, nil)
	if e != nil {
		return nil, e
	}
	steps := []object{}
	for _, step := range items {
		_, cmd := step["stepInfo"]
		_, expected := step["expectedResult"]
		if number(step["caseId"]) != id || !cmd || !expected {
			return nil, invalid
		}
		steps = append(steps, object{"command": step["stepInfo"], "expected": step["expectedResult"]})
	}
	item["steps"], item["script_url"], item["prerequisite"] = steps, str(row["scriptUrl"]), str(row["testPreCondition"])
	return item, nil
}
func positive(s string, limit int) int64 {
	if len(s) > limit || strings.HasPrefix(s, "+") {
		return 0
	}
	n, e := strconv.ParseInt(s, 10, 64)
	if e != nil || n <= 0 {
		return 0
	}
	return n
}
func (p *Platform) Browse(ctx context.Context, q url.Values) (object, error) {
	out := object{"configured": true}
	view := q.Get("view")
	list := []object{}
	switch view {
	case "", "cases":
		page := int64(1)
		if q.Has("page") {
			page = positive(q.Get("page"), 6)
		}
		name := strings.TrimSpace(q.Get("name"))
		if page < 1 || utf8.RuneCountInString(name) > 200 {
			return nil, &Error{400, "用例查询参数无效"}
		}
		if p.personal {
			return p.listPersonalCases(ctx, page, name)
		}
		data, e := p.one(ctx, "/caseInfo/page", object{"pageNo": page, "pageSize": 20, "caseName": name})
		if e != nil {
			return nil, e
		}
		rows, e := objects(data["list"])
		if e != nil || number(data["total"]) < 0 {
			return nil, invalid
		}
		for _, row := range rows {
			item, e := summary(row)
			if e != nil {
				return nil, e
			}
			list = append(list, item)
		}
		out["page"], out["page_size"], out["total"], out["cases"] = page, 20, data["total"], list
	case "groups":
		if p.personal {
			return object{"configured": true, "personal": true, "groups": list}, nil
		}
		rows, e := p.many(ctx, "/caseGroup/list", nil)
		if e != nil {
			return nil, e
		}
		for _, row := range rows {
			if number(row["id"]) <= 0 || row["groupName"] == nil {
				return nil, invalid
			}
			list = append(list, object{"id": row["id"], "name": row["groupName"]})
		}
		out["groups"] = list
	case "members", "detail":
		id := positive(q.Get("id"), 18)
		if id == 0 {
			return nil, &Error{400, "团队用例编号无效"}
		}
		if view == "detail" {
			if q.Has("case_code") && (len(q["case_code"]) != 1 || q.Get("case_code") == "") {
				return nil, &Error{400, "请提供一个有效的 TitanX 用例代码"}
			}
			item, e := p.DetailWithCode(ctx, id, q.Get("case_code"))
			if e != nil {
				return nil, e
			}
			out["case"] = item
			break
		}
		rows, e := p.many(ctx, fmt.Sprintf("/caseGroup/case/%d", id), object{})
		if e != nil {
			return nil, e
		}
		for _, row := range rows {
			if number(row["caseGroupId"]) != id || number(row["caseId"]) <= 0 || row["caseName"] == nil || row["caseCode"] == nil || row["executeOrder"] == nil || row["times"] == nil {
				return nil, invalid
			}
			list = append(list, object{"id": row["caseId"], "name": row["caseName"], "code": row["caseCode"], "order": row["executeOrder"], "times": row["times"]})
		}
		out["members"] = list
	default:
		return nil, &Error{400, "未知团队用例查询"}
	}
	return out, nil
}

// HTTPError distinguishes a definite permission denial from a lost reply.
// Consumers still see the same sanitized gateway failure via errors.As.
type HTTPError struct {
	Status int
	Cause  *Error
}

func (e *HTTPError) Error() string { return e.Cause.Message }
func (e *HTTPError) Unwrap() error { return e.Cause }
func (p *Platform) Rows(ctx context.Context, path string, body object) ([]object, error) {
	switch path {
	case "/deviceNamespace/list", "/deviceNode/list", "/deviceNode/listVO", "/deviceBoard/unregistered":
		return p.many(ctx, path, body)
	}
	return nil, invalid
}
func (p *Platform) Register(ctx context.Context, path string, body object) error {
	if path != "/deviceNode/add" && path != "/deviceBoard/add" {
		return invalid
	}
	_, e := p.request(ctx, path, body)
	return e
}
