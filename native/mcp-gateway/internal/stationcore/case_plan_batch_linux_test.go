//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
)

// Only the fake board and a loopback TLS service are reachable from this
// fixture. Execute the real Web session, parent journal and collector.
func TestTeamBatchRoundTrip(t *testing.T) {
	if os.Getenv("DECKLAB_TEST_BATCH_CHILD") == "" {
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestTeamBatchRoundTrip$", "-test.timeout=6m", "-test.failfast")
		cmd.Env = append(os.Environ(), "DECKLAB_TEST_BATCH_CHILD=1")
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%v\n%s", e, out)
		}
		return
	}
	t.Run("K3/com260", func(t *testing.T) { testTeamBatch(t, "K3", "com260") })
	for _, chip := range []string{"K1", "K3"} {
		for _, mode := range []string{"pass", "failed", "stopped", "smoke", "order", "hash", "changed", "board", "slot", "images", "root-images", "wrong-upload", "case-ref", "project", "lost-start", "lost-create", "wrong-job", "missing-gate", "unbound"} {
			t.Run(chip+"/"+mode, func(t *testing.T) { testTeamBatch(t, chip, mode) })
		}
	}
}

type batchFixture struct {
	pins     []stationcases.ReleaseReference
	scripts  map[string]string
	planName string
}

func simulatedGroup() *batchFixture {
	b := &batchFixture{scripts: map[string]string{}}
	for i := range 8 {
		code := fmt.Sprintf("EXAMPLE_%d", i+1)
		if i == 6 {
			code = "example_lower"
		}
		src := "echo " + code
		b.scripts[code] = src
		b.pins = append(b.pins, stationcases.ReleaseReference{ID: strconv.Itoa(31 + i), Code: code, SHA: fmt.Sprintf("%x", sha256.Sum256([]byte(src))), Target: "board"})
	}
	return b
}

func (b *batchFixture) install(t *testing.T, f *apiFixture, model string) {
	t.Helper()
	installReleaseFixture(t, f, model, "", "")
	dir := t.TempDir()
	f.s.config.BundleRoot = dir
	path := filepath.Join(f.s.config.Base, "visual-cases.json")
	var doc struct {
		Index stationcases.ReleaseIndex `json:"release_plan"`
	}
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &doc) != nil {
		t.Fatal("catalogue fixture")
	}
	for i := range 3 {
		doc.Index.Checks[i].Both = &b.pins[i]
	}
	data, _ = json.Marshal(object{"release_plan": doc.Index, "gui_checks": []object{}})
	pins, _ := json.Marshal(object{"version": 1, "pins": b.pins})
	if os.WriteFile(path, data, 0600) != nil || os.WriteFile(filepath.Join(dir, "release-batch.json"), pins, 0600) != nil {
		t.Fatal("index")
	}
}

func (b *batchFixture) respond(t *testing.T, cfg *planSimulation, name string, a object) any {
	t.Helper()
	mode := cfg.mode
	const slot = "pc-example:1"
	started := cfg.starts.Load() > 0
	created := cfg.creates.Load() > 0
	switch name {
	case "getCase", "getCaseScript":
		for i, pin := range b.pins {
			if a["caseCode"] != pin.Code {
				continue
			}
			if name == "getCaseScript" {
				src := b.scripts[pin.Code]
				if mode == "hash" && created && i == 4 {
					src += " changed"
				}
				return object{"found": true, "engine": "shell", "caseCode": pin.Code, "content": src, "contentSha": fmt.Sprintf("%x", sha256.Sum256([]byte(src)))}
			}
			id, _ := strconv.Atoi(pin.ID)
			label := object{"project": "K3"}
			if i%2 == 1 {
				label = object{"projects": []string{"K3"}}
			}
			if mode == "project" && created && i == 5 {
				label = object{"project": "K1"}
			}
			if mode == "unbound" && i == 2 {
				label = object{"projects": []string{}}
			}
			return object{"caseInfo": object{"caseId": id, "caseName": "Sample " + pin.Code, "caseCode": pin.Code, "executionMode": "script", "isAutomated": true, "isAutomationCompleted": true, "reviewStatus": 2}, "caseLabels": label}
		}
	case "createTestPlan":
		want := []object{}
		for _, p := range b.pins {
			want = append(want, object{"caseCode": p.Code, "times": 1})
		}
		if cfg.creates.Add(1) != 1 || a["project"] != "K3" || a["autoCommitBug"] != false || a["restartDeviceBeforeTest"] != false ||
			fmt.Sprint(a["deviceCodes"]) != "["+slot+"]" || len(a) != 7 || fmt.Sprint(a["cases"]) != fmt.Sprint(want) || a["timeoutMinutes"] != float64(10080) {
			t.Error("invalid or repeated creation", a)
		}
		b.planName = text(a, "name")
		if mode == "lost-create" {
			return object{}
		}
		return object{"success": true, "taskId": 91, "caseCount": len(want), "name": b.planName}
	case "startTestPlan":
		if !created || a["taskId"] != float64(91) || cfg.starts.Add(1) != 1 {
			t.Error("unexpected start")
		}
		if mode == "lost-start" {
			return object{}
		}
		return object{"success": true, "taskId": 91}
	case "getTaskOverview":
		if !created || a["taskId"] != float64(91) {
			t.Error("wrong original plan")
		}
		conf := object{"projectCode": "K3", "images": []any{}, "deviceCodes": []string{slot}, "timeoutMinutes": 10080, "autoCommitBug": false, "restartDeviceBeforeTest": false}
		if mode == "images" {
			conf["images"] = []string{"unreviewed"}
		}
		items := []object{}
		for i, pin := range b.pins {
			item := object{"caseCode": pin.Code, "caseOnlyId": 501 + i, "times": 1, "status": 3, "failedRounds": []int{}, "totalRounds": 1}
			if i == 1 && mode == "case-ref" {
				item["caseOnlyId"] = 501
			}
			if started && mode == "failed" && i == 2 {
				item["status"], item["failedRounds"] = 4, []int{1}
			}
			if started && mode == "stopped" && i >= 2 {
				item["status"], item["totalRounds"] = 6, 0
			}
			items = append(items, item)
		}
		if mode == "order" {
			items[1], items[2] = items[2], items[1]
		}
		reply := object{"taskId": 91, "taskName": b.planName, "status": 0, "config": conf, "caseTotal": len(items), "cases": items, "jobTotal": 0, "jobs": []object{}}
		if mode == "root-images" {
			reply["images"] = []string{"unreviewed"}
		}
		if started {
			job := object{"jobId": "91_1", "deviceCode": slot, "cases": items, "status": 2}
			if mode == "wrong-job" {
				job["deviceCode"] = "pc-example:2"
			}
			reply["jobs"], reply["jobTotal"], reply["status"], reply["isPass"] = []object{job}, 1, 2, mode != "failed" && mode != "stopped"
			if mode == "stopped" {
				reply["status"], job["status"] = -2, -2
			}
		}
		return reply
	case "getTestJobLog":
		i := int(a["caseOnlyId"].(float64)) - 501
		if i < 0 || i >= len(b.pins) || a["logScope"] != "CASE" || a["jobId"] != "91_1" {
			t.Error("unscoped log")
			return object{}
		}
		code := b.pins[i].Code
		verdict := "PASS"
		if mode == "failed" && i == 2 {
			verdict = "FAIL"
		}
		marker, _ := json.Marshal(object{"run_id": sampleUUID(i), "result": verdict, "synthetic": true})
		var rows []object
		for j, line := range []string{"开始执行第 1 轮", "##CASE_RESULT## " + string(marker), "第 1 轮完成，result=" + verdict} {
			rows = append(rows, object{"jobId": "91_1", "caseOnlyId": 501 + i, "caseCode": code, "round": 1, "text": "[" + code + "] " + line, "time": fmt.Sprintf("2025-01-01 10:00:%02d", j+3*i)})
		}
		return object{"lines": rows, "hasMore": false}
	}
	t.Errorf("unexpected fixture %s", name)
	return object{}
}

func testTeamBatch(t *testing.T, chip, mode string) {
	ctx := t.Context()
	f := apiStation(t, false)
	model := map[string]string{"K1": "spacemit k1-x MUSE-Pi-Pro board", "K3": "SpacemiT K3 Pico-ITX"}[chip]
	if mode == "com260" {
		model = "SpacemiT K3 CoM260 IFX"
	}
	b := simulatedGroup()
	b.install(t, f, model)
	if mode == "smoke" {
		b.pins = b.pins[:3]
	}
	cfg := &planSimulation{chip: chip, mode: mode, project: "K3"}
	cfg.batch = func(name string, a object) any { return b.respond(t, cfg, name, a) }
	api := cfg.connect(t, f)
	f.fileClient(t, "adb")
	board := &uploadBoard{model: model, chip: chip, os: "debian", changeAfterCreate: mode == "changed"}
	if mode == "board" {
		board.model = "SpacemiT K3 Other"
	}
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return board, nil }
	a := stationapi.Attachment{Serial: f.a.serial(), Connection: f.a.id, Key: f.a.key()}
	check := stationapi.CaseStep{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}}
	if mode == "missing-gate" {
		check.Systems = []string{"debian", "other"}
	}
	plan := stationapi.CasePlan{Name: "Offline board batch", Steps: []stationapi.CaseStep{check}}
	group := []int{}
	for i, p := range b.pins {
		group = append(group, i+2)
		plan.Steps = append(plan.Steps, stationapi.CaseStep{Kind: "titanx", CaseID: p.ID, CaseCode: p.Code, Project: "K3", BoardSHA: p.SHA, Rounds: 1})
	}
	plan.TeamBatches = [][]int{group}
	plan.Steps = append(plan.Steps, check)
	args := object{"plan": plan, "connection_id": a.Connection, "action": "preview"}
	preview, err := api.Case(ctx, a, "run_test_plan", args)
	if cfg.creates.Load() != 0 || cfg.starts.Load() != 0 || board.env.Load() != 0 {
		t.Fatal("write or board access in preview")
	}
	if mode == "missing-gate" || mode == "unbound" {
		if err == nil {
			t.Fatal("accepted missing gate/project")
		}
		return
	}
	if err != nil {
		t.Fatal("preview", err)
	}
	args["review"], args["request_id"], args["action"] = preview["review"], "example-batch-request", "start"
	accepted, err := api.Case(ctx, a, "run_test_plan", args)
	if err != nil {
		t.Fatal("start", err)
	}
	parentReply, err := api.GetTask(ctx, a, object{"request_id": args["request_id"], "compact": false, "until": "terminal", "wait_seconds": json.Number("20")})
	parent := child(parentReply, "task")
	rows, _ := child(parent, "result")["report"].([]any)
	if err != nil || parent["id"] != accepted["task_id"] || len(rows) < 1+len(group) {
		t.Fatal("parent", err, parent)
	}
	creates, starts := cfg.creates.Load(), cfg.starts.Load()
	first := rows[1].(object)
	attempt := first["attempts"].([]any)[0].(object)
	id := text(attempt, "task_id")
	if id == "" {
		t.Fatal("no shared child", parent)
	}
	childReply, err := api.GetTask(ctx, a, object{"task_id": id, "compact": false})
	task := child(childReply, "task")
	result := child(task, "result")
	if err != nil || task["kind"] != "team-plan" || result["cleanup_confirmed"] != true {
		t.Fatal("child", err, task)
	}
	switch mode {
	case "pass", "smoke", "lost-start", "wrong-upload", "com260":
		if creates != 1 || starts != 1 || parent["state"] != "completed" || task["state"] != "completed" || len(rows) != len(plan.Steps) {
			t.Fatal("incomplete", creates, starts, parent, task)
		}
	case "failed", "stopped":
		if creates != 1 || starts != 1 || parent["state"] == "completed" || len(rows) != len(group)+1 || first["state"] != "completed" {
			t.Fatal("partial", parent, task)
		}
	case "wrong-job":
		if creates != 1 || starts != 1 || parent["state"] == "completed" || first["state"] == "completed" {
			t.Fatal("wrong terminal job", parent)
		}
		return
	default:
		if starts != 0 || creates != 1 && mode != "board" || mode == "board" && creates != 0 || parent["state"] == "completed" || len(rows) != len(group)+1 {
			t.Fatal("gate", creates, starts, parent, task)
		}
		return
	}
	b.insertReceipts(t, f, id, mode)
	pages, details := []object{}, []object{}
	for i, p := range b.pins {
		row := rows[i+1].(object)
		trial := row["attempts"].([]any)[0].(object)
		ref := json.Number(strconv.Itoa(501 + i))
		want := "completed"
		if mode == "stopped" && i >= 2 {
			want = "interrupted"
		}
		if mode == "failed" && i == 2 {
			want = "failed"
		}
		if row["case_code"] != p.Code || row["state"] != want || trial["task_id"] != id || trial["request_id"] != attempt["request_id"] || trial["status"] != task["state"] || trial["task_case_id"] != ref || row["task_case_id"] != ref || row["platform_task_id"] != json.Number("91") {
			t.Fatal("wrong member", i, row, task)
		}
		query := object{"task_id": id, "task_case_id": ref, "round_number": json.Number("1"), "status_only": true}
		page, err := api.Case(ctx, a, "get_team_test_round", query)
		if err != nil || page["task_case_id"] != ref || page["job_id"] != "91_1" {
			t.Fatal("page", i, page, err)
		}
		pages = append(pages, page)
		if want != "interrupted" {
			delete(query, "status_only")
			detail, err := api.Case(ctx, a, "get_team_test_round", query)
			if err != nil || detail["case_code"] != p.Code || child(detail, "round")["task_case_id"] != ref {
				t.Fatal("detail", i, err, detail)
			}
			if mode == "wrong-upload" && i == 0 {
				cmds, _ := detail["commands"].([]any)
				warnings, _ := detail["warnings"].([]any)
				if len(cmds) != 5 || len(child(detail, "script")) != 0 || len(warnings) == 0 || warnings[0] != "上传摘要与所选用例不一致，未归入本轮" {
					t.Fatal("foreign upload accepted", detail)
				}
				for _, cmd := range cmds {
					if cmd.(object)["phase"] == "upload" {
						t.Fatal("foreign upload in commands")
					}
				}
			} else {
				checkBatchCommands(t, detail, p, i)
			}
			details = append(details, detail)
		}
	}
	for _, bad := range []any{nil, json.Number("499"), "501", json.Number("0")} {
		q := object{"task_id": id, "round_number": json.Number("1")}
		if bad != nil {
			q["task_case_id"] = bad
		}
		if _, err := api.Case(ctx, a, "get_team_test_round", q); err == nil {
			t.Fatal("wrong selector", bad)
		}
	}
	if _, err := api.Case(ctx, a, "run_test_plan", args); err != nil || cfg.creates.Load() != 1 || cfg.starts.Load() != 1 {
		t.Fatal("replayed dispatch", err)
	}
}

func sampleUUID(i int) string {
	return fmt.Sprintf("01020304-0506-4708-890a-%012d", i+1)
}

// Insert synthetic Edge history into the fixture's private registry only.
// Reuse the job and reservation across all cases to test isolation. Late
// job-wide commands must not displace earlier per-round rows at the SQL limit.
func (b *batchFixture) insertReceipts(t *testing.T, f *apiFixture, id, mode string) {
	t.Helper()
	db, err := openFixtureRegistry(f.s)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var start, end float64
	if err = tx.QueryRowContext(t.Context(), "SELECT created,updated FROM tasks WHERE id=?", id).Scan(&start, &end); err != nil || end <= start {
		t.Fatal(err, start, end)
	}
	const lease = "abcde12345abcde12345abcde1234500"
	insert := func(idx int, kind string, receipt object) {
		at := start + (end-start)*float64(idx+1)/200
		tid := fmt.Sprintf("%024x", 10000+idx)
		result, _ := json.Marshal(object{kind + "_receipt": receipt, "_task_outcome": "observed"})
		if _, err := tx.ExecContext(t.Context(), `INSERT INTO tasks VALUES(?,?,'web','','completed','{}',?,'',?,?,0)`, tid, kind+"-command", string(result), at, at); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(t.Context(), "INSERT INTO task_targets VALUES(?,?,?)", tid, f.a.serial(), f.a.id); err != nil {
			t.Fatal(err)
		}
	}
	insert(0, "serial", object{"command": "echo __CH_PROBE__", "reservation_id": lease, "exit_code": 0})
	insert(1, "serial", object{"command": "echo unrelated", "reservation_id": lease, "exit_code": 0})
	for i, p := range b.pins {
		if mode == "stopped" && i >= 2 {
			break
		}
		path := "'/tmp/shell-cases/" + sampleUUID(i) + ".sh'"
		execute := "CASE_CODE=" + p.Code + " CASE_RUN_ID=" + sampleUUID(i) + " sh " + path
		kind := []string{"serial", "adb", "ssh"}[i%3]
		for j, cmd := range []string{"mkdir -p '/tmp/shell-cases'", "file=" + path + "\nsha256sum", "sh -n " + path, execute, "rm -f " + path} {
			idx := 2 + i*6 + j
			rcpt := object{"command": cmd, "exit_code": 0, "reservation_id": lease, "stdout": "", "stderr": "", "stdout_truncated_bytes": 0, "stderr_truncated_bytes": 0}
			if j == 1 {
				rcpt["stdin_size"], rcpt["stdin_sha256"], rcpt["script_preview"] = len(b.scripts[p.Code]), p.SHA, b.scripts[p.Code]
				if mode == "wrong-upload" && i == 0 {
					rcpt["stdin_sha256"] = b.pins[1].SHA
				}
			} else {
				rcpt["titanx"] = object{"job_id": "91_1", "command_id": fmt.Sprintf("part-%d", idx), "case_code": p.Code, "round": 1}
				if j == 3 && i == 1 {
					rcpt["command"], rcpt["stdin_role"], rcpt["script_preview"] = "cat", "command", cmd
				}
			}
			insert(idx, kind, rcpt)
		}
	}
	for j := range 23 {
		insert(120+j, "serial", object{"command": "echo unrelated", "exit_code": 0, "titanx": object{"job_id": "91_1", "command_id": fmt.Sprintf("other-%d", j)}})
	}
	// A different occurrence of the same job predating/following this task.
	insert(201, "serial", object{"command": "echo stale", "exit_code": 0, "titanx": object{"job_id": "91_1", "command_id": "old", "case_code": b.pins[0].Code, "round": 1}})
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func checkBatchCommands(t *testing.T, detail object, p stationcases.ReleaseReference, i int) {
	t.Helper()
	cmds, _ := detail["commands"].([]any)
	if len(cmds) != 6 || child(detail, "script")["stdin_sha256"] != p.SHA {
		t.Fatalf("unexpected command count or upload for %s: %v", p.Code, detail)
	}
	for j, want := range []string{"probe", "prepare", "upload", "syntax", "execute", "cleanup"} {
		cmd := cmds[j].(object)
		n := 0
		if j != 0 {
			n = 2 + i*6 + j - 1
		}
		if cmd["id"] != fmt.Sprintf("%024x", 10000+n) || cmd["phase"] != want || j == 0 && cmd["scope"] != "reservation" || j != 0 && j != 2 && (cmd["scope"] != "round" || cmd["case_code"] != p.Code || cmd["round"] != json.Number("1")) {
			t.Fatalf("case %s phase %s got %v", p.Code, want, cmd)
		}
	}
}
