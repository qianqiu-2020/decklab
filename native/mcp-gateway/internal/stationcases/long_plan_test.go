package stationcases

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPersonalLongPlanSizeAndDeadline(t *testing.T) {
	for _, n := range []int{100, 101, 500, 1000, 1001} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			plan := scriptPlan(n)
			script := scriptFixture("# @case.target pc\necho test\n")
			plan.CaseID, plan.ScriptSHA256 = 18, str(script["contentSha"])
			var created, started atomic.Int32
			var capped atomic.Bool
			p := personalFixture(t, func(name string, args object) any {
				switch name {
				case "createTestPlan":
					created.Add(1)
					cases, _ := objects(args["cases"])
					if len(cases) != 1 || cases[0]["caseCode"] != plan.CaseCode || number(cases[0]["times"]) != int64(n) ||
						number(args["timeoutMinutes"]) != 10080 || args["restartDeviceBeforeTest"] != false {
						t.Error("incorrect plan", args)
					}
					return object{"taskId": plan.ID, "success": true, "caseCount": 1, "name": plan.Name}
				case "getCase":
					return object{"caseInfo": object{"caseId": 18, "caseName": "case", "caseCode": "TC-1", "executionMode": "script",
						"isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2}}
				case "getCaseScript":
					return script
				case "getTaskOverview":
					row := exampleOverview(int(started.Load()) * 2)
					row["config"].(object)["timeoutMinutes"] = 10080
					item := row["cases"].([]object)[0]
					item["times"], item["totalRounds"] = n, n
					if capped.Load() {
						item["times"] = 100
					}
					return row
				case "startTestPlan":
					started.Add(1)
					return "drop" // The original overview confirms the outcome.
				}
				t.Error("unexpected request", name)
				return nil
			})
			id, err := p.Create(t.Context(), plan, "")
			if n > 1000 {
				if err == nil || created.Load() != 0 {
					t.Fatal("out-of-scope plan submitted")
				}
				return
			}
			if err != nil || id != plan.ID || created.Load() != 1 {
				t.Fatal(id, err, created.Load())
			}
			if n > 100 {
				capped.Store(true)
				if _, _, err := p.Verify(t.Context(), plan, false); err == nil || started.Load() != 0 {
					t.Fatal("accepted silently shortened plan")
				}
				capped.Store(false)
			}
			ref, _, err := p.Verify(t.Context(), plan, false)
			if err != nil || ref != remoteCase {
				t.Fatal("plan readback", ref, err)
			}
			if err := p.Start(t.Context(), id); err != nil || started.Load() != 1 || created.Load() != 1 {
				t.Fatal("failed to reconcile start", err)
			}
			got, err := p.Results(t.Context(), plan, ref)
			if err != nil || !got.Success || got.Passed != n || len(got.Rounds) != n || got.Rounds[n-1]["round"] != n {
				t.Fatal(err, got.Passed)
			}
			if n > 100 {
				plan.ScriptSHA256, plan.VisualSHA256 = "", strings.Repeat("b", 64)
				if _, err := p.Create(t.Context(), plan, ""); err == nil || created.Load() != 1 {
					t.Fatal("long visual plan submitted")
				}
				lab := *p
				lab.personal = false
				if _, err := lab.Create(t.Context(), scriptPlan(n), ""); err == nil {
					t.Fatal("long lab plan submitted")
				}
			}
		})
	}
}

// A case banner displaces the last marker onto another page even at 500.
func longLog(n int) []object {
	lines := []object{{"caseCode": "TC-1", "text": "本次计划多轮"}}
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	for i := 1; i <= n; i++ {
		pair := scriptMarkers(i, "PASS")
		for j, row := range pair {
			row["time"] = start.Add(time.Duration(i*2+j) * time.Minute).Format(time.DateTime)
		}
		lines = append(lines, pair...)
	}
	return lines
}

func TestLongScriptPagedEvidence(t *testing.T) {
	for _, scenario := range []string{"500", "1000", "last-failure", "stopped", "interrupted", "overlap", "conflict", "missing", "cycle", "lost-page", "wrong-job", "wrong-status", "wrong-count", "last-unconfirmed"} {
		t.Run(scenario, func(t *testing.T) {
			n := 1000
			if scenario == "500" {
				n = 500
			}
			lines := longLog(n)
			status, total, expected := 2, n, n
			failed := []int{}
			switch scenario {
			case "last-failure":
				failed = []int{n}
				lines[len(lines)-1]["text"] = fmt.Sprintf("[TC-1] 第 %d 轮完成，result=FAIL", n)
				expected--
			case "stopped", "interrupted":
				status = -2
				if scenario == "interrupted" {
					status = -3
				}
				total, expected = 521, 521
				lines = lines[:1043]
			case "overlap":
				lines = append(lines, lines[2])
				expected--
			case "conflict":
				lines = append(lines, scriptMarkers(1, "FAIL")[1])
				expected--
			case "missing":
				lines = append(lines[:1000], lines[1001:]...)
				expected--
			case "last-unconfirmed":
				lines = lines[:len(lines)-1]
				expected--
			case "cycle", "lost-page", "wrong-job":
				expected = 0
			}
			const cursor = int64(9007199254740995)
			var reads atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				if name == "getTaskOverview" {
					row := scriptOverview(n, total, failed...)
					row["status"] = status
					if status == -2 || status == -3 {
						row["jobs"].([]object)[0]["status"] = status
						row["cases"].([]object)[0]["status"] = -6
					}
					if scenario == "wrong-status" {
						row["status"] = -2
					}
					if scenario == "wrong-count" {
						row["cases"].([]object)[0]["times"] = n - 1
					}
					return row
				}
				if name != "getTestJobLog" || args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase ||
					args["logScope"] != "CASE" || args["keyword"] != "轮" || number(args["order"]) != 0 || number(args["size"]) != 1000 {
					t.Error("unscoped request", name, args)
				}
				page := int(reads.Add(1)) - 1
				if page > 3 || page == 0 && args["cursor"] != nil || page != 0 && number(args["cursor"]) != cursor+int64(page-1) {
					t.Error("wrong cursor", args)
					return "denied"
				}
				if page == 1 {
					switch scenario {
					case "lost-page":
						return "drop"
					case "cycle":
						return object{"lines": lines[1000:1002], "hasMore": true, "nextCursor": cursor}
					case "wrong-job":
						return object{"lines": []object{{"jobId": "other"}}, "hasMore": false}
					}
				}
				end := min(len(lines), (page+1)*1000)
				// A full page may be followed by an empty final page.
				return object{"lines": lines[page*1000 : end], "hasMore": end-page*1000 == 1000, "nextCursor": cursor + int64(page)}
			})
			got, err := p.TerminalResults(t.Context(), scriptPlan(n), remoteCase, status)
			if scenario == "wrong-status" || scenario == "wrong-count" {
				if err == nil || reads.Load() != 0 {
					t.Fatal("did not reject mismatched plan")
				}
				return
			}
			if err != nil || got.Success || len(got.Rounds) != n || got.Passed != expected || reads.Load() < 2 || reads.Load() > 3 {
				t.Fatalf("err=%v success=%v rounds=%d passed=%d reads=%d", err, got.Success, len(got.Rounds), got.Passed, reads.Load())
			}
			if scenario == "last-failure" && got.Rounds[n-1]["status"] != "failed" ||
				scenario == "missing" && got.Rounds[499]["status"] != "uncertain" ||
				(scenario == "conflict" || scenario == "overlap") && got.Rounds[0]["status"] != "uncertain" ||
				status != 2 && got.Rounds[total]["status"] != "uncertain" ||
				scenario == "1000" && got.Rounds[n-1]["status_source"] != "round_log" {
				t.Fatal("wrong round verdict")
			}
		})
	}
}

func TestPersonalScriptLogCursor(t *testing.T) {
	const cursor = "9007199254740995"
	p := personalFixture(t, func(name string, args object) any {
		if name != "getTestJobLog" || args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase || number(args["round"]) != 1000 ||
			args["logScope"] != "CASE" || number(args["size"]) != 100 {
			t.Error("wrong log scope", name, args)
		}
		more := args["cursor"] == nil
		if !more && fmt.Sprint(args["cursor"]) != cursor {
			t.Error("cursor precision lost")
		}
		return object{"lines": []object{{"caseCode": "TC-1", "round": 1000, "text": "nmcli device wifi connect demo password dummy-value"}}, "hasMore": more, "nextCursor": 9007199254740995}
	})
	for _, c := range []string{"", cursor} {
		lines, more, next, err := p.PersonalLogPage(t.Context(), "91_1", remoteCase, 1000, "TC-1", nil, c)
		if err != nil || len(lines) != 1 || strings.Contains(lines[0], "dummy-value") || more != (c == "") || (next == cursor) != (c == "") {
			t.Fatal("bad log page", err, more, next)
		}
	}
}
