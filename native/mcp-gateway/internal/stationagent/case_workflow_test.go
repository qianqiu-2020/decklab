//go:build decklab_registry_slice

package stationagent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationapi"
)

const testScriptID = "shell-010101010101010101010101"

func workspace(t *testing.T, next http.HandlerFunc) (*CaseWorkspace, Object) {
	t.Helper()
	board := Object{"key": "test-device", "serial": "test-sn", "connection_id": "test-link", "alive": true}
	directory := Object{"devices": []Object{board}}
	session := stationapi.PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/devices" {
			json.NewEncoder(w).Encode(directory)
			return
		}
		next(w, r)
	}), false, "")
	return &CaseWorkspace{Session: session, Board: stationapi.Attachment{Key: "test-device", Serial: "test-sn", Connection: "test-link"}}, directory
}

func caseCall(name string, args Object) Object {
	return Object{"id": NewID(), "type": "function", "function": Object{"name": name, "arguments": jsonText(args)}}
}

func TestAgentCaseApprovalAndHistory(t *testing.T) {
	for _, scenario := range []string{"approved", "declined", "stale", "degraded", "lost", "forbidden"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			c, chat, id := testChat(t, "web")
			writes := 0
			api, dir := workspace(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/api/board-test-cases" {
					t.Fatal(r.URL)
				}
				writes++
				var args Object
				if json.NewDecoder(r.Body).Decode(&args) != nil || args["name"] != "test-case" || args["script"] != "echo private-script" ||
					args["reason"] != nil || args["approval_id"] != nil {
					t.Fatal("script mutation did not match confirmation")
				}
				if scenario == "lost" {
					panic(http.ErrAbortHandler)
				}
				args["id"], args["revision"], args["kind"] = testScriptID, 1, "shell"
				json.NewEncoder(w).Encode(Object{"case": args})
			})
			var calls atomic.Int32
			m := simulatedModel(t, func(w http.ResponseWriter, d Object) {
				if strings.Contains(jsonText(d["tools"]), "run_board_command") || strings.Contains(jsonText(d["tools"]), "self_review_team_test_case") {
					t.Error("unrelated permissions")
				}
				switch calls.Add(1) {
				case 1:
					args := Object{"name": "test-case", "script": "echo private-script", "target": "board", "timeout": 10, "reason": "local check"}
					call := caseCall("save_local_test_case", args)
					if scenario == "forbidden" {
						call = caseCall("run_board_command", Object{})
					}
					fmt.Fprintf(w, "{\"choices\":[{\"message\":{\"content\":\"\",\"tool_calls\":[%s]}}]}", jsonText(call))
				case 2:
					messages := objects(d["messages"])
					if scenario == "lost" && !strings.Contains(str(messages[len(messages)-1]["content"]), "unknown") {
						t.Error("lost outcome")
					}
					fmt.Fprint(w, `{"choices":[{"message":{"content":"done"}}]}`)
				default:
					t.Error("repeated model request")
				}
			})
			turn, e := m.Start(ctx, TurnOptions{TurnID: id, Message: "create", Chats: c, Cases: api, ConnectionID: api.Board.Connection})
			if e != nil {
				t.Fatal(e)
			}
			reg := &BrowserTurns{}
			defer reg.Close()
			state, e := reg.Start(turn, "web", func(v Object, code int) Object {
				if e := c.Finish(ctx, id, v, code); e != nil {
					t.Error(e)
				}
				return v
			})
			if e != nil {
				t.Fatal(e)
			}
			token := str(state["browser_token"])
			advance := func(n int, proof string, decline bool) (Object, int, error) {
				method := "model"
				if n%2 == 1 {
					method = "tools/call"
				}
				return reg.AdvanceBrowser(ctx, id, "web", token, method, n, true, proof, decline)
			}
			data, status, e := advance(0, "", false)
			if e != nil || status != 200 || writes != 0 || data["allow_case_tools"] != true {
				t.Fatal(status, e)
			}
			approval := obj(data["case_approval"])
			if scenario == "forbidden" {
				if approval != nil {
					t.Fatal("unauthorized action prompted")
				}
				_, status, _ := advance(1, "", false)
				if status != 502 || writes != 0 {
					t.Fatal(status)
				}
				return
			}
			proof := str(approval["approval_id"])
			if proof == "" || obj(approval["arguments"])["script"] != "echo private-script" || approval["serial"] != api.Board.Serial ||
				jsonText(reg.Resume(id, "web")["case_approval"]) != jsonText(approval) {
				t.Fatal("missing original approval")
			}
			if _, _, e := reg.Advance(ctx, id, "web", token, "tools/call", 1); e == nil {
				t.Fatal("omitted case mode")
			}
			for _, wrong := range []string{"", NewID()} {
				if _, code, _ := advance(1, wrong, false); code != 409 || writes != 0 {
					t.Fatal("wrong confirmation accepted")
				}
			}
			if scenario == "stale" {
				objects(dir["devices"])[0]["connection_id"] = "another"
			}
			if scenario == "degraded" {
				dir["registry_degraded"] = true
			}
			decline := scenario == "declined"
			for range 2 {
				if _, code, e := advance(1, proof, decline); e != nil || code != 200 {
					t.Fatal(code, e)
				}
			}
			if _, code, _ := advance(1, proof, !decline); code != 409 {
				t.Fatal("changed decision on replay")
			}
			expected := 0
			if scenario == "approved" || scenario == "lost" {
				expected = 1
			}
			if writes != expected || (scenario == "lost") != api.uncertain {
				t.Fatalf("writes %d, uncertain %t", writes, api.uncertain)
			}
			if !decline {
				live, e := c.Turn(ctx, chat, id)
				if e != nil || live["state"] != "running" || strings.Contains(jsonText(live), "private-script") {
					t.Fatal("live trace")
				}
				if _, code, e := advance(2, "", false); code != 200 || e != nil {
					t.Fatal(code, e)
				}
			}
			archived, e := c.Turn(ctx, chat, id)
			txt := jsonText(archived)
			if e != nil || strings.Contains(txt, "private-script") || strings.Contains(txt, proof) || strings.Contains(txt, token) ||
				!strings.Contains(txt, "save_local_test_case") || scenario == "approved" && !strings.Contains(txt, testScriptID) ||
				scenario == "declined" && !strings.Contains(txt, "not-issued") || scenario == "lost" && !strings.Contains(txt, "unknown") {
				t.Fatal("missing or sensitive trace", txt)
			}
		})
	}
}

func TestCaseChatResumeDoesNotInsert(t *testing.T) {
	ctx := t.Context()
	c, chat, id := testChat(t, "web")
	now5 := now() - int64(5*time.Minute/time.Millisecond)
	if _, err := c.db.Exec("UPDATE turns SET request_fingerprint=?,started=? WHERE id=?", CaseTurnPrefix+"test", now5, id); err != nil {
		t.Fatal(err)
	}
	turn, err := c.Turn(ctx, chat, id)
	if err != nil || turn["allow_case_tools"] != true || turn["state"] != "running" || turnState("running", now5, "") != "interrupted" {
		t.Fatal(turn, err)
	}
	list, err := c.List(ctx, "", "", "", "web")
	if err != nil || objects(list["chats"])[0]["state"] != "running" {
		t.Fatal(list, err)
	}
	d := Object{"chat_id": chat, "turn_id": id, "source": "web", "board": "sample:actor", "message": "inspect", "request_fingerprint": CaseTurnPrefix + "test", "resume_only": true}
	if prior, _, e := c.Start(ctx, d); e != nil || prior["id"] != id {
		t.Fatal("cannot resume", e)
	}
	d["chat_id"], d["turn_id"] = NewID(), NewID()
	if _, _, e := c.Start(ctx, d); !statusIs(e, 404) {
		t.Fatal("created missing turn")
	}
	if _, e := c.Turn(ctx, str(d["chat_id"]), str(d["turn_id"])); e == nil {
		t.Fatal("inserted new chat")
	}
}

func TestCaseAssistantLocalPreviewAndPublish(t *testing.T) {
	ctx := t.Context()
	const source = "#!/bin/sh\necho '##CASE_RESULT##'\n"
	const taskID = "11223344556677889900aabb"
	const device = "pc-00000000-0000-0000-0000-000000000000:1"
	const caseCode = "EXAMPLE_0001"
	const verify = "aabb1122-1122-3344-5566-123456789abc"
	revision := 1
	submitted := []string{}
	var job, submission, syncStatus string
	api, _ := workspace(t, func(w http.ResponseWriter, r *http.Request) {
		enc := json.NewEncoder(w)
		q := r.URL.Query()
		var body Object
		if r.Method == "POST" {
			if json.NewDecoder(r.Body).Decode(&body) != nil {
				t.Fatal("invalid post")
			}
		}
		switch r.URL.Path {
		case "/api/board-test-cases":
			if body != nil {
				t.Fatal("unexpected edit")
			}
			enc.Encode(Object{"cases": []Object{{"id": testScriptID, "kind": "shell", "target": "board", "name": "local", "script": source, "revision": revision}}})
		case "/api/case-plans":
			reply := picked(body, "key", "serial", "connection_id")
			if reply["serial"] != "test-sn" || reply["connection_id"] != "test-link" {
				t.Fatal("wrong board")
			}
			if body["action"] == "preview" {
				reply["steps"] = []Object{{"kind": "shell", "case_id": testScriptID, "revision": revision}}
				reply["writes_disk"], reply["review"] = false, "fixture"
			} else {
				if body["action"] != "start" || body["review"] != "fixture" || obj(body["plan"])["name"] != "try" || body["confirm_flash"] == true {
					t.Fatal("unreviewed plan")
				}
				job = str(body["request_id"])
				submitted = append(submitted, "start")
				reply["task_id"], reply["request_id"] = taskID, job
			}
			enc.Encode(reply)
		case "/api/task":
			enc.Encode(Object{"task": Object{"id": taskID, "request_id": job, "kind": "case-plan", "state": "failed", "outcome": "observed",
				"targets": []Object{{"serial": "test-sn", "connection_id": "test-link"}}, "board_targets": []string{"test-sn"},
				"result": Object{"report": []Object{{"step": 1, "state": "failed", "output": "private-receipt", "attempts": []Object{{"task_id": taskID, "outcome": "observed", "exit_code": 2, "input": "private-receipt"}}}}}}})
		case "/api/team-test-cases":
			if body == nil {
				switch q.Get("action") {
				case "devices":
					enc.Encode(Object{"devices": []Object{{"code": device, "board_sn": "test-sn", "available": true}}})
				case "verification":
					if submission == "" || q.Get("request_id") != submission {
						t.Fatal("missing original request")
					}
					result := Object{"status": "passed", "case_code": caseCode, "verify_id": verify, "terminal": true, "merge_status": "pending", "output": "private-receipt"}
					if syncStatus != "" {
						result["merge_status"], result["script_sync"] = "merged", syncStatus
						result["submitted_sha256"] = caseScriptDigest(source)
						result["published_sha256"] = caseScriptDigest(source + "echo old")
						if syncStatus == "ready" {
							result["published_sha256"] = result["submitted_sha256"]
						}
						if syncStatus == "invalid" {
							result["script_sync"] = "ready"
						}
					}
					enc.Encode(result)
				default:
					t.Fatal(q)
				}
				return
			}
			if body["action"] != "submit_script" || body["device_code"] != device || body["board_sn"] != "test-sn" || body["script"] != source || body["case_code"] != caseCode {
				t.Fatal("unbound publication")
			}
			submission = str(body["request_id"])
			submitted = append(submitted, "script")
			enc.Encode(Object{"state": "accepted", "status": "queued", "content_sha": caseScriptDigest(source), "request_id": body["request_id"], "case_code": caseCode, "action": "submit_script", "verify_id": verify})
		default:
			t.Fatal("unexpected request", r.URL)
		}
	})
	schemas := map[string]Object{}
	for _, d := range caseCatalog() {
		schemas[str(d["name"])] = obj(d["parameters"])
	}
	invoke := func(name string, fields Object, approval func(Object)) Object {
		t.Helper()
		call := caseCall(name, fields)
		api.prepare(ctx, call, schemas)
		if approval != nil {
			if api.waiting == nil {
				t.Fatal("missing proposal", name, api.denied)
			}
			approval(obj(api.waiting["arguments"]))
			if !api.confirm(str(api.waiting["approval_id"])) {
				t.Fatal("confirmation failed")
			}
		} else if api.waiting != nil {
			t.Fatal("unexpected prompt")
		}
		out, e := api.call(ctx, name, fields)
		if e != nil || strings.Contains(jsonText(out), "private-receipt") || strings.Contains(jsonText(out), "##CASE_RESULT##") {
			t.Fatal(name, e, "missing redaction")
		}
		return out
	}
	plan := Object{"name": "try", "steps": []Object{{"kind": "shell", "case_id": testScriptID, "case_revision": 1}}}
	preview := invoke("run_test_plan", Object{"action": "preview", "plan": plan}, nil)
	if preview["review"] != "fixture" {
		t.Fatal(preview)
	}
	start := invoke("run_test_plan", Object{"action": "start", "review": preview["review"]}, func(args Object) {
		if objects(args["definitions"])[0]["script"] != source {
			t.Fatal("not showing exact script")
		}
	})
	if start["task_id"] != taskID || job == "" {
		t.Fatal("no task", start)
	}
	for _, fields := range []Object{{"task_id": taskID}, {"request_id": job}} {
		receipt := invoke("get_task", fields, nil)
		if receipt["state"] != "failed" || objects(receipt["report"])[0]["state"] != "failed" {
			t.Fatal("lost failure", receipt)
		}
	}
	script := func(code string) Object {
		return Object{"case_id": testScriptID, "revision": 1, "case_code": caseCode, "guide_commit": strings.Repeat("a", 40), "device_code": code}
	}
	if r := invoke("submit_team_test_case_script", script("auto"), nil); r["outcome"] != "not-issued" {
		t.Fatal(r)
	}
	if r := invoke("submit_team_test_case_script", script(device), func(args Object) {
		if args["script"] != source || args["script_sha256"] != caseScriptDigest(source) {
			t.Fatal("missing exact script")
		}
		revision = 2
	}); r["outcome"] != "not-issued" {
		t.Fatal("edited script was submitted")
	}
	revision = 1
	r := invoke("submit_team_test_case_script", script(device), func(Object) {})
	if r["verify_id"] != verify || r["status"] != "queued" || r["script_sha256"] != caseScriptDigest(source) {
		t.Fatal(r)
	}
	query := Object{"view": "verification", "verify_id": verify, "case_code": caseCode}
	if ack := invoke("get_team_test_case_authoring", query, nil); ack["outcome"] != "not-issued" {
		t.Fatal(ack)
	}
	query["request_id"] = r["request_id"]
	r = invoke("get_team_test_case_authoring", query, nil)
	if r["status"] != "passed" || r["merge_status"] != "pending" || strings.Join(submitted, ",") != "start,script" {
		t.Fatal("validation is not merge", r, submitted)
	}
	for status, want := range map[string]string{"different": "different", "ready": "ready", "invalid": "unknown"} {
		syncStatus = status
		ack := invoke("get_team_test_case_authoring", query, nil)
		if ack["script_sync"] != want || ack["submitted_sha256"] != caseScriptDigest(source) || ack["request_id"] != submission || len(submitted) != 2 {
			t.Fatal("lost publication state", ack)
		}
	}
}
