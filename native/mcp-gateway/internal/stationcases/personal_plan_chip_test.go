package stationcases

import (
	"fmt"
	"sync/atomic"
	"testing"
)

func draftTools(props object) func(string) object {
	return func(cursor string) object {
		if cursor == "" {
			return object{"tools": []object{}, "nextCursor": "next"}
		}
		return object{"tools": []object{{"name": "createTestPlan", "inputSchema": object{"type": "object", "properties": props}}}}
	}
}

// Exercise a full draft readback with both chip families, both schema
// generations and an ordered batch. Only the test MCP service is reachable.
func TestPersonalProjectDraft(t *testing.T) {
	for _, test := range []struct {
		name, model, chip string
		batch             bool
	}{
		{"K1", "SpacemiT K1-X MUSE-Pi-Pro board", "SPACEMIT-K1", false},
		{"K3", "SpacemiT K3 CoM260 IFX", "SPACEMIT-K3", false},
		{"batch", "SpacemiT K3 Pico-ITX", "SPACEMIT-K3", true},
		{"previous", "SpacemiT K3 Deb1", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			props := object{"project": object{"type": "string"}}
			if test.chip != "" {
				props["chip"] = object{"type": "string"}
			}
			script := scriptFixture("echo sample")
			plan := scriptPlan(2)
			plan.CaseID, plan.Project, plan.boardModel, plan.ScriptSHA256 = 18, "Debian", test.model, str(script["contentSha"])
			list := []object{{"caseCode": "TC-1", "times": 2, "caseOnlyId": 71}}
			if test.batch {
				second := plan
				second.CaseID, second.CaseCode, second.Rounds = 19, "TC-2", 1
				batch, err := NewBatch([]Plan{plan, second})
				if err != nil {
					t.Fatal(err)
				}
				batch.Name = plan.Name
				plan = batch
				list = append(list, object{"caseCode": "TC-2", "times": 1, "caseOnlyId": 72})
			}
			var writes, reads atomic.Int32
			p := personalFixtureCatalog(t, func(name string, args object) any {
				switch name {
				case "listBoardModels":
					reads.Add(1)
					if len(args) != 1 || args["project"] != "Debian" {
						t.Error(args)
					}
					return []object{{"chip": "SPACEMIT-K3", "name": "K3-Pico-ITX"}, {"chip": "SPACEMIT-K1", "name": "K1-MUSE-Pi-Pro"}, {"chip": "SPACEMIT-K3", "name": "K3-CoM260"}}
				case "createTestPlan":
					writes.Add(1)
					n := 7
					if test.chip != "" {
						n++
					}
					if len(args) != n || str(args["chip"]) != test.chip || args["project"] != "Debian" || args["name"] != "DeckLab-sample" ||
						args["restartDeviceBeforeTest"] != false || args["autoCommitBug"] != false || number(args["timeoutMinutes"]) != PlanTimeoutMinutes || fmt.Sprint(args["deviceCodes"]) != "["+personalCode+"]" {
						t.Error("draft scope", args)
					}
					items, err := objects(args["cases"])
					if err != nil || len(items) != len(list) {
						t.Error("cases", args)
						return nil
					}
					for i, row := range items {
						if len(row) != 2 || row["caseCode"] != list[i]["caseCode"] || number(row["times"]) != int64(list[i]["times"].(int)) {
							t.Error("order/rounds", row)
						}
					}
					return object{"taskId": 91, "success": true, "caseCount": len(list), "name": "DeckLab-sample"}
				case "getTaskOverview":
					row := exampleOverview(0)
					row["cases"], row["caseTotal"] = list, len(list)
					cfg := row["config"].(object)
					cfg["projectCode"], cfg["images"], cfg["scheduleMode"] = "Debian", []object{}, "指定设备"
					if test.chip != "" {
						cfg["chip"] = test.chip
					}
					return row
				case "getCase":
					id := 18
					if args["caseCode"] == "TC-2" {
						id++
					}
					return object{"caseInfo": object{"caseId": id, "caseName": "Test", "caseCode": args["caseCode"], "executionMode": "script", "reviewStatus": 2, "isAutomated": true, "isAutomationCompleted": true}, "caseLabels": object{"project": "Debian"}}
				case "getCaseScript":
					doc := scriptFixture("echo sample")
					doc["caseCode"] = args["caseCode"]
					return doc
				case "listProjects":
					return []object{{"name": "Debian", "code": "Debian", "chip": "SPACEMIT-K1,SPACEMIT-K3", "boardModels": []string{debianModel(test.model)}}}
				}
				t.Error("unexpected request", name)
				return nil
			}, draftTools(props))
			var err error
			plan.ID, err = p.Create(t.Context(), &plan)
			if err != nil || plan.ID != 91 || writes.Load() != 1 || (reads.Load() == 1) != (test.chip != "") {
				t.Fatal(err, plan.ID, writes.Load(), reads.Load())
			}
			if _, _, err = p.Verify(t.Context(), plan, false); err != nil {
				t.Fatal(err)
			}
			if test.chip == "" {
				return
			}
			for _, bad := range []object{{"chip": nil}, {"chip": "SPACEMIT-K2"}, {"boardModel": "Other"}, {"scheduleMode": "按标签自动调度"}, {"images": []object{{"imageUrl": "unexpected"}}}} {
				row, e := p.overview(t.Context(), plan.ID)
				if e != nil {
					t.Fatal(e)
				}
				for k, v := range bad {
					row["config"].(object)[k] = v
				}
				if _, e := plan.overviewCases(row, len(list)); e == nil {
					t.Fatal("accepted", bad)
				}
			}
		})
	}
}

func TestPersonalDraftNoFallback(t *testing.T) {
	for _, mode := range []string{"missing-project", "wrong-schema", "missing-model", "duplicate", "mismatch", "lost-create"} {
		t.Run(mode, func(t *testing.T) {
			plan := scriptPlan(1)
			plan.Project, plan.boardModel = "Debian", "SpacemiT K3 CoM260"
			props := object{"project": object{"type": "string"}, "chip": object{"type": "string"}}
			if mode == "missing-project" {
				plan.Project, plan.boardModel = "", ""
			}
			if mode == "wrong-schema" {
				props["chip"] = object{"type": "array"}
			}
			var writes atomic.Int32
			p := personalFixtureCatalog(t, func(name string, args object) any {
				if name == "listBoardModels" {
					row := object{"chip": "SPACEMIT-K3", "name": "K3-CoM260"}
					switch mode {
					case "missing-model":
						return []object{}
					case "duplicate":
						return []object{row, row}
					case "mismatch":
						row["chip"] = "SPACEMIT-K1"
					}
					return []object{row}
				}
				if name != "createTestPlan" {
					t.Error(name)
				}
				writes.Add(1)
				return "drop"
			}, draftTools(props))
			id, err := p.Create(t.Context(), &plan)
			want := int32(0)
			if mode == "lost-create" {
				want = 1
			}
			if err == nil || id != 0 || writes.Load() != want {
				t.Fatal(mode, err, id, writes.Load())
			}
		})
	}
}
