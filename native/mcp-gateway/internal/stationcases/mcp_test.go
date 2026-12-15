package stationcases

import (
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
)

// Match the deployed transport: JSON initialize, 202 notification, SSE tool
// result containing JSON text (including large numeric task and case keys).
func personalFixture(t *testing.T, run func(string, object) any) *Platform {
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
	p := personalFixture(t, func(name string, args object) any {
		switch name {
		case "listPersonalDevices":
			return []object{{"deviceCode": personalCode, "boardSn": "SAMPLE", "state": "idle", "online": true}}
		case "listCases":
			return object{"pageNo": 1, "total": 1, "list": []object{{"caseId": 18, "caseCode": "TC-1", "caseName": "case", "executionMode": "script"}}}
		case "getCase":
			if args["caseCode"] != "TC-1" {
				t.Error("case id lookup")
			}
			return object{"caseInfo": object{"caseId": 18, "caseName": "case", "caseCode": "TC-1", "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2, "steps": []object{{"stepInfo": "step", "expectedResult": "ok"}}}, "pendingDraft": "hidden"}
		case "getCaseScript":
			return scriptFixture("echo test")
		case "createTestPlan":
			created.Add(1)
			if fmt.Sprint(args["deviceCodes"]) != "["+personalCode+"]" || args["imageUrl"] != nil || args["restartDeviceBeforeTest"] != false || args["autoCommitBug"] != false || fmt.Sprint(args["cases"]) != "[map[caseCode:TC-1 times:2]]" {
				t.Error("unsafe plan")
			}
			return object{"success": true, "name": "DeckLab-sample", "taskId": 91, "caseCount": 1}
		case "getTaskOverview":
			if number(args["taskId"]) != 91 {
				t.Error("wrong plan")
			}
			return exampleOverview(int(started.Load()) * 2)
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
	if e != nil || m.Code != personalCode {
		t.Fatal(e)
	}
	if _, delegated, e := p.Match(ctx, m, "SAMPLE", "1-1"); e != nil || !delegated {
		t.Fatal(e)
	}
	if _, _, e := p.Match(ctx, m, "OTHER", "1-1"); e == nil {
		t.Fatal("wrong board")
	}
	cfg["paused_slots"] = []any{"3"}
	if _, e := p.personalMapping(ctx, cfg, "SAMPLE"); e == nil {
		t.Fatal("paused")
	}
	if _, e := p.Browse(ctx, url.Values{}); e != nil {
		t.Fatal(e)
	}
	detail, e := p.Detail(ctx, 18)
	if e != nil || detail["runnable"] != true || strings.Contains(fmt.Sprint(detail), "hidden") {
		t.Fatal("case", e)
	}
	plan := Plan{Name: "DeckLab-sample", CaseCode: "TC-1", ScriptSHA256: str(detail["script_sha256"]), Code: m.Code, CaseID: 18, Rounds: 2}
	plan.ID, e = p.Create(ctx, plan, "")
	if e != nil || plan.ID != 91 {
		t.Fatal(e)
	}
	id, _, e := p.Verify(ctx, plan, false)
	if e != nil || id != remoteCase {
		t.Fatal(e)
	}
	if e = p.Start(ctx, plan.ID); e != nil || started.Load() != 1 || created.Load() != 1 {
		t.Fatal("write replayed or not reconciled", e)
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

func TestPersonalBoundaries(t *testing.T) {
	for _, reply := range []string{"denied", "hidden", "drop", "redirect"} {
		t.Run(reply, func(t *testing.T) {
			var count atomic.Int32
			p := personalFixture(t, func(string, object) any { count.Add(1); return reply })
			_, e := p.Create(t.Context(), Plan{Name: "sample", Code: personalCode, CaseCode: "TC-1", Rounds: 1}, "")
			if e == nil || strings.Contains(e.Error(), "hidden") || strings.Contains(e.Error(), p.token) || count.Load() != 1 || reply == "denied" && !strings.Contains(e.Error(), "401") {
				t.Fatal(e, count.Load())
			}
			if _, e := p.request(t.Context(), "/test", nil); e == nil {
				t.Fatal("legacy fallback")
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
	if e != nil || reads.Load() != 1 || data["cursor"] != "9007199254740993" || data["running"] != true || fmt.Sprint(data["logs"]) != "[12:30 output]" {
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
