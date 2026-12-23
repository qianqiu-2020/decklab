package stationapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestBatchCompatibilityRequiresExplicitPreviewAndAccess(t *testing.T) {
	for _, mode := range []string{"ok", "missing", "shift", "device", "position", "hash", "project", "source", "round", "pin", "unprivileged", "lease", "reconnect"} {
		t.Run(mode, func(t *testing.T) {
			p := CasePlan{Name: "Sample", TeamBatches: [][]int{{1, 2}}}
			var rows []Object
			for i := 1; i <= 2; i++ {
				step := CaseStep{Kind: "titanx", CaseID: fmt.Sprint(i), CaseCode: fmt.Sprintf("SAMPLE_%d", i), Project: "Demo", Rounds: 1, BoardSHA: strings.Repeat("a", 64)}
				p.Steps = append(p.Steps, step)
				rows = append(rows, Object{"kind": "titanx", "team_batch": 1, "batch_index": i, "total_rounds": 1, "device_code": "pc-demo:1", "personal": true,
					"code": step.CaseCode, "case_id": step.CaseID, "project": step.Project, "target": "board", "execution_mode": "script", "script_sha256": step.BoardSHA})
			}
			response := Object{"steps": rows, "team_batches": p.TeamBatches, "key": "demo", "serial": "board", "connection_id": "link", "review": "example", "writes_disk": false}
			calls := 0
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/api/case-plans" || r.Method != "POST" {
					t.Fatal(r.URL)
				}
				var input Object
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["action"] != "preview" || jsonBatches(obj(input, "plan")["team_batches"]) != "[[1,2]]" {
					t.Fatal(input, err)
				}
				json.NewEncoder(w).Encode(response)
			}), true, "")
			args := Object{"action": "preview", "connection_id": "link", "plan": p}
			wantCalls := 1
			switch mode {
			case "missing":
				delete(response, "team_batches")
			case "shift":
				response["team_batches"] = [][]int{{2, 1}}
			case "device":
				rows[1]["device_code"] = "pc-demo:2"
			case "position":
				rows[1]["batch_index"] = 1
			case "hash":
				rows[1]["script_sha256"] = strings.Repeat("b", 64)
			case "project":
				rows[1]["project"] = "Other"
			case "source":
				rows[1]["personal"] = false
			case "round":
				rows[1]["total_rounds"] = 2
			case "pin":
				rows[1]["case_id"] = "1"
			case "unprivileged":
				s.CaseMaintainer = false
				wantCalls = 0
			case "lease":
				args["execution_lease"] = Object{}
				wantCalls = 0
			case "reconnect":
				args["connection_id"] = "stale"
				wantCalls = 0
			}
			_, err := s.Case(t.Context(), recipeBoard, "run_test_plan", args)
			if (err == nil) != (mode == "ok") || calls != wantCalls {
				t.Fatal(err, calls)
			}
		})
	}
}

func TestBatchRejectsWrongCaseAndJobOnRoundPage(t *testing.T) {
	for _, mode := range []string{"ok", "legacy", "case", "job", "page", "detail"} {
		t.Run(mode, func(t *testing.T) {
			s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Query().Get("task_case_id") != "101" {
					t.Fatal(r.Method, r.URL)
				}
				rows := []Object{{"task_case_id": 101, "round": 1, "status": "passed", "job_id": "1_2"}, {"task_case_id": 101, "round": 2, "job_id": "1_2", "status": "passed"}}
				response := Object{"task_id": strings.Repeat("a", 24), "serial": "board", "rounds": rows}
				switch mode {
				case "legacy":
					delete(rows[1], "task_case_id")
				case "case":
					rows[1]["task_case_id"] = 100
				case "job":
					rows[1]["job_id"] = "1_3"
				case "page":
					response["task_case_id"] = 100
				case "detail":
					rows[0]["task_case_id"] = 100
					response = Object{"round": rows[0]}
				}
				json.NewEncoder(w).Encode(response)
			}), false, "")
			args := Object{"task_id": strings.Repeat("a", 24), "task_case_id": json.Number("101"), "round_number": json.Number("1")}
			if mode != "detail" {
				args["page_size"] = json.Number("2")
			}
			_, err := s.Case(t.Context(), recipeBoard, "get_team_test_round", args)
			if (err == nil) != (mode == "ok") {
				t.Fatal(err)
			}
		})
	}
}
