package stationcases

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationshell"
)

// Match the deployed transport: JSON initialize, 202 notification, SSE tool
// result containing JSON text (including large numeric task and case keys).
func personalFixture(t *testing.T, run func(string, object) any) *Platform {
	t.Helper()
	return personalFixtureCatalog(t, run, nil)
}

func personalFixtureCatalog(t *testing.T, run func(string, object) any, list func(string) object) *Platform {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open/mcp" || r.Header.Get("Authorization") != "Bearer personal-test" {
			t.Error("wrong destination or authorization")
			w.WriteHeader(403)
			return
		}
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name      string
				Arguments object
				Cursor    string
			} `json:"params"`
		}
		d := json.NewDecoder(r.Body)
		d.UseNumber()
		if d.Decode(&req) != nil {
			t.Error("bad request")
			return
		}
		if req.Method != "initialize" && r.Header.Get("Mcp-Session-Id") != "example-session" {
			t.Error("missing MCP session")
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "example-session")
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"fixture","version":"1"}}}`, req.ID)
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			result := object{"tools": []object{}}
			if list != nil {
				result = list(req.Params.Cursor)
			}
			w.Header().Set("Content-Type", "application/json")
			if result == nil {
				_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": req.ID, "error": object{"code": -32601, "message": "Method not found"}})
				return
			}
			_ = json.NewEncoder(w).Encode(object{"jsonrpc": "2.0", "id": req.ID, "result": result})
		case "tools/call":
			value := run(req.Params.Name, req.Params.Arguments)
			switch value {
			case "drop":
				c, _, _ := w.(http.Hijacker).Hijack()
				c.Close()
				return
			case "redirect":
				http.Redirect(w, r, "/other", 307)
				return
			case "denied":
				http.Error(w, "hidden", 401)
				return
			}
			data, _ := json.Marshal(value)
			raw, _ := json.Marshal(object{"jsonrpc": "2.0", "id": req.ID, "result": object{"isError": value == "hidden", "content": []object{{"type": "text", "text": string(data)}}}})
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "event: message\ndata: "+string(raw)+"\n\n")
		default:
			t.Error("unexpected MCP request", req.Method, r.Method)
		}
	}))
	t.Cleanup(srv.Close)
	p, e := NewPersonal(srv.URL, "personal-test")
	if e != nil {
		t.Fatal(e)
	}
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DisableKeepAlives = true
	p.client.Transport = tr
	return p
}

const personalCode = "pc-example:3"
const remoteCase = int64(9007199254740993)

func exampleOverview(state int) object {
	item := object{"caseOnlyId": remoteCase, "caseCode": "TC-1", "times": 2, "totalRounds": 2, "failedRounds": []int{}, "status": 3}
	row := object{"taskId": 91, "taskName": "DeckLab-sample", "status": state, "isPass": true,
		"config":    object{"deviceCodes": []string{personalCode}, "restartDeviceBeforeTest": false, "autoCommitBug": false},
		"caseTotal": 1, "cases": []object{item}, "jobTotal": 0, "jobs": []object{}}
	if state != 0 {
		row["jobTotal"] = 1
		row["jobs"] = []object{{"jobId": "91_1", "deviceCode": personalCode, "cases": []object{item}, "status": 2}}
	}
	return row
}

func TestPersonalPlanAndLog(t *testing.T) {
	ctx := t.Context()
	var started, created atomic.Int32
	var oldTimeout atomic.Bool
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listPersonalDevices":
			return []object{{"deviceCode": personalCode, "boardSn": "SAMPLE", "state": "idle", "online": true, "model": "Demo board"}}
		case "listProjects":
			return []object{{"code": "P1", "name": "Project one"}, {"code": "P2", "name": "Project two", "remark": "hidden"}}
		case "listBoardModels":
			return []object{{"model": "Demo board", "projectCode": "P2", "projectName": "Project two"}}
		case "listCases":
			return object{"pageNo": 1, "total": 1, "list": []object{{"caseId": 18, "caseCode": "TC-1", "caseName": "case", "executionMode": "script"}}}
		case "getCase":
			if args["caseCode"] != "TC-1" {
				t.Error("case id lookup")
			}
			return object{"caseInfo": object{"caseId": 18, "caseName": "case", "caseCode": "TC-1", "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2, "steps": []object{{"stepInfo": "step", "expectedResult": "ok"}}}, "pendingDraft": "hidden",
				"caseLabels": object{"projects": []string{}}, "pendingDraftLabels": object{"projects": []string{"Project one"}}}
		case "getCaseScript":
			return scriptFixture("echo test")
		case "createTestPlan":
			created.Add(1)
			if number(args["timeoutMinutes"]) != 10080 {
				t.Errorf("personal plan timeout = %v", args["timeoutMinutes"])
			}
			for _, key := range []string{"imageUrl", "imageUrls", "images", "imageOverrides", "versionId"} {
				if _, present := args[key]; present {
					t.Errorf("case-only plan sent %s", key)
				}
			}
			if args["project"] != "P2" || fmt.Sprint(args["deviceCodes"]) != "["+personalCode+"]" || args["restartDeviceBeforeTest"] != false || args["autoCommitBug"] != false || fmt.Sprint(args["cases"]) != "[map[caseCode:TC-1 times:2]]" {
				t.Error("unsafe plan")
			}
			return object{"success": true, "name": "DeckLab-sample", "taskId": 91, "caseCount": 1}
		case "getTaskOverview":
			if number(args["taskId"]) != 91 {
				t.Error("wrong plan")
			}
			row := exampleOverview(int(started.Load()) * 2)
			row["config"].(object)["projectCode"] = "P2"
			row["config"].(object)["images"] = []object{}
			if oldTimeout.Load() {
				row["config"].(object)["timeoutMinutes"] = 60
			}
			return row
		case "startTestPlan":
			started.Add(1)
			return "drop"
		case "getTestJobLog":
			if args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase || number(args["round"]) != 2 || args["logScope"] != "CASE" {
				t.Error("unscoped log read")
			}
			return object{"lines": []object{{"caseCode": "TC-1", "round": 2, "text": "log line"}}, "hasMore": false}
		}
		t.Error("unexpected tool", name)
		return nil
	})
	cfg := object{"mode": "personal", "mcp_token": p.token, "api_url": p.origin, "node_id": "pc-example", "slots": object{"3": "SAMPLE"}}
	m, e := p.personalMapping(ctx, cfg, "SAMPLE")
	if e != nil || m.Code != personalCode || m.DeviceState != "idle" {
		t.Fatal(e)
	}
	if e := p.Match(ctx, m, "SAMPLE", "1-1", false); e != nil {
		t.Fatal(e)
	}
	if e := p.Match(ctx, m, "OTHER", "1-1", false); e == nil {
		t.Fatal("wrong board")
	}
	cfg["paused_slots"] = []any{"3"}
	if _, e := p.personalMapping(ctx, cfg, "SAMPLE"); e == nil {
		t.Fatal("paused")
	}
	// No case list has been fetched. The stable reference must work even
	// after a restart, while an ID without a hint must not guess a code.
	key := caseKey{p.fingerprint, 18}
	caseHints.Lock()
	delete(caseHints.codes, key)
	caseHints.Unlock()
	if _, err := p.Detail(ctx, 18); err == nil {
		t.Fatal("guessed a cold numeric ID")
	}
	if _, err := p.DetailWithCode(ctx, 19, "TC-1"); err == nil {
		t.Fatal("accepted a different ID for the same code")
	}
	q := url.Values{"view": {"detail"}, "id": {"18"}, "case_code": {"TC-1"}}
	if got, err := p.Browse(ctx, q); err != nil || got["case"].(object)["code"] != "TC-1" {
		t.Fatal("cold detail", err)
	}
	for _, codes := range [][]string{{""}, {" TC-1"}, {"TC-1", "TC-1"}, {"bad\ncode"}, {strings.Repeat("x", 101)}} {
		q["case_code"] = codes
		if _, err := p.Browse(ctx, q); err == nil {
			t.Fatal("invalid code accepted", codes)
		}
	}
	if _, e := p.Browse(ctx, url.Values{}); e != nil {
		t.Fatal(e)
	}
	detail, e := p.Detail(ctx, 18)
	if e != nil || detail["runnable"] != true || strings.Contains(fmt.Sprint(detail), "hidden") {
		t.Fatal("case", e)
	}
	plan := Plan{Name: "DeckLab-sample", CaseCode: "TC-1", ScriptSHA256: str(detail["script_sha256"]), Code: m.Code, CaseID: 18, Rounds: 2}
	// A stale directory hint can never replace a code pinned at review.
	caseHints.Lock()
	caseHints.codes[key] = "OTHER"
	caseHints.Unlock()
	t.Cleanup(func() {
		caseHints.Lock()
		delete(caseHints.codes, key)
		caseHints.Unlock()
	})
	plan.Project = p.DefaultProject(ctx, m, detail)
	if plan.Project != "P2" || plan.CheckProject(detail) != nil || (Plan{Project: "P1"}).CheckProject(detail) != nil {
		t.Fatal("missing exact model default or explicit project choice")
	}
	plan.ID, e = p.Create(ctx, &plan)
	if e != nil || plan.ID != 91 {
		t.Fatal(e)
	}
	oldTimeout.Store(true)
	if _, _, e := p.Verify(ctx, plan, false); e == nil {
		t.Fatal("accepted shortened personal plan")
	}
	oldTimeout.Store(false)
	id, _, e := p.Verify(ctx, plan, false)
	if e != nil || id != remoteCase {
		t.Fatal(e)
	}
	if e = p.Start(ctx, plan.ID); e != nil || started.Load() != 1 || created.Load() != 1 {
		t.Fatal("write replayed or not reconciled", e)
	}
	oldTimeout.Store(true)
	if _, state, err := p.Verify(ctx, plan, true); err != nil || state != 2 {
		t.Fatal("cannot reconcile an older personal plan", err)
	}
	rounds, e := p.Records(ctx, plan, id)
	if e != nil || len(rounds) != 2 || rounds[1]["status"] != "passed" {
		t.Fatal("records", e)
	}
	logs, more, e := p.Logs(ctx, rounds[1]["job_id"], rounds[1]["task_case_id"], 2, "TC-1")
	if e != nil || more || fmt.Sprint(logs) != "[log line]" {
		t.Fatal(e)
	}
}

func TestPersonalVisualDefinition(t *testing.T) {
	ctx := t.Context()
	var revision atomic.Int32
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "getTaskOverview":
			return exampleOverview(0)
		case "getCase":
			if args["caseCode"] != "TC-1" {
				t.Error("unexpected case")
			}
			steps := []object{{"stepInfo": "Open search", "expectedResult": "Ready"}, {"stepInfo": "Clear", "expectedResult": "Empty"}}
			// Visual automation is defined by the ordered steps, not the
			// script implementation flags or a draft undergoing review.
			info := object{"caseId": 18, "caseCode": "TC-1", "caseName": "Search", "reviewStatus": 2,
				"executionMode": "ai_visual", "testPreCondition": "Desktop", "steps": steps}
			switch revision.Load() {
			case 1:
				steps[0], steps[1] = steps[1], steps[0]
			case 2:
				steps[1]["expectedResult"] = "Different"
			case 3:
				info["testPreCondition"] = "Different"
			case 4:
				steps[0]["stepInfo"] = "  "
			case 5:
				steps[1]["expectedResult"] = nil
			case 6:
				info["steps"] = []object{}
			case 7:
				info["testPreCondition"] = "\n "
			case 8:
				info["reviewStatus"] = 1
			case 9:
				info["executionMode"] = "other"
			}
			return object{"caseInfo": info, "pendingDraft": "omitted"}
		default:
			t.Errorf("visual case must not fetch a script or start a plan here: %s", name)
			return nil
		}
	})
	item, err := p.personalDetail(ctx, 18, "TC-1")
	digest := str(item["visual_sha256"])
	if err != nil || item["runnable"] != true || item["target"] != "desktop" || len(digest) != 64 || item["script_sha256"] != nil {
		t.Fatalf("visual detail %v: %v", item, err)
	}
	plan := Plan{ID: 91, Name: "DeckLab-sample", CaseID: 18, CaseCode: "TC-1", Code: personalCode, Rounds: 2, VisualSHA256: digest}
	if got, _, err := p.Verify(ctx, plan, false); err != nil || got != remoteCase {
		t.Fatalf("verify visual plan: %v", err)
	}
	for _, altered := range []Plan{
		{ID: 91, Name: plan.Name, CaseID: 18, CaseCode: "TC-1", Code: personalCode, Rounds: 2, ScriptSHA256: digest},
		{ID: 91, Name: plan.Name, CaseID: 18, CaseCode: "TC-1", Code: personalCode, Rounds: 2, ScriptSHA256: digest, VisualSHA256: digest},
	} {
		if _, _, err := p.Verify(ctx, altered, false); err == nil {
			t.Error("accepted script digest for a visual plan")
		}
	}
	for i := int32(1); i <= 9; i++ {
		revision.Store(i)
		item, err := p.personalDetail(ctx, 18, "TC-1")
		if err != nil || item["runnable"] != (i <= 3) || i > 3 && item["visual_sha256"] != nil {
			t.Fatalf("revision %d: %v %v", i, item, err)
		}
		if _, _, err := p.Verify(ctx, plan, false); err == nil {
			t.Errorf("started changed definition %d", i)
		}
	}
}

func TestPersonalVisualInconclusiveAndEvidence(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		row := exampleOverview(2)
		item := row["cases"].([]object)[0]
		item["status"], item["times"], item["totalRounds"] = 6, 1, 1
		item["result"] = "等待板子重启后重连桌面超时 (private detail)"
		return row
	})
	plan := Plan{Name: "DeckLab-sample", Code: personalCode, CaseCode: "TC-1", ID: 91, Rounds: 1, VisualSHA256: strings.Repeat("a", 64)}
	rounds, e := p.Records(t.Context(), plan, remoteCase)
	if e != nil || len(rounds) != 1 || rounds[0]["status"] != "uncertain" || !strings.Contains(str(rounds[0]["reason"]), "NA/NT") {
		t.Fatalf("NA must not pass: %v %v", rounds, e)
	}
	if reason := str(rounds[0]["reason"]); !strings.Contains(reason, "桌面重连超时") || strings.Contains(reason, "private detail") || strings.Contains(reason, "重启") {
		t.Fatalf("unexpected failure category %q", reason)
	}
	result := object{"platform_task_id": json.Number("91"), "personal": true, "execution_mode": "ai_visual", "platform_origin": p.Fingerprint()}
	if got := p.VisualPlanURL(result); got != p.origin+"/task/taskdetail?id=91" {
		t.Fatalf("unexpected plan link %s", got)
	}
	delete(result, "execution_mode")
	if p.ReceiptPlanURL(result) != p.origin+"/task/taskdetail?id=91" || p.VisualPlanURL(result) != "" {
		t.Error("a script needs a plan link without visual access")
	}
	result["execution_mode"] = "ai_visual"
	result["platform_origin"] = "other"
	if p.VisualPlanURL(result) != "" || p.ReceiptPlanURL(result) != "" {
		t.Error("sent an old plan ID to another site")
	}
}

func TestPersonalVisualLiveRoundAndLogInterval(t *testing.T) {
	const start, end = "2026-01-01 09:00:00", "2026-01-01 09:01:36"
	begin := object{"caseCode": "TC-1", "round": 2, "time": start, "text": "[TC-1] 开始执行第 2 轮"}
	done := object{"caseCode": "TC-1", "round": 2, "time": end, "text": "[TC-1] 第 2 轮完成，result=PASS"}
	m := &Mapping{Code: personalCode, serial: "SAMPLE"}
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "getTaskOverview":
			return exampleOverview(1)
		case "getTestJobLog":
			if args["jobId"] != "91_1" || number(args["round"]) != 2 || number(args["caseOnlyId"]) != remoteCase || args["logScope"] != "CASE" {
				t.Error("wrong round scope")
			}
			return object{"lines": []object{begin, done}, "hasMore": false}
		}
		t.Errorf("unexpected tool %q", name)
		return nil
	})
	result := object{"platform_task_id": json.Number("91"), "personal": true, "execution_mode": "ai_visual", "platform_origin": p.Fingerprint(),
		"platform_device": personalCode, "platform_plan": "DeckLab-sample", "case_code": "TC-1"}
	ctx := t.Context()
	for _, bad := range []struct {
		key   string
		value any
	}{
		{"platform_origin", "other"}, {"platform_device", "pc-elsewhere:3"}, {"platform_plan", "DeckLab-other"},
		{"case_code", "TC-2"}, {"platform_task_id", json.Number("92")}, {"execution_mode", "script"},
	} {
		save := result[bad.key]
		result[bad.key] = bad.value
		if _, err := p.LiveVisualRound(ctx, result, "sample", m, 2, 2); err == nil {
			t.Errorf("accepted mismatched %s", bad.key)
		}
		result[bad.key] = save
	}
	if _, err := p.LiveVisualRound(ctx, result, "sample", m, 2, 3); err == nil {
		t.Error("accepted round outside plan")
	}
	row, err := p.LiveVisualRound(ctx, result, "sample", m, 2, 2)
	if err != nil || row["status"] != "pending" || row["task_case_id"] != remoteCase {
		t.Fatalf("missing live identity %v %v", row, err)
	}
	logs, more, err := p.VisualLogs(ctx, row, 2, "TC-1")
	if err != nil || more || len(logs) != 2 || logs[0] != start+" "+str(begin["text"]) || row["status"] != "pending" || row["ended_at"] != nil {
		t.Fatalf("premature verdict or lost timestamps %v %v %v", row, logs, err)
	}
	row["status"], row["round"] = "uncertain", json.Number("2")
	if _, _, err := p.VisualLogs(ctx, row, 2, "TC-1"); err != nil || row["started_at"] != start || row["ended_at"] != end || row["status"] != "uncertain" {
		t.Errorf("wrong archival interval or verdict %v %v", row, err)
	}
	if lines, _, err := p.Logs(ctx, "91_1", remoteCase, 2, "TC-1"); err != nil || len(lines) != 2 || lines[0] != begin["text"] {
		t.Error("script log format changed")
	}
	for _, tc := range []struct {
		lines        []object
		more, reject bool
	}{
		{[]object{begin}, false, false},
		{[]object{done, begin}, false, false},
		{[]object{begin, begin, done}, false, false},
		{[]object{begin, done}, true, false},
		{[]object{begin, {"caseCode": "TC-1", "round": 2, "time": "12:00", "text": done["text"]}}, false, false},
		{[]object{begin, {"caseCode": "TC-1", "round": 2, "time": "2025-12-31 12:00:00", "text": done["text"]}}, false, false},
		{[]object{begin, {"caseCode": "TC-1", "round": 1, "time": end, "text": done["text"]}}, false, true},
		{[]object{begin, {"caseCode": "TC-2", "round": 2, "time": end, "text": done["text"]}}, false, true},
	} {
		f := personalFixture(t, func(string, object) any { return object{"lines": tc.lines, "hasMore": tc.more} })
		r := object{"job_id": "91_1", "task_case_id": remoteCase, "round": 2, "status": "failed"}
		if _, _, err := f.VisualLogs(ctx, r, 2, "TC-1"); (err != nil) != tc.reject || r["started_at"] != nil || r["ended_at"] != nil {
			t.Errorf("unsafe interval %v %v", r, err)
		}
	}
}

func TestPersonalPlanRequiresNoImages(t *testing.T) {
	const url = "https://example.test/os.zip"
	images := []object{{"imageUrl": "https://example.test/nor.zip", "overrides": nil}, {"imageUrl": url, "overrides": []object{}}}
	for _, test := range []struct {
		name   string
		fields object
		allow  bool
	}{
		{"absent", object{}, true},
		{"legacy", object{"imageUrl": "", "versionName": nil}, true},
		{"null", object{"images": nil, "imageUrl": nil}, true},
		{"empty", object{"images": []object{}, "imageUrls": []string{}, "imageOverrides": nil}, true},
		{"single", object{"images": images[1:]}, false},
		{"two", object{"images": images, "imageUrl": ""}, false},
		{"legacy-conflict", object{"images": []object{}, "imageUrl": url}, false},
		{"list", object{"imageUrls": []string{url}}, false},
		{"replacement", object{"imageOverrides": []object{{"image": url}}}, false},
		{"version", object{"versionName": "candidate"}, false},
		{"version-id", object{"versionId": 42}, false},
		{"blank-entry", object{"images": []object{{}}}, false},
		{"wrong-type", object{"images": ""}, false},
		{"wrong-list", object{"imageUrls": object{}}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan := Plan{Name: "DeckLab-sample", Code: personalCode, CaseCode: "TC-1", Rounds: 2, ID: 91}
			for _, state := range []int{0, 2} {
				if state == 0 && test.allow {
					// TestPersonalPlanAndLog covers the full pre-start case review.
					continue
				}
				p := personalFixture(t, func(name string, _ object) any {
					if name != "getTaskOverview" {
						t.Errorf("unexpected mutation or lookup: %s", name)
					}
					row := exampleOverview(state)
					for key, value := range test.fields {
						row["config"].(object)[key] = value
					}
					return row
				})
				id, _, err := p.Verify(t.Context(), plan, state != 0)
				if (err == nil) != test.allow || test.allow && id != remoteCase {
					t.Errorf("verify state=%d id=%d err=%v", state, id, err)
				}
				if state == 2 {
					if _, err := p.Records(t.Context(), plan, remoteCase); (err == nil) != test.allow {
						t.Errorf("receipt err=%v", err)
					}
				}
			}
		})
	}
}

func TestPersonalConnectionBeforeTools(t *testing.T) {
	for _, status := range []int{0, 401, 403, 503} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var count atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Method string }
				if json.NewDecoder(r.Body).Decode(&req) != nil || req.Method != "initialize" {
					t.Error("unexpected request before session established")
				}
				count.Add(1)
				http.Error(w, "private upstream message", status)
			}))
			defer srv.Close()
			p, err := NewPersonal(srv.URL, "personal-test")
			if err != nil {
				t.Fatal(err)
			}
			// Leave the fixture certificate untrusted in the TLS failure case.
			var requests int32
			if status != 0 {
				p.client.Transport = srv.Client().Transport
				requests = 1
			}
			_, err = p.listPersonalCases(t.Context(), 1, "", "", "")
			want := "无法连接 TitanX MCP，请检查工位网络和 TitanX 服务地址"
			if status == 401 || status == 403 {
				want = fmt.Sprintf("TitanX MCP 返回 HTTP %d，请检查个人密钥和权限", status)
			}
			if e, ok := err.(*Error); !ok || e.Status != 502 || e.Message != want || count.Load() != requests {
				t.Fatal(err, count.Load())
			}
		})
	}
}

func TestPersonalBoundaries(t *testing.T) {
	for _, reply := range []string{"denied", "hidden", "drop", "redirect"} {
		t.Run(reply, func(t *testing.T) {
			var count atomic.Int32
			p := personalFixture(t, func(string, object) any { count.Add(1); return reply })
			_, e := p.Create(t.Context(), &Plan{Name: "sample", Code: personalCode, CaseCode: "TC-1", Rounds: 1})
			if e == nil || strings.Contains(e.Error(), "hidden") || strings.Contains(e.Error(), p.token) || count.Load() != 1 || reply == "denied" && !strings.Contains(e.Error(), "401") {
				t.Fatal(e, count.Load())
			}
			if reply == "drop" && e.Error() != "未能确认 TitanX MCP 调用结果，请核对平台原记录" {
				t.Fatal(e)
			}
		})
	}
	for _, test := range []string{"wrong-device", "extra-case", "changed-image", "partial", "failed", "cancelled"} {
		t.Run(test, func(t *testing.T) {
			p := personalFixture(t, func(string, object) any {
				row := exampleOverview(2)
				item := row["cases"].([]object)[0]
				switch test {
				case "wrong-device":
					row["jobs"].([]object)[0]["deviceCode"] = "pc-other:3"
				case "extra-case":
					row["caseTotal"] = 2
				case "changed-image":
					row["config"].(object)["imageUrl"] = "image"
				case "partial":
					item["totalRounds"] = 1
				case "failed":
					item["failedRounds"] = []int{2}
				case "cancelled":
					item["status"] = -6
				}
				return row
			})
			plan := Plan{Name: "DeckLab-sample", Code: personalCode, CaseCode: "TC-1", Rounds: 2, ID: 91}
			rounds, e := p.Records(t.Context(), plan, remoteCase)
			switch test {
			case "partial", "failed", "cancelled":
				if e != nil || rounds[0]["status"] != "uncertain" || test == "failed" && rounds[1]["status"] != "failed" {
					t.Fatal(e, rounds)
				}
			default:
				if e == nil {
					t.Fatal("accepted mismatched plan")
				}
			}
		})
	}
}

func TestWirelessCredentialsFilteredBeforeRoundLogClipping(t *testing.T) {
	line := "fixture marker " + strings.Repeat("-", 8200) + "nmcli device wifi connect sample password example"
	p := personalFixture(t, func(name string, args object) any {
		if name == "getTaskOverview" {
			return exampleOverview(1)
		}
		if name != "getTestJobLog" {
			t.Error("unexpected log query")
		}
		return object{"lines": []object{
			{"caseCode": "TC-1", "round": 1, "time": "09:00", "text": line},
			{"caseCode": "TC-1", "round": 1, "time": "09:01", "text": "next step"},
		}, "hasMore": false}
	})
	{
		lines, _, e := p.Logs(t.Context(), "91_1", 3, 1, "TC-1")
		if e != nil || len(lines) != 2 || lines[0] != stationshell.HiddenWirelessCommand || lines[1] != "next step" {
			t.Fatal("wrong redaction or lost adjacent log", e)
		}
	}
	q := url.Values{"plan_id": {"91"}, "round": {"1"}, "task_case_id": {fmt.Sprint(remoteCase)}}
	data, e := p.PersonalHistory(t.Context(), &Mapping{Code: personalCode, serial: "SAMPLE"}, q)
	if e != nil || fmt.Sprint(data["logs"]) != "[09:00 "+stationshell.HiddenWirelessCommand+" 09:01 next step]" {
		t.Fatal("unexpected history projection", e)
	}
}

func TestPersonalHistoryScope(t *testing.T) {
	var reads atomic.Int32
	p := personalFixture(t, func(name string, args object) any {
		if name == "getTaskOverview" {
			return exampleOverview(1)
		}
		reads.Add(1)
		if name != "getTestJobLog" || args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase || args["logScope"] != "CASE" || number(args["round"]) != 1 || number(args["order"]) != 1 {
			t.Error("wrong log scope")
		}
		return object{"lines": []object{{"time": "12:30", "caseCode": "TC-1", "round": 1, "text": "output"}}, "nextCursor": remoteCase, "hasMore": true}
	})
	q := url.Values{"plan_id": {"91"}, "round": {"1"}, "task_case_id": {"9007199254740993"}}
	m := &Mapping{Code: "pc-other:3", serial: "SAMPLE"}
	if _, e := p.PersonalHistory(t.Context(), m, q); e == nil {
		t.Error("wrong board")
	}
	m.Code = personalCode
	q.Set("round", "3")
	if _, e := p.PersonalHistory(t.Context(), m, q); e == nil {
		t.Error("wrong round")
	}
	q.Set("round", "1")
	data, e := p.PersonalHistory(t.Context(), m, q)
	if e != nil || reads.Load() != 1 || data["cursor"] != "9007199254740993" || data["running"] != true ||
		data["plan_url"] != p.origin+"/task/taskdetail?id=91" || fmt.Sprint(data["logs"]) != "[12:30 output]" {
		t.Fatal(e, data)
	}
}

func scriptFixture(body string) object {
	return object{"found": true, "engine": "shell", "caseCode": "TC-1", "content": body, "contentSha": fmt.Sprintf("%x", sha256.Sum256([]byte(body)))}
}

func TestPersonalScriptTarget(t *testing.T) {
	for body, want := range map[string]string{
		"\ufeff# @case.target PC\r\n":                     "pc",
		"# @case.target board\n# @case.target pc":         "board",
		strings.Repeat("\n", 19) + "  #@case.target pc  ": "pc",
		strings.Repeat("\n", 20) + "# @case.target pc":    "board",
		"echo sample": "board",
	} {
		doc := scriptFixture(body)
		if got, digest := scriptTarget(doc, "TC-1"); got != want || digest == "" {
			t.Fatal("target", got, want)
		}
		doc["content"] = "different"
		if got, _ := scriptTarget(doc, "TC-1"); got != "unverified" {
			t.Fatal("changed script accepted")
		}
	}
}

func TestPersonalJobBanners(t *testing.T) {
	for _, tc := range []struct {
		code    string
		round   any
		allowed bool
	}{
		{"TC-1", nil, true}, {"OTHER", nil, false}, {"TC-1", 1, false},
	} {
		p := personalFixture(t, func(name string, args object) any {
			if name == "getTaskOverview" {
				return exampleOverview(1)
			}
			if name != "getTestJobLog" || args["logScope"] != "JOB" || args["jobId"] != "91_1" {
				t.Error("wrong job request")
			}
			return object{"lines": []object{{"text": "starting"}, {"caseCode": tc.code, "round": tc.round, "text": "channel selected"}}}
		})
		m := &Mapping{Code: personalCode, serial: "SAMPLE"}
		page, e := p.PersonalHistory(t.Context(), m, url.Values{"plan_id": {"91"}})
		if (e == nil) != tc.allowed || e == nil && len(page["logs"].([]string)) != 2 {
			t.Fatal(tc, e)
		}
	}
}

// Shortcuts for tests of completed plans and the first log page.
func (p *Platform) Results(ctx context.Context, plan Plan, remote int64) (PlanResult, error) {
	return p.TerminalResults(ctx, plan, remote, 2)
}

func (p *Platform) Records(ctx context.Context, plan Plan, remote int64) ([]object, error) {
	result, err := p.Results(ctx, plan, remote)
	return result.Rounds, err
}

func (p *Platform) Logs(ctx context.Context, job, taskCase any, round int, code string) ([]string, bool, error) {
	lines, limited, _, err := p.PersonalLogPage(ctx, job, taskCase, round, code, nil, "")
	return lines, limited, err
}
