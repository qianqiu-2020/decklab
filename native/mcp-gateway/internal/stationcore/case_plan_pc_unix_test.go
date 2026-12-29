//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
)

// Exercise both the direct tool and the Web plan runner. The loopback
// scheduler accounts for starts without executing a host or board script.
func TestPersonalPCPlanEffectiveDefinition(t *testing.T) {
	if !isolatedPlan(t, "90s") {
		return
	}
	for _, mode := range []string{
		"direct", "connection-only", "lost-start", "revoked-at-start", "lost-policy", "revoked-after-create", "changed-script",
		"reviewed-but-disabled", "legacy-row", "pending-no-policy", "legacy-projects", "legacy-no-project",
	} {
		t.Run(mode, func(t *testing.T) { testPCDefinition(t, mode) })
	}
}

func testPCDefinition(t *testing.T, mode string) {
	ctx := t.Context()
	f := apiStation(t, false)
	f.mockADBTools(t)
	f.s.config.ADB = (&simulatedCommand{mode: "adb", sent: make(chan string, 1)}).client()
	cfg := &planSimulation{mode: mode, pc: true, project: "Example", code: "PC_EXAMPLE_0001",
		id: 31, rounds: 1, source: pcTestScript, digest: fmt.Sprintf("%x", sha256.Sum256([]byte(pcTestScript)))}
	status := 0
	if strings.HasPrefix(mode, "legacy-") || mode == "reviewed-but-disabled" || mode == "lost-policy" {
		status = 2
	}
	var previewed atomic.Bool
	var lookups, afterCreate atomic.Int32
	cfg.caseRead = func(name string, reply object) {
		created := cfg.creates.Load() > 0
		switch name {
		case "getCase":
			item := child(reply, "caseInfo")
			item["reviewStatus"], item["hasDraft"] = status, mode != "direct"
			if mode == "direct" {
				return
			}
			// A separate draft must not change the active target or project.
			reply["pendingDraft"] = object{"caseCode": cfg.code, "caseName": "Draft", "executionMode": "ai_visual", "reviewStatus": 1}
			reply["pendingDraftLabels"] = object{"project": "Draft"}
			switch mode {
			case "legacy-projects":
				reply["caseLabels"] = object{"projects": []string{cfg.project}}
			case "legacy-no-project":
				delete(reply, "caseLabels")
			}
		case "listCases":
			lookups.Add(1)
			if created {
				afterCreate.Add(1)
			}
			row := reply["list"].([]object)[0]
			switch {
			case mode == "legacy-row", mode == "pending-no-policy", mode == "lost-policy" && previewed.Load():
				delete(row, "effective")
			case mode == "reviewed-but-disabled", mode == "revoked-at-start" && previewed.Load(), mode == "revoked-after-create" && created:
				row["effective"] = false
			}
		case "getCaseScript":
			if mode == "changed-script" && created {
				changed := pcTestScript + "# new version\n"
				reply["content"], reply["contentSha"] = changed, fmt.Sprintf("%x", sha256.Sum256([]byte(changed)))
			}
		}
	}
	api := cfg.connect(t, f)
	a := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
	id := json.Number(fmt.Sprint(cfg.id))
	detail, err := api.Case(ctx, a, "get_team_test_case", object{"connection_id": a.Connection, "case_id": id, "case_code": cfg.code})
	item := child(detail, "case")
	if mode == "connection-only" {
		// A connection grant cannot open the team catalogue or authorize a
		// host script, even with the exact code and digest.
		var denied *stationapi.Failure
		if !errors.As(err, &denied) || denied.Status != 403 || item != nil {
			t.Fatal("connection grant access", item, err)
		}
		_, err := api.Case(ctx, a, "run_team_test_case", object{"connection_id": a.Connection, "request_id": "sample-pc-connection",
			"case_id": id, "case_code": cfg.code, "project": cfg.project, "script_sha256": cfg.digest})
		if err == nil || lookups.Load() != 0 || cfg.creates.Load() != 0 || cfg.starts.Load() != 0 {
			t.Fatal("connection grant approved a host script", err)
		}
		return
	}
	if err != nil || item["name"] != "Example" || item["target"] != "pc" || item["script_sha256"] != cfg.digest ||
		item["pc_shell_access"] != "allowed" || item["reviewed"] != (status == 2) || fmt.Sprint(item["review_status"]) != fmt.Sprint(status) {
		t.Fatalf("wrong active definition: %v %v", item, err)
	}
	if mode == "legacy-projects" || mode == "legacy-no-project" {
		if lookups.Load() != 0 || item["effective"] != nil || item["runnable"] != true {
			t.Fatal("legacy project fallback", item, lookups.Load())
		}
		return
	}
	var effective any = mode != "reviewed-but-disabled"
	if mode == "legacy-row" || mode == "pending-no-policy" {
		effective = nil
	}
	runnable := mode != "reviewed-but-disabled" && mode != "pending-no-policy"
	if got, present := item["effective"]; lookups.Load() == 0 || present != (effective != nil) || got != effective || item["runnable"] != runnable {
		t.Fatal("unexpected publication state", item, lookups.Load())
	}
	const request = "sample-effective-pc"
	if mode == "direct" {
		run := func(request, digest string, leased bool) (object, error) {
			args := object{"connection_id": a.Connection, "request_id": request, "case_id": id, "case_code": cfg.code, "project": cfg.project}
			if digest != "" {
				args["script_sha256"] = digest
			}
			if leased {
				args["execution_lease"] = object{}
			}
			return api.Case(ctx, a, "run_team_test_case", args)
		}
		for n, digest := range []string{"", strings.Repeat("f", 64)} {
			if _, err := run(fmt.Sprintf("sample-pc-rejected-%d", n), digest, false); err == nil || cfg.creates.Load() != 0 || cfg.starts.Load() != 0 {
				t.Fatal("dispatched without the approved script", n, err)
			}
		}
		if _, err := run("sample-pc-leased", cfg.digest, true); err == nil || cfg.creates.Load() != 0 {
			t.Fatal("execution lease accepted for host approval", err)
		}
		start, err := run(request, cfg.digest, false)
		if err != nil {
			t.Fatal(err)
		}
		task := waitPlanTask(t, api, a, request)
		result := child(task, "result")
		if task["id"] != child(start, "task")["id"] || task["state"] != "completed" || result["target"] != "pc" ||
			result["script_sha256"] != cfg.digest || cfg.creates.Load() != 1 || cfg.starts.Load() != 1 || afterCreate.Load() == 0 {
			t.Fatal("direct receipt", task)
		}
		return
	}
	step := stationapi.CaseStep{Kind: "titanx", CaseID: id.String(), CaseCode: cfg.code, Project: cfg.project, ScriptSHA: cfg.digest, Rounds: 1}
	plan := stationapi.CasePlan{Name: "Personal PC", Steps: []stationapi.CaseStep{step}}
	args := object{"plan": plan, "connection_id": a.Connection, "action": "preview"}
	preview, err := api.Case(ctx, a, "run_test_plan", args)
	if cfg.creates.Load() != 0 || cfg.starts.Load() != 0 {
		t.Fatal("preview dispatched a plan")
	}
	if !runnable {
		if err == nil {
			t.Fatal("unavailable revision accepted")
		}
		return
	}
	if err != nil || text(preview, "review") == "" {
		t.Fatal("preview", err)
	}
	summary := preview["steps"].([]any)[0].(object)
	if got, present := summary["effective"]; present != (effective != nil) || got != effective || summary["script_sha256"] != cfg.digest {
		t.Fatal("wrong preview revision", summary)
	}
	previewed.Store(true)
	args["action"], args["review"], args["request_id"] = "start", preview["review"], request
	start, err := api.Case(ctx, a, "run_test_plan", args)
	// In lost-policy, reviewStatus=2 remains runnable under the legacy
	// fallback. Losing the explicit publication signal still changes the
	// signed preview and requires a fresh confirmation.
	if mode == "revoked-at-start" || mode == "lost-policy" {
		if err == nil || cfg.creates.Load() != 0 || cfg.starts.Load() != 0 {
			t.Fatal("stale preview admitted", err)
		}
		return
	}
	if err != nil {
		t.Fatal("start", err)
	}
	task := waitPlanTask(t, api, a, request)
	rows, _ := child(task, "result")["report"].([]any)
	if task["id"] != start["task_id"] || len(rows) != 1 || cfg.creates.Load() != 1 || afterCreate.Load() == 0 {
		t.Fatal("missing recheck or original task", task)
	}
	row := rows[0].(object)
	if mode == "revoked-after-create" || mode == "changed-script" {
		if cfg.starts.Load() != 0 || task["state"] == "completed" || row["completed_rounds"] != nil {
			t.Fatal("changed definition dispatched", row)
		}
		return
	}
	if task["state"] != "completed" || row["target"] != "pc" || row["script_sha256"] != cfg.digest ||
		row["case_code"] != cfg.code || row["project"] != cfg.project || fmt.Sprint(row["platform_task_id"]) != "91" || fmt.Sprint(row["completed_rounds"]) != "1" {
		t.Fatalf("plan receipt: %v %v", task["error"], row)
	}
	again, err := api.GetTask(ctx, a, object{"request_id": request, "compact": false})
	if err != nil || child(again, "task")["id"] != task["id"] || cfg.starts.Load() != 1 || cfg.creates.Load() != 1 {
		t.Fatal("did not reconcile original PC plan", err)
	}
}
