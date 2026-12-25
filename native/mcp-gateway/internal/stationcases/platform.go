// Package stationcases handles TitanX requests made by the collector. The
// browser and MCP receive selected catalogue fields, never the site token.
package stationcases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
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
	origin, token, fingerprint string
	client                     http.Client
	// A current physical attachment can confirm presence if the personal
	// catalogue omits that field. It does not grant PC Shell capability.
	LocalBoardPresent func(serial string) bool
	// LocalPCShell checks the collector's live worker for older catalogues
	// that omit the node capabilities. Only called for an owned board.
	LocalPCShell func(ctx context.Context, serial, device string) bool
	// Supplied by the collector. Use one installed revision per request.
	LocalReleaseIndex func() (*ReleaseIndex, error)
}

func NewPersonal(origin, token string) (*Platform, error) {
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
	if token == "" || len(token) > 4096 || strings.ContainsFunc(token, func(r rune) bool { return r <= 32 || r > 126 }) {
		return nil, &Error{503, "测试平台令牌无效"}
	}
	// Retain the platform identity stored in pre-migration recovery holds.
	host, _ := json.Marshal(strings.TrimSuffix(strings.ToLower(u.Hostname()), "."))
	key := sha256.Sum256([]byte(fmt.Sprintf("[%s, %d]", host, port)))
	fingerprint := sha256.Sum256([]byte(fmt.Sprintf("personal/%x", key)))
	return &Platform{origin: "https://" + u.Host, token: token, fingerprint: fmt.Sprintf("%x", fingerprint),
		client: http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (p *Platform) Fingerprint() string { return p.fingerprint }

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
	return p.personalDetail(ctx, id, code)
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
	return p.BrowseForBoard(ctx, q, "")
}

// ValidCatalogueFilter is also checked before dispatch to other team views.
func ValidCatalogueFilter(q url.Values) bool {
	if !q.Has("project") {
		return true
	}
	return len(q["project"]) == 1 && ValidProjectCode(q.Get("project")) &&
		len(q["view"]) <= 1 && (q.Get("view") == "" || q.Get("view") == "cases")
}

// The board model is a hint for a new search, never an execution override.
func (p *Platform) BrowseForBoard(ctx context.Context, q url.Values, model string) (object, error) {
	if !ValidCatalogueFilter(q) {
		return nil, &Error{400, "请在用例列表中指定一个有效的 TitanX 项目标识"}
	}
	switch q.Get("view") {
	case "", "cases":
		page := int64(1)
		if q.Has("page") {
			page = positive(q.Get("page"), 6)
		}
		name := strings.TrimSpace(q.Get("name"))
		if page < 1 || utf8.RuneCountInString(name) > 200 {
			return nil, &Error{400, "用例查询参数无效"}
		}
		return p.listPersonalCases(ctx, page, name, q.Get("project"), BoardChip(model))
	case "detail":
		id := positive(q.Get("id"), 18)
		if id == 0 {
			return nil, &Error{400, "团队用例编号无效"}
		}
		if q.Has("case_code") && (len(q["case_code"]) != 1 || q.Get("case_code") == "") {
			return nil, &Error{400, "请提供一个有效的 TitanX 用例代码"}
		}
		item, e := p.DetailWithCode(ctx, id, q.Get("case_code"))
		if e != nil {
			return nil, e
		}
		return object{"configured": true, "personal": true, "case": item}, nil
	default:
		return nil, &Error{400, "未知团队用例查询"}
	}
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
