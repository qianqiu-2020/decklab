package stationcases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type bearerTransport struct {
	base            http.RoundTripper
	endpoint, token string
	denied          atomic.Int32
}

func (t *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != t.endpoint {
		return nil, invalid
	}
	req := r.Clone(r.Context())
	req.Header.Set("Authorization", "Bearer "+t.token)
	res, e := t.base.RoundTrip(req)
	if e == nil {
		if res.StatusCode == 401 || res.StatusCode == 403 {
			t.denied.Store(int32(res.StatusCode))
		}
		res.Body = http.MaxBytesReader(nil, res.Body, 4<<20)
	}
	return res, e
}

// Use a short-lived session per operation. No server-initiated tools, redirects,
// stream resumption or reissuing a write after an ambiguous disconnect.
func (p *Platform) withMCPSession(ctx context.Context, run func(*mcp.ClientSession) error) error {
	if p == nil || p.token == "" {
		return configError
	}
	client := p.client
	tr := &bearerTransport{base: client.Transport, endpoint: p.origin + "/open/mcp", token: p.token}
	client.Transport = tr
	fail := func(message string) error {
		if status := tr.denied.Load(); status != 0 {
			return &Error{502, fmt.Sprintf("TitanX MCP 返回 HTTP %d，请检查个人密钥和权限", status)}
		}
		return &Error{502, message}
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "DeckLab", Version: "1"}, &mcp.ClientOptions{Logger: discardLogger})
	session, e := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: tr.endpoint, HTTPClient: &client, MaxRetries: -1, DisableStandaloneSSE: true, MaxEventSize: 4 << 20}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if e != nil {
		// No tool can have run until the MCP session is established.
		return fail("无法连接 TitanX MCP，请检查工位网络和 TitanX 服务地址")
	}
	defer session.Close()
	if err := run(session); err != nil {
		// Only messages constructed here are safe for clients. Keep transport
		// errors, raw MCP error data and any upstream diagnostics private.
		if local, ok := err.(*Error); ok && tr.denied.Load() == 0 {
			return local
		}
		return fail("未能确认 TitanX MCP 调用结果，请核对平台原记录")
	}
	return nil
}

func (p *Platform) call(ctx context.Context, name string, args object) (any, error) {
	var value any
	err := p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		var err error
		value, err = callInSession(ctx, session, name, args)
		return err
	})
	return value, err
}

func callInSession(ctx context.Context, session *mcp.ClientSession, name string, args object) (any, error) {
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, err
	}
	return toolValue(res)
}

var unexpectedToolResult = &Error{502, "TitanX MCP 未返回预期结果，请核对工具权限、参数和原记录"}

func toolValue(res *mcp.CallToolResult) (any, error) {
	if res == nil || res.IsError || len(res.Content) != 1 {
		return nil, unexpectedToolResult
	}
	data, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !utf8.ValidString(data.Text) {
		return nil, invalid
	}
	value, e := strictjson.Decode([]byte(data.Text))
	if e != nil {
		return nil, invalid
	}
	return value, nil
}

var discardLogger = slog.New(slog.NewTextHandler(io.Discard, nil))

// Both generations accept deviceCode. The personal-capable one names the
// source of personal codes in this parameter's schema, not in the device list.
// Never probe by submitting a script: it is saved before device assignment.
var personalCodeSource = regexp.MustCompile(`\blistPersonalDevices\b`)

func (p *Platform) personalScriptTarget(ctx context.Context) (bool, error) {
	var supported bool
	err := p.withMCPSession(ctx, func(session *mcp.ClientSession) error {
		props, err := toolProperties(ctx, session, "submitCaseScript")
		if err != nil {
			return err
		}
		device, _ := props["deviceCode"].(object)
		supported = device["type"] == "string" && personalCodeSource.MatchString(str(device["description"]))
		return nil
	})
	return supported, err
}

func toolProperties(ctx context.Context, session *mcp.ClientSession, name string) (object, error) {
	var q mcp.ListToolsParams
	for range 8 {
		page, err := session.ListTools(ctx, &q)
		if err != nil {
			return nil, err
		}
		for _, tool := range page.Tools {
			if tool != nil && tool.Name == name {
				schema, _ := tool.InputSchema.(object)
				props, _ := schema["properties"].(object)
				return props, nil
			}
		}
		if page.NextCursor == "" {
			return nil, nil
		}
		if q.Cursor == page.NextCursor {
			return nil, invalid
		}
		q.Cursor = page.NextCursor
	}
	return nil, invalid
}

func (p *Platform) tool(ctx context.Context, name string, args object) (object, error) {
	value, e := p.call(ctx, name, args)
	if e != nil {
		return nil, e
	}
	row, ok := value.(object)
	if !ok {
		return nil, invalid
	}
	return row, nil
}

func (p *Platform) PersonalDevices(ctx context.Context) ([]object, error) {
	data, e := p.call(ctx, "listPersonalDevices", object{})
	if e != nil {
		return nil, e
	}
	rows, e := objects(data)
	if e != nil {
		return nil, e
	}
	seen := map[string]bool{}
	for _, r := range rows {
		code := str(r["deviceCode"])
		if !slotPattern.MatchString(code) || seen[code] {
			return nil, invalid
		}
		seen[code] = true
	}
	return rows, nil
}

// DeckLab addresses cases by numeric ID, getCase accepts only caseCode.
// Keep bounded hints from listCases; getCase must confirm both values before
// a detail can be used. Hints grant no access and contain no credentials.
var caseHints = struct {
	sync.Mutex
	codes map[caseKey]string
}{codes: make(map[caseKey]string)}

type caseKey struct {
	site string
	id   int64
}

func (p *Platform) casePage(data object, page int64) (object, error) {
	cases, e := objects(data["list"])
	if e != nil || len(cases) > 20 || number(data["pageNo"]) != page || number(data["total"]) < int64(len(cases)) {
		return nil, invalid
	}
	list := []object{}
	hints := map[caseKey]string{}
	for _, row := range cases {
		id, code := number(row["caseId"]), str(row["caseCode"])
		key := caseKey{p.fingerprint, id}
		// Keep legacy ID-only hints, but do not reject a valid TitanX code
		// merely because its 100 UTF-16 units exceed 256 UTF-8 bytes.
		if id <= 0 || code == "" || (len(code) > 256 && !ValidCaseCode(code)) || hints[key] != "" || str(row["caseName"]) == "" {
			return nil, invalid
		}
		hints[key] = code
		item := object{"id": row["caseId"], "code": code, "name": row["caseName"], "automated": row["isAutomated"] == true && row["isAutomationCompleted"] == true, "execution_mode": row["executionMode"], "review_status": nil}
		if err := copyEffectiveness(item, row); err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	caseHints.Lock()
	if len(caseHints.codes)+len(hints) > 4096 {
		clear(caseHints.codes)
	}
	for k, v := range hints {
		caseHints.codes[k] = v
	}
	caseHints.Unlock()
	return object{"configured": true, "personal": true, "cases": list, "page": page, "page_size": 20, "total": data["total"]}, nil
}

func (p *Platform) personalDetail(ctx context.Context, id int64, code string) (object, error) {
	if code == "" {
		caseHints.Lock()
		code = caseHints.codes[caseKey{p.fingerprint, id}]
		caseHints.Unlock()
	}
	if code == "" {
		return nil, &Error{409, "请提供与用例 ID 匹配的 case_code，或先重新查询团队用例列表"}
	}
	data, e := p.tool(ctx, "getCase", object{"caseCode": code})
	if e != nil {
		return nil, e
	}
	active, _ := data["caseInfo"].(object)
	if number(active["caseId"]) != id || active["caseCode"] != code {
		return nil, invalid
	}
	active["id"] = active["caseId"]
	item, e := summary(active)
	if e != nil {
		return nil, e
	}
	steps := []object{}
	if active["steps"] != nil {
		rows, e := objects(active["steps"])
		if e != nil {
			return nil, e
		}
		for _, r := range rows {
			steps = append(steps, object{"command": str(r["stepInfo"]), "expected": str(r["expectedResult"])})
		}
	}
	item["steps"], item["prerequisite"] = steps, str(active["testPreCondition"])
	item["execution_mode"] = active["executionMode"]
	item["personal"] = true
	if e := p.personalPlanLabels(ctx, data, item); e != nil {
		return nil, e
	}
	visual := active["executionMode"] == "ai_visual"
	env, err := p.CaseEnvironment(code, str(item["prerequisite"]), "", visual)
	if err != nil {
		return nil, err
	}
	if env.Debian || item["required_system"] == "debian" {
		item["required_system"] = "debian"
		if visual || env.GNOME {
			item["required_desktop"] = "gnome"
		}
	}
	switch active["executionMode"] {
	case "ai_visual":
		// TitanX runs these steps against the personal desktop. In particular,
		// stepInfo is a UI instruction, never a shell command or a local case ID.
		item["target"] = "desktop"
		item["runnable"] = false
		if item["reviewed"] != true {
			return item, nil
		}
		hash := VisualDigest(code, str(item["name"]), str(item["prerequisite"]), steps)
		if hash == "" {
			return item, nil
		}
		item["visual_sha256"] = hash
		item["runnable"] = true
	case "script":
		// A rejected revision can leave a published PC script in effect.
		// Preserve the board runner's previous admission rules.
		if item["automated"] != true || item["review_status"] == nil {
			return item, nil
		}
		script, err := p.tool(ctx, "getCaseScript", object{"caseCode": code})
		if err != nil {
			return nil, err
		}
		target, digest := scriptTarget(script, code)
		if script["found"] == true && script["caseCode"] == code && script["engine"] == "titan" {
			item["script_engine"] = "titan"
		}
		item["target"], item["script_sha256"] = target, digest
		if target == "pc" {
			item["script_channels"] = scriptChannels(str(script["content"]))
			available, err := p.pcVersion(ctx, data, item)
			if err != nil {
				return nil, err
			}
			item["runnable"] = available
		} else {
			item["runnable"] = target == "board" && item["runnable"] == true
		}
	default:
		item["runnable"] = false
	}
	if item["projects_explicit"] == false {
		labels, _ := data["caseLabels"].(object)
		names, _ := labels["projects"].([]any)
		// A partially matched label set isn't an unrestricted legacy case.
		if item["required_system"] == "debian" || labels["project"] != nil || len(names) > 0 {
			item["runnable"] = false
		}
	}
	return item, nil
}

// USBDesktopStage requires a GNOME entry point whose stage can be
// verified over USB. A regular desktop may use a different provider.
func USBDesktopStage(stage string) bool {
	return stage == "team-setup" || stage == "initial-user" || LoginStage(stage)
}

var visualProfile = regexp.MustCompile("^DeckLab (GUI-[0-9]+) · ")

// VisualProfile selects an installed execution profile, never settings from
// the remote definition. Review and execution must interpret it identically.
func VisualProfile(prerequisite string) string {
	if ref := visualProfile.FindStringSubmatch(prerequisite); ref != nil {
		return ref[1]
	}
	return ""
}

// VisualDigest binds both executors to the same reviewed business steps.
// Preserve whitespace and the original ordering, including each assertion.
// Don't hash execution settings, e.g. a local sign-in or the selected model.
func VisualDigest(code, name, prerequisite string, steps []map[string]any) string {
	if strings.TrimSpace(code) == "" || strings.TrimSpace(name) == "" || strings.TrimSpace(prerequisite) == "" || len(steps) == 0 {
		return ""
	}
	for _, step := range steps {
		if len(step) != 2 || strings.TrimSpace(str(step["command"])) == "" || strings.TrimSpace(str(step["expected"])) == "" {
			return ""
		}
	}
	definition, err := json.Marshal([]any{code, name, prerequisite, steps})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(definition))
}

func scriptTarget(script object, code string) (string, string) {
	content := str(script["content"])
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	if script["found"] != true || script["caseCode"] != code || script["engine"] != "shell" || content == "" ||
		script["contentSha"] != digest {
		return "unverified", ""
	}
	return ShellTarget(content), digest
}

// Match the platform's ASCII whitespace rules. Only the first declaration
// in the first 20 lines selects a target. The Edge independently enforces
// its host execution policy even for cases started from the platform UI.
var shellTargetMarker = regexp.MustCompile(`^[\s\v]*#[\s\v]*@case\.target[\s\v]+([^\s\v]+)[\s\v]*$`)

// ShellTarget follows the first target declaration in the platform header.
func ShellTarget(content string) string {
	lines := strings.SplitN(strings.TrimPrefix(content, "\ufeff"), "\n", 21)
	for _, line := range lines[:min(len(lines), 20)] {
		if match := shellTargetMarker.FindStringSubmatch(strings.ReplaceAll(line, "\r", "")); match != nil {
			if strings.EqualFold(match[1], "pc") {
				return "pc"
			}
			break
		}
	}
	return "board"
}
