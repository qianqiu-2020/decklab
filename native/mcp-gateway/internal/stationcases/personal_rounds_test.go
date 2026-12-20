package stationcases

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
)

func scriptPlan(n int) Plan {
	return Plan{Name: "DeckLab-sample", ID: 91, Code: personalCode, CaseCode: "TC-1", Rounds: n, ScriptSHA256: strings.Repeat("a", 64)}
}

func scriptOverview(rounds, total int, failed ...int) object {
	row := exampleOverview(2)
	row["isPass"] = false
	row["jobs"].([]object)[0]["status"] = -1
	item := row["cases"].([]object)[0]
	item["times"], item["totalRounds"], item["status"] = rounds, total, -4
	item["failedRounds"] = append([]int{}, failed...)
	return row
}

func scriptMarkers(n int, outcome string) []object {
	return []object{
		{"caseCode": "TC-1", "round": n, "time": fmt.Sprintf("2026-01-01 09:%02d:00", n),
			"text": fmt.Sprintf("[TC-1] 开始执行第 %d 轮，超时 120s", n)},
		{"caseCode": "TC-1", "round": n, "time": fmt.Sprintf("2026-01-01 09:%02d:30", n),
			"text": fmt.Sprintf("[TC-1] 第 %d 轮完成，result=%s", n, outcome)},
	}
}

func TestPersonalFailedPlanPreservesVerifiedScriptRounds(t *testing.T) {
	for _, tc := range []struct {
		name            string
		planned, passed int
		lostExit        bool
	}{
		{"reboot", 30, 20, false},
		{"network-before-serial", 50, 18, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planned, passed := tc.planned, tc.passed

			var reads atomic.Int32
			p := personalFixture(t, func(name string, args object) any {
				if name == "getTaskOverview" {
					return scriptOverview(planned, passed+2, passed+1, passed+2)
				}
				reads.Add(1)
				if name != "getTestJobLog" || args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase ||
					args["logScope"] != "CASE" || args["keyword"] != "轮" || args["loose"] != true ||
					args["round"] != nil || number(args["order"]) != 0 || number(args["size"]) > 1000 {
					t.Errorf("unscoped or unbounded lookup: %s %v", name, args)
				}
				lines := []object{{"caseCode": "TC-1", "text": fmt.Sprintf("本次计划 %d 轮", planned)}}
				for i := 1; i <= passed; i++ {
					lines = append(lines, scriptMarkers(i, "PASS")...)
				}
				if tc.lostExit {
					// Network setup lost an ADB exit. A refused UART upload is
					// not an execution result and must not erase earlier passes.
					lines = append(lines, scriptMarkers(passed+1, "ERROR")[0])
				} else {
					lines = append(lines, scriptMarkers(passed+1, "ERROR")...)
				}
				// A conflicting log can never reverse an explicit failed round.
				lines = append(lines, scriptMarkers(passed+2, "PASS")...)
				return object{"lines": lines, "hasMore": false}
			})
			got, err := p.Results(t.Context(), scriptPlan(planned), remoteCase)
			if err != nil || got.Success || got.Passed != passed || len(got.Rounds) != planned || reads.Load() != 1 {
				t.Fatalf("summary: passed=%d success=%v reads=%d err=%v", got.Passed, got.Success, reads.Load(), err)
			}
			for i, r := range got.Rounds {
				want := "uncertain"
				if i < passed {
					want = "passed"
					if r["started_at"] == nil || r["ended_at"] == nil {
						t.Fatal("missing evidence", r)
					}
				} else if i < passed+2 {
					want = "failed"
				}
				if (r["status_source"] == "round_log") != (i < passed) || r["round"] != i+1 || r["status"] != want || r["job_id"] != "91_1" || r["task_case_id"] != remoteCase {
					t.Fatal("incorrect attribution", r)
				}
			}
		})
	}
}

func TestScriptLogCannotOverrideFailedPlan(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		if name == "getTaskOverview" {
			return scriptOverview(2, 2)
		}
		return object{"lines": append(scriptMarkers(1, "PASS"), scriptMarkers(2, "PASS")...), "hasMore": false}
	})
	result, err := p.Results(t.Context(), scriptPlan(2), remoteCase)
	if err != nil || result.Success || result.Passed != 2 {
		t.Fatal("log overrode the original failure or lost verified rounds", result, err)
	}
}

func TestPersonalSerialStagingTimeoutKeepsOnlyTheVerifiedRound(t *testing.T) {
	for _, failures := range [][]int{nil, {2}, {2, 3}} {
		t.Run(fmt.Sprint("failed", failures), func(t *testing.T) {
			p := personalFixture(t, func(name string, args object) any {
				if name == "getTaskOverview" {
					// Some versions only count completed rounds. Missing command
					// exits and rejected preparations alone do not decide a result.
					return scriptOverview(50, 1+len(failures), failures...)
				}
				if name != "getTestJobLog" || args["jobId"] != "91_1" || number(args["caseOnlyId"]) != remoteCase {
					t.Error("wrong log scope")
				}
				lines := scriptMarkers(1, "PASS")
				// The upload in the next round never returned an exit. A later
				// preparation failure cannot undo an earlier verified round.
				lines = append(lines, scriptMarkers(2, "ERROR")[0])
				return object{"lines": lines, "hasMore": false}
			})
			result, err := p.Results(t.Context(), scriptPlan(50), remoteCase)
			if err != nil || result.Success || result.Passed != 1 || len(result.Rounds) != 50 {
				t.Fatalf("passed=%d success=%v err=%v", result.Passed, result.Success, err)
			}
			for i, row := range result.Rounds {
				want := "uncertain"
				switch i {
				case 0:
					want = "passed"
				case 1, 2:
					if i <= len(failures) {
						want = "failed"
					}
				}
				if row["status"] != want || (row["status_source"] == "round_log") != (i == 0) {
					t.Fatalf("unexpected round %d: %v", i+1, row)
				}
			}
		})
	}
}

func TestPersonalScriptRejectsAmbiguousRoundLogs(t *testing.T) {
	for _, scenario := range []string{"denied", "truncated", "duplicate", "conflict", "missing", "reversed", "bad-time",
		"wrong-job", "wrong-case", "wrong-code", "wrong-round", "wrong-marker", "free-text", "inconclusive", "no-run",
		"running", "skipped", "sparse", "unknown", "missing-page-flag", "malformed"} {
		t.Run(scenario, func(t *testing.T) {
			p := personalFixture(t, func(name string, args object) any {
				if name == "getTaskOverview" {
					row := scriptOverview(3, 2, 2)
					item := row["cases"].([]object)[0]
					switch scenario {
					case "running":
						row["jobs"].([]object)[0]["status"] = 1
					case "skipped":
						item["status"] = 6
					case "sparse":
						item["totalRounds"] = 1
					case "unknown":
						delete(item, "status")
					}
					return row
				}
				lines := scriptMarkers(1, "PASS")
				switch scenario {
				case "denied":
					return "denied"
				case "duplicate":
					lines = append(lines, lines[0])
				case "conflict":
					lines = append(lines, scriptMarkers(1, "FAIL")[1])
				case "missing":
					lines = lines[1:]
				case "reversed":
					lines[0], lines[1] = lines[1], lines[0]
				case "bad-time":
					lines[0]["time"] = "2026-01-01 09:02:00"
				case "wrong-job":
					lines[0]["jobId"] = "another"
				case "wrong-case":
					lines[0]["caseOnlyId"] = remoteCase + 1
				case "wrong-code":
					lines[0]["caseCode"] = "other"
				case "wrong-round":
					lines[1]["round"] = 2
				case "wrong-marker":
					line := scriptMarkers(2, "FAIL")[1]
					line["round"] = 1
					lines = append(lines, line)
				case "free-text":
					lines[1]["text"] = "echo 第 1 轮完成，result=PASS"
				case "malformed":
					lines[1]["text"] = "第 1 轮完成，result=PASS (unconfirmed)"
				case "missing-page-flag":
					return object{"lines": lines}
				case "inconclusive":
					lines = scriptMarkers(1, "NT")
				case "no-run":
					lines = scriptMarkers(3, "PASS")
				case "running", "skipped", "sparse", "unknown":
					t.Error("requested logs for an ineligible run")
				}
				return object{"lines": lines, "hasMore": scenario == "truncated"}
			})
			got, err := p.Results(t.Context(), scriptPlan(3), remoteCase)
			if err != nil || got.Success || got.Passed != 0 || got.Rounds[0]["status"] != "uncertain" ||
				got.Rounds[1]["status"] != "failed" || got.Rounds[2]["status"] != "uncertain" {
				t.Fatal("unverified result or missing explicit failure", got, err)
			}
		})
	}
}

func TestPersonalScriptAllPassedUsesOverviewAlone(t *testing.T) {
	p := personalFixture(t, func(name string, args object) any {
		if name != "getTaskOverview" {
			t.Error("unnecessary log request", name)
		}
		return exampleOverview(2)
	})
	result, err := p.Results(t.Context(), scriptPlan(2), remoteCase)
	if err != nil || !result.Success || result.Passed != 2 {
		t.Fatal("complete overview lost its verdict", result, err)
	}
}
