package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
)

// The collector commits each dispatch intent before the Web runner can call
// an existing action. A missing reply is never permission to try another lane.
type PlanSave func(Object) (bool, error)

const maxPlanAttempts = 256

type planRun struct {
	ctx                            context.Context
	session                        *Session
	board                          Attachment
	id                             string
	review                         PlanReview
	save                           PlanSave
	steps, done                    int
	report                         []Object
	batch                          []Object
	row                            Object
	attempts                       int
	degraded, cancelled, uncertain bool
	dispatched                     bool
	heartbeat                      time.Time
	previousVisual                 string
	temporary                      temporaryStep
}

func (s *Session) ExecutePlan(a Attachment, id string, plan CasePlan, review PlanReview, save PlanSave) {
	ctx, cancel := context.WithTimeout(context.Background(), 7*24*time.Hour+5*time.Minute)
	defer cancel()
	r := planRun{ctx: ctx, session: s, board: a, id: id, steps: len(plan.Steps), review: review, save: save}
	state, outcome, message := "interrupted", "unknown", "计划协调中断，请按原请求编号核对最后一个步骤"
	defer func() {
		// A worker must never bring down the station or retry a partially issued
		// action. Leave the exact intent in the journal if this save also fails.
		if recover() != nil {
			r.uncertain = true
		}
		_ = r.checkpoint(state, outcome, message)
	}()
	stopping := false
	for i, step := range plan.Steps {
		r.temporary = plan.temporaryStep(i)
		number, pos := stationcases.StepPlan(plan).BatchAt(i)
		if pos > 1 {
			continue
		}
		if number > 0 {
			group := plan.TeamBatches[number-1]
			for _, n := range group {
				r.appendStep(n-1, plan.Steps[n-1])
			}
			r.batch = r.report[i:]
			r.row = r.batch[0]
			err := r.runBatch(number)
			r.finishBatch(err)
			if err != nil {
				state, outcome, message = "failed", "observed", err.Error()
				if !r.dispatched {
					outcome = "not-issued"
				}
				if r.cancelled && errors.Is(err, context.Canceled) {
					state, message = "cancelled", "已停止后续步骤"
				}
				if r.uncertain || ctx.Err() != nil {
					state, outcome = "interrupted", "unknown"
				}
				return
			}
			if r.cancelled {
				state, outcome, message = "cancelled", "observed", "当前批次已结束，已取消后续步骤"
				return
			}
			continue
		}
		r.appendStep(i, step)
		err := r.execute(step)
		r.row["finished"] = time.Now().UnixMilli()
		if err != nil {
			if stopping {
				// Keep the original failed or cancelled test in its row.
				r.row["state"], r.row["message"] = "failed", err.Error()
				message += "。未确认临时文件清理"
				if r.uncertain || ctx.Err() != nil {
					state, outcome = "interrupted", "unknown"
					r.row["state"] = "interrupted"
				}
				return
			}
			state, message, outcome = "failed", err.Error(), "observed"
			if !r.dispatched {
				outcome = "not-issued"
			}
			if r.cancelled && errors.Is(err, context.Canceled) {
				state = "cancelled"
				message = "已停止后续步骤"
			}
			if r.uncertain || ctx.Err() != nil {
				state, outcome = "interrupted", "unknown"
			}
			r.row["state"], r.row["message"] = state, message
			if r.finishable(err) {
				stopping = true
				continue
			}
			return
		}
		r.row["state"] = "completed"
		r.done++
		if stopping {
			return
		}
		if r.cancelled && r.temporary.role != "prepare" && r.temporary.role != "test" {
			state, outcome, message = "cancelled", "observed", "当前步骤已结束，已取消后续步骤"
			return
		}
	}
	state, outcome, message = "completed", "verified", ""
}

func (r *planRun) checkpoint(state, outcome, message string) error {
	r.syncBatch()
	progress := Object{"phase": "case-plan", "done": r.done, "total": r.steps, "step": len(r.report), "degraded": r.degraded}
	if r.row != nil {
		progress["name"] = r.row["name"]
		for _, key := range []string{"dispatch_check", "directory_retries", "completed_rounds", "total_rounds", "platform_task_id", "desktop_transport", "desktop_connection", "session_handoff", "session_handoff_confirmed", "pinyin_input_confirmed", "desktop_cleanup_confirmed", "lease_released", "login_boot_id", "login_session"} {
			if value := r.row[key]; value != nil {
				progress[key] = value
			}
		}
		if attempts, _ := r.row["attempts"].([]Object); len(attempts) > 0 {
			for _, k := range []string{"channel", "task_id", "run_id", "platform_task_id", "status", "receipt_retries", "receipt_http_status"} {
				if v := attempts[len(attempts)-1][k]; v != nil {
					progress[k] = v
				}
			}
		}
	}
	active, e := r.save(Object{"state": state, "progress": progress, "report": r.report, "outcome": outcome, "message": message})
	if e != nil {
		r.uncertain = true
		return errors.New("无法确认计划回执，停止下发")
	}
	if !active {
		r.cancelled = true
	}
	r.heartbeat = time.Now()
	return nil
}

// Re-read only an explicitly degraded directory, before this step has a
// dispatch intent. Select revalidates the original caller on every read.
// Never restart the step, change the pinned target or retry a child request.
func (r *planRun) current() error {
	if r.stopRequested() {
		return context.Canceled
	}
	stop := func(reason, message string) error {
		r.row["dispatch_check"] = reason
		return errors.New(message)
	}
	unavailable := func() error {
		return stop("directory-unavailable", "暂时无法核对设备目录，已停止后续下发")
	}
	ctx, cancel := context.WithTimeout(r.ctx, 5*time.Second)
	defer cancel()
	retries, _ := r.row["directory_retries"].(int)
	for {
		next, err := r.session.Select(ctx, r.board.Key)
		var f *Failure
		if errors.As(err, &f) {
			if f.Status == 401 || f.Status == 403 {
				return stop("authorization-changed", "无法确认计划发起人的原授权，已停止后续下发")
			}
			return unavailable()
		}
		if err != nil || next.Key != r.board.Key || next.Serial != r.board.Serial || next.Connection != r.board.Connection ||
			next.Row["alive"] != true || next.Row["management_mode"] == "port" {
			return stop("identity-changed", "板卡身份或连接与预检不符，已停止后续下发")
		}
		if ctx.Err() != nil {
			return unavailable()
		}
		if !next.registryDegraded {
			if chip := str(r.row, "chip"); chip != "" && !next.releaseBoard(chip) {
				return stop("identity-changed", "当前板卡型号与发版预检不一致，已停止下发")
			}
			if r.row["dispatch_check"] == "directory-retrying" {
				if err := r.directoryCheckpoint("directory-recovered"); err != nil {
					return err
				}
				if ctx.Err() != nil {
					return unavailable()
				}
			}
			return nil
		}
		if retries >= 2 || r.row["attempts"] != nil {
			return unavailable()
		}

		if err := r.directoryCheckpoint("directory-retrying"); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return unavailable()
		case <-time.After(time.Duration(retries+1) * 200 * time.Millisecond):
		}
		retries++
		r.row["directory_retries"] = retries
	}
}

// Check for cancellation on both sides of the wait, before creating any
// child intent. Rechecking the directory never counts as a transport try.
func (r *planRun) directoryCheckpoint(status string) error {
	r.row["dispatch_check"] = status
	outcome := "not-issued"
	if r.dispatched {
		outcome = "observed"
	}
	if err := r.checkpoint("running", outcome, ""); err != nil {
		delete(r.row, "dispatch_check")
		return err
	}
	if r.stopRequested() {
		r.row["dispatch_check"] = "cancelled"
		return context.Canceled
	}
	return nil
}

func (r *planRun) execute(step CaseStep) error {
	if err := r.verifyMixed(step); err != nil {
		return err
	}
	if err := r.current(); err != nil {
		return err
	}
	if r.temporary.role == "cleanup" && (len(r.report) < 3 || r.report[len(r.report)-2]["temporary_stopped"] != true) {
		return errors.New("临时工具使用状态未确认，未执行清理")
	}
	if err := r.verifyUpload(); err != nil {
		return err
	}
	if len(step.Systems) > 0 {
		if err := r.runShell(step, true); err != nil {
			return err
		}
	}
	switch step.Kind {
	case "check":
		return nil
	case "shell", "pc":
		return r.runShell(step, false)
	case "flash":
		return r.flash(step)
	case "visual":
		return r.visual(step)
	}
	caseID := any(step.CaseID)
	tool, channel := "run_local_test_case", "adb"
	if step.Kind == "titanx" {
		tool, channel, caseID = "run_team_test_case", "titanx", json.Number(step.CaseID)
	}
	return r.runCase(step, channel, tool, caseID)
}

func (r *planRun) runCase(step CaseStep, channel, tool string, caseID any) error {
	attempt, e := r.intent(channel, 0)
	if e != nil {
		return e
	}
	args := Object{"request_id": attempt["request_id"], "connection_id": r.board.Connection, "case_id": caseID, "rounds": max(1, step.Rounds)}
	if step.Revision > 0 {
		args["case_revision"] = step.Revision
	}
	// The default project and reviewed board version can change during a
	// long run. Bind both to what the caller actually reviewed.
	meta := r.review.Items[r.done]
	if code := str(meta, "code"); step.Kind == "titanx" && code != "" {
		args["case_code"] = code
	}
	if project := str(meta, "project"); project != "" {
		args["project"] = project
	}
	if step.Kind == "titanx" && meta["target"] == "board" && str(meta, "script_sha256") != "" {
		args["board_script_sha256"] = meta["script_sha256"]
	}
	if step.ScriptSHA != "" {
		args["script_sha256"] = step.ScriptSHA
	}
	if step.VisualSHA != "" {
		args["visual_sha256"] = step.VisualSHA
	}
	r.row["total_rounds"] = args["rounds"]
	reply, err := r.session.Case(r.ctx, r.board, tool, args)
	task, e := r.wait(attempt, reply, err, nil, &step)
	if e != nil {
		return e
	}
	result := obj(task, "result")
	if step.Kind == "titanx" && result["platform_created"] == false {
		// A rejection before the durable creation intent is distinct from
		// losing the reply to a possible platform write. Only the former
		// can finish a previously verified temporary preparation.
		total, ok := number64(result, "total_rounds")
		if task["kind"] != "team-plan" || task["outcome"] != "not-issued" ||
			(task["state"] != "failed" && task["state"] != "cancelled") || result["cleanup_confirmed"] != true ||
			result["source"] != "titanx" || result["personal"] != true || fmt.Sprint(result["case_id"]) != step.CaseID ||
			!ok || total != int64(max(1, step.Rounds)) || has(result, "platform_task_id") || has(result, "completed_rounds") ||
			has(r.row, "platform_task_id") || has(r.row, "completed_rounds") {
			return r.unknown(attempt)
		}
		r.row["platform_created"] = false
		if r.temporary.role == "test" {
			r.row["temporary_stopped"] = true
		}
		if task["state"] == "cancelled" && r.cancelled {
			return context.Canceled
		}
		return errors.New("未创建 TitanX 计划，未执行用例，请核对原任务的拒绝原因")
	}
	if r.temporary.role == "test" {
		if task["kind"] != "team-plan" || !observed(task) || result["cleanup_confirmed"] != true || r.row["platform_task_id"] == nil ||
			!slices.Contains([]string{"completed", "failed", "cancelled"}, str(task, "state")) {
			return r.unknown(attempt)
		}
		r.row["temporary_stopped"] = true
	}
	if task["state"] != "completed" || !observed(task) || result["ok"] == false || result["cleanup_confirmed"] == false {
		return errors.New("用例未通过，请查看原任务和逐轮结果")
	}
	if meta["release_check"] != nil && result["cleanup_confirmed"] != true {
		return r.unknown(attempt)
	}
	rounds, ok := number64(result, "completed_rounds")
	if !ok || rounds != int64(max(1, step.Rounds)) {
		return errors.New("通过轮数与计划不一致，请查看原任务")
	}
	return nil
}

// Check the binding before showing a platform link or counting any rounds.
// A failed or interrupted run can still have valid, independently verified work.
func (r *planRun) caseProgress(step CaseStep, attempt, task Object) error {
	result := obj(task, "result")
	if !has(result, "completed_rounds") && !has(result, "platform_task_id") {
		return nil
	}
	meta := r.review.Items[r.done]
	if step.Kind == "local" {
		rev, _ := number64(result, "case_revision")
		if task["kind"] != "board-test" || result["case"] != step.CaseID || rev != step.Revision || has(result, "platform_task_id") {
			return r.unknown(attempt)
		}
	} else if !slices.Contains([]string{"board-test", "team-plan"}, str(task, "kind")) ||
		result["source"] != "titanx" || fmt.Sprint(result["case_id"]) != step.CaseID ||
		str(meta, "code") != "" && result["case_code"] != meta["code"] ||
		meta["personal"] == true && (result["personal"] != true || result["project"] != meta["project"] ||
			str(meta, "script_sha256") != "" && (result["script_sha256"] != meta["script_sha256"] || result["target"] != meta["target"]) ||
			step.VisualSHA != "" && result["visual_sha256"] != step.VisualSHA) {
		return r.unknown(attempt)
	}
	want := int64(max(1, step.Rounds))
	if n, ok := number64(result, "total_rounds"); has(result, "total_rounds") && (!ok || n != want) {
		return errors.New("原任务总轮数与计划不一致，请核对回执")
	}
	if has(result, "platform_task_id") {
		id, ok := number64(result, "platform_task_id")
		if !ok || id <= 0 || !optional(attempt, "platform_task_id", result["platform_task_id"]) {
			return r.unknown(attempt)
		}
		attempt["platform_task_id"], r.row["platform_task_id"] = result["platform_task_id"], result["platform_task_id"]
		if chip := str(meta, "chip"); chip != "" {
			env := obj(result, "environment")
			if result["platform_device"] != meta["device_code"] || env["chip"] != chip || env["debian"] != true || !stationadb.ValidBoot(str(env, "boot_id")) ||
				step.Temporary != nil && env["boot_id"] != step.Temporary.BootID ||
				str(env, "medium") != str(meta, "required_medium") || meta["release_check"] == "SYS-09" && env["memtester"] != true {
				return r.unknown(attempt)
			}
			r.row["environment"] = env
		}
	}
	if has(result, "completed_rounds") {
		if n, ok := number64(result, "completed_rounds"); !ok || n < 0 || n > want ||
			meta["release_check"] != nil && !has(result, "platform_task_id") {
			return r.unknown(attempt)
		}
		r.row["completed_rounds"] = result["completed_rounds"]
	}
	return nil
}

func observed(task Object) bool {
	return slices.Contains([]string{"acknowledged", "observed", "verified"}, str(task, "outcome"))
}

func (r *planRun) intent(channel string, command int) (Object, error) {
	if r.attempts >= maxPlanAttempts {
		return nil, errors.New("计划已达到 256 次下发上限，请拆分后续步骤")
	}
	if err := r.current(); err != nil {
		return nil, err
	}
	r.attempts++
	attempt := Object{"request_id": fmt.Sprintf("case-%s-%d", r.id, r.attempts), "started": time.Now().UnixMilli(),
		"channel": channel, "status": "submitting"}
	if command > 0 {
		attempt["command_index"] = command
	}
	if channel == "desktop" {
		attempt["run_id"] = RandomID(16)
		delete(attempt, "request_id")
	}
	attempts, _ := r.row["attempts"].([]Object)
	r.row["attempts"] = append(attempts, attempt)
	if e := r.checkpoint("running", "issued", ""); e != nil {
		return nil, e
	}
	if r.stopRequested() {
		attempt["status"] = "not-issued"
		return nil, context.Canceled
	}
	return attempt, nil
}

func (r *planRun) pause(d time.Duration) error {
	select {
	case <-r.ctx.Done():
		return r.ctx.Err()
	case <-time.After(d):
	}
	if time.Since(r.heartbeat) > 30*time.Second {
		return r.checkpoint("running", "issued", "")
	}
	return nil
}

func (r *planRun) unknown(attempt Object) error {
	r.uncertain = true
	attempt["status"], attempt["outcome"] = "unknown", "unknown"
	return errors.New("执行结果未确认，请按原编号核对回执，未重发")
}

func (r *planRun) rejected(attempt Object, err error) error {
	var f *Failure
	if !errors.As(err, &f) || !f.Rejected || f.Detail["outcome"] == "unknown" || f.Detail["code"] == "visual-run-unconfirmed" {
		return r.unknown(attempt)
	}
	attempt["status"], attempt["http_status"], attempt["outcome"] = "not-issued", f.Status, "not-issued"
	if f.Status == 409 && f.Detail["code"] == "transport-unavailable" && f.Detail["outcome"] == "not-issued" {
		attempt["reason"] = "transport-unavailable"
		return errUnavailableLane
	}
	switch f.Status {
	case 403:
		return errors.New("当前授权不允许该操作")
	case 423:
		return errors.New("板卡已有占用或待恢复操作")
	case 409:
		return errors.New("当前条件与步骤要求不符，请核对版本、接线和连接")
	default:
		return errors.New("工位拒绝了该步骤，请核对参数和授权")
	}
}

// A child that has already been accepted may still be running while the
// collector is unavailable. Retry only its GET, with the same caller and ID.
// The normal wait loop revalidates the entire receipt before using it.
func (r *planRun) readChild(attempt Object, id string) (Object, error) {
	query := Object{"id": id}
	reply, err := r.session.Get(r.ctx, r.board, "/api/task", query)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable {
		return reply, err
	}
	attempt["receipt_http_status"] = failure.Status
	ctx, cancel := context.WithTimeout(r.ctx, 25*time.Second)
	defer cancel()
	for _, delay := range [...]time.Duration{250 * time.Millisecond, time.Second, 3 * time.Second, 6 * time.Second, 12 * time.Second} {
		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(delay):
		}
		if ctx.Err() != nil {
			return nil, err
		}
		retries, _ := attempt["receipt_retries"].(int)
		attempt["receipt_retries"] = retries + 1
		reply, err = r.session.Get(ctx, r.board, "/api/task", query)
		if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable {
			break
		}
	}
	return reply, err
}

func (r *planRun) wait(attempt, reply Object, err error, usb Object, step *CaseStep) (Object, error) {
	defer func() { attempt["finished"] = time.Now().UnixMilli() }()
	if err != nil {
		return nil, r.rejected(attempt, err)
	}
	request := str(attempt, "request_id")
	delay := 250 * time.Millisecond
	for {
		result, e := readReceipt(reply, request)
		if e != nil || !receiptID.MatchString(result.id) || !optional(attempt, "task_id", result.id) {
			return nil, r.unknown(attempt)
		}
		task := result.task
		if attempt["command_session_id"] != nil && (task["command_session_id"] != attempt["command_session_id"] ||
			task["command_index"] != attempt["command_index"]) {
			return nil, r.unknown(attempt)
		}
		if usb == nil {
			if !matchedAttachment(task, r.board) {
				return nil, r.unknown(attempt)
			}
		} else {
			refs := list(task, "flash_targets")
			if len(refs) != 1 {
				return nil, r.unknown(attempt)
			}
			ref, _ := refs[0].(Object)
			if ref["target_id"] != usb["target_id"] || ref["generation"] != usb["target_generation"] ||
				has(task, "board_targets") && !oneBoard(task, r.board.Serial) {
				return nil, r.unknown(attempt)
			}
		}
		first := attempt["task_id"] == nil
		attempt["task_id"], attempt["status"], attempt["outcome"] = result.id, result.state, result.outcome
		if result.outcome != "not-issued" {
			r.dispatched = true
		}
		if len(r.batch) > 0 {
			if err := r.batchProgress(attempt, task); err != nil {
				return nil, err
			}
		}
		if step != nil {
			if e = r.caseProgress(*step, attempt, task); e != nil {
				return nil, e
			}
		}
		if attempt["channel"] == "flash" {
			if task["kind"] != "flash" || obj(task, "flash")["plan_id"] != r.row["plan_id"] {
				return nil, r.unknown(attempt)
			}
			details := obj(task, "result")
			for _, k := range []string{"write_result", "verify_result", "boot_result", "ec_result", "component_results"} {
				if v := details[k]; v != nil {
					r.row[k] = v
				}
			}
		}
		if !result.active() {
			if result.outcome == "unknown" || result.outcome == "issued" || obj(task, "result")["cleanup_confirmed"] == false {
				return nil, r.unknown(attempt)
			}
			return task, nil
		}
		if first || time.Since(r.heartbeat) > 10*time.Second {
			if e = r.checkpoint("running", "issued", ""); e != nil {
				return nil, e
			}
		}
		// Cancellation stops future steps. The current child still owns its
		// cleanup. In particular, never interrupt USB writes or retry commands.
		if r.pause(delay) != nil {
			return nil, r.unknown(attempt)
		}
		delay = min(5*time.Second, delay*2)
		reply, e = r.readChild(attempt, result.id)
		if e != nil {
			return nil, r.unknown(attempt)
		}
	}
}

func verifiedUSB(connection Object) bool {
	return connection["transport"] == "usb" && connection["provider"] == "rdp" && stationadb.ValidBoot(str(connection, "boot_id"))
}

func (r *planRun) visual(step CaseStep) error {
	a, err := r.intent("desktop", 0)
	if err != nil {
		return err
	}
	defer func() { a["finished"] = time.Now().UnixMilli() }()
	args := Object{"device": r.board.Key, "connection_id": r.board.Connection, "run_id": a["run_id"],
		"revision": step.Catalog, "stage": step.Stage, "case_id": step.CaseID}
	if step.VisualSHA != "" {
		args["visual_sha256"] = step.VisualSHA
	}
	if code := str(r.review.Items[r.done], "code"); strings.HasPrefix(step.Stage, "team-") && code != "" {
		args["case_code"] = code
	}
	if step.DesktopTransport != "" {
		args["desktop_transport"] = step.DesktopTransport
	}
	if step.LoginRequired() {
		args["login_account_revision"] = r.review.login
	}
	ctx := r.ctx
	link := stationcases.LoginSequence{InitialUserRunID: step.InitialUserRunID, Plan: r.id, Step: r.done + 1, Previous: r.previousVisual, Handoff: str(r.row, "session_handoff")}
	profile := str(r.row, "release_check")
	shared, setup := profile != "", profile != "" && step.Stage == "team-setup"
	boot := ""
	if shared && (step.DesktopTransport != "usb" || !receiptID.MatchString(r.id) || r.row["chip"] != "K1" || r.row["project"] != "K3" || str(r.row, "device_code") == "") {
		return visualSelectionError(stationcases.K1VisualSuite(step))
	}
	if setup {
		if r.done > 0 && r.report[r.done-1]["stage"] == "team-setup" {
			prev := r.report[r.done-1]
			connection := obj(prev, "desktop_connection")
			if prev["state"] != "completed" || prev["device_code"] != r.row["device_code"] || !verifiedUSB(connection) {
				return errSetupSelection
			}
			boot = str(connection, "boot_id")
		}
		ctx = stationcases.WithSetupBinding(ctx, stationcases.SetupBinding{Plan: r.id, Step: r.done + 1, Key: r.board.Key, Serial: r.board.Serial, Connection: r.board.Connection, Device: str(r.row, "device_code"), Profile: str(r.row, "release_check"), Boot: boot})
	} else if shared {
		if link.Previous != "" {
			if r.done < 1 {
				return errLoginSelection
			}
			prev := r.report[r.done-1]
			attempts, _ := prev["attempts"].([]Object)
			connection := obj(prev, "desktop_connection")
			boot = str(connection, "boot_id")
			if prev["state"] != "completed" || prev["stage"] != step.Stage || prev["release_check"] != stationcases.K1LoginRule(profile).Previous ||
				prev["device_code"] != r.row["device_code"] || prev["login_boot_id"] != boot || !verifiedUSB(connection) ||
				prev["session_handoff_confirmed"] != true || prev["desktop_cleanup_confirmed"] != true || prev["lease_released"] != true ||
				len(attempts) != 1 || attempts[0]["run_id"] != link.Previous || attempts[0]["status"] != "completed" {
				return errLoginSelection
			}
		}
		link.Release = &stationcases.LoginBinding{Key: r.board.Key, Serial: r.board.Serial, Connection: r.board.Connection, Device: str(r.row, "device_code"), Profile: profile, Boot: boot}
		if !link.ValidRelease() || link.Release.Stage() != step.Stage {
			return errLoginSelection
		}
	}
	// A single automatic login still needs a parent and step on its
	// receipt, even though it has no previous case or next handoff.
	autoLogin := r.review.autoSetup && step.LoginRequired()
	linked := autoLogin || link.InitialUserRunID != "" || link.Release != nil || link.Handoff != "" || link.Previous != ""
	if linked {
		if !stationcases.LoginStage(step.Stage) || !receiptID.MatchString(r.id) {
			return errors.New("桌面交接与当前计划不符")
		}
		ctx = stationcases.WithLoginSequence(ctx, link)
	}
	data, e := r.session.Visual(ctx, "start_visual_case_run", args)
	if e != nil {
		return r.rejected(a, e)
	}
	for {
		if r.row["project"] == "Debian" && (data["project"] != "Debian" || data["chip"] != r.row["chip"] ||
			data["device_code"] != r.row["device_code"] || data["visual_sha256"] != step.VisualSHA) {
			return r.unknown(a)
		}
		if shared {
			index, ok := number64(data, "plan_step")
			if !ok || data["plan_task_id"] != r.id || index != int64(r.done+1) || data["release_check"] != r.row["release_check"] ||
				data["chip"] != "K1" || data["project"] != "K3" || data["device_code"] != r.row["device_code"] || data["visual_sha256"] != step.VisualSHA ||
				str(data, "previous_boot_id") != boot || setup && data["login"] != nil {
				return r.unknown(a)
			}
		}
		if linked {
			index, ok := number64(data, "plan_step")
			if !ok || index != int64(link.Step) || data["plan_task_id"] != link.Plan ||
				str(data, "previous_run_id") != link.Previous || str(data, "session_handoff") != link.Handoff {
				return r.unknown(a)
			}
		}
		if str(data, "initial_user_run_id") != link.InitialUserRunID || has(data, "initial_user_run_id") != (link.InitialUserRunID != "") {
			return r.unknown(a)
		}
		target := obj(data, "board")
		if data["run_id"] != a["run_id"] || target["serial"] != r.board.Serial || target["connection_id"] != r.board.Connection ||
			data["desktop_transport"] != args["desktop_transport"] || has(args, "case_code") && args["case_code"] != data["case_code"] ||
			target["key"] != r.board.Key || data["case_id"] != step.CaseID || data["stage"] != step.Stage || data["revision"] != step.Catalog {
			return r.unknown(a)
		}
		r.dispatched = true
		a["status"] = data["state"]
		if connection := obj(data, "desktop_connection"); connection != nil {
			// Only use the runner's observed session. A requested route or
			// an ADB boot check alone does not prove a desktop connection.
			if step.DesktopTransport != "" && (!verifiedUSB(connection) ||
				r.row["desktop_connection"] != nil && obj(r.row, "desktop_connection")["boot_id"] != connection["boot_id"]) {
				return r.unknown(a)
			}
			if r.row["desktop_connection"] == nil {
				r.row["desktop_connection"] = fields(connection, []string{"transport", "provider", "display_kind", "boot_id"})
				if data["state"] == "running" {
					if err := r.checkpoint("running", "unknown", ""); err != nil {
						return r.unknown(a)
					}
				}
			}
		}
		if data["state"] != "running" {
			break
		}
		if r.pause(2*time.Second) != nil {
			return r.unknown(a)
		}
		data, e = r.session.Visual(r.ctx, "get_visual_case_run", Object{"run_id": a["run_id"]})
		if e != nil {
			return r.unknown(a)
		}
	}
	for _, key := range []string{"session_handoff_confirmed", "desktop_cleanup_confirmed", "lease_released"} {
		if value, ok := data[key].(bool); ok {
			r.row[key] = value
		}
	}
	pinyin := stationcases.IsPinyin(step.CaseID, str(args, "case_code"), step.VisualSHA)
	if (link.Release != nil || pinyin || has(r.row, "desktop_profile")) && data["lease_released"] == true && !stationcases.MatchingVisualRelease(r.board.Serial, obj(data, "lease"), obj(data, "released_lease")) {
		r.row["lease_released"] = false
		return r.unknown(a)
	}
	if data["lease_released"] != true || data["desktop_cleanup_confirmed"] != true || data["state"] == "interrupted" {
		return r.unknown(a)
	}
	results := list(data, "results")
	if data["state"] != "completed" || len(results) == 0 || data["error"] != nil || strings.HasPrefix(step.Stage, "team-") && data["team_verdict"] != "PASS" {
		return errors.New("桌面步骤未通过，请查看 AI 执行记录")
	}
	if pinyin {
		if data["pinyin_input_confirmed"] != true || !stationcases.PinyinReceipts(data) {
			return r.unknown(a)
		}
		r.row["pinyin_input_confirmed"] = true
	}
	if id := str(r.row, "desktop_profile"); id != "" {
		probe := stationcases.DesktopProbe(id)
		if step.VisualSHA != data["visual_sha256"] || r.row["device_code"] != data["device_code"] ||
			r.row["chip"] != data["chip"] || id != stationcases.VisualProfile(str(obj(data, "team_case"), "prerequisite")) ||
			!stationcases.VerifiedDesktopResults(data, step.CaseID, probe) {
			return r.unknown(a)
		}
	}
	if link.Release != nil && !stationcases.VerifiedLoginResults(data, step.CaseID, profile, str(obj(data, "desktop_connection"), "boot_id")) {
		return r.unknown(a)
	}
	if setup && !verifiedSetupResult(data, step, boot) {
		return r.unknown(a)
	}
	if step.Stage == "login-desktop" {
		// A local desktop check must include the original sign-in plus the
		// requested assertion. Never infer either from the other.
		cases := list(data, "cases")
		if len(cases) != 2 || len(results) != 2 {
			return r.unknown(a)
		}
		signIn, _ := cases[0].(Object)
		check, _ := cases[1].(Object)
		loginResult, _ := results[0].(Object)
		checkResult, _ := results[1].(Object)
		if signIn["session"] != "login" || signIn["login_action"] != "sign-in" || str(signIn, "id") == "" || signIn["id"] != loginResult["id"] ||
			check["session"] != "desktop" || check["id"] != step.CaseID || checkResult["id"] != step.CaseID {
			return r.unknown(a)
		}
		if loginResult["verdict"] != "PASS" || checkResult["verdict"] != "PASS" {
			return errors.New("登录或桌面断言未通过，已停止后续步骤")
		}
	}
	if link.InitialUserRunID != "" || autoLogin {
		boot := r.review.initialBoot
		if link.InitialUserRunID == "" {
			if !visualRunID.MatchString(str(obj(data, "test_setup"), "run_id")) || !verifiedUSB(obj(data, "desktop_connection")) {
				return r.unknown(a)
			}
			boot = str(obj(data, "desktop_connection"), "boot_id")
		}
		if boot == "" || obj(data, "login")["boot_id"] != boot || obj(data, "desktop_connection")["boot_id"] != boot ||
			!stationcases.MatchingVisualRelease(r.board.Serial, obj(data, "lease"), obj(data, "released_lease")) {
			return r.unknown(a)
		}
		exit := obj(data, "initial_user_desktop_exit")
		if link.Handoff == "" && !stationcases.VerifiedInitialExit(exit) || link.Handoff != "" && has(data, "initial_user_desktop_exit") {
			return r.unknown(a)
		}
	}
	if link.Handoff != "" && data["session_handoff_confirmed"] != true {
		return r.unknown(a)
	}
	if linked || step.Stage == "login-desktop" {
		login := obj(data, "login")
		resume := link.Previous != "" && r.report[r.done-1]["session_handoff"] == "lock"
		if (login["resumed"] == true) != resume || !verifiedPlanLogin(login, link, r.report) {
			return r.unknown(a)
		}
	}
	connection := obj(data, "desktop_connection")
	if step.DesktopTransport != "" && (!verifiedUSB(connection) ||
		step.LoginRequired() && obj(data, "login")["boot_id"] != connection["boot_id"]) {
		return r.unknown(a)
	}
	selected := false
	for _, v := range results {
		item, _ := v.(Object)
		if actual := obj(item, "desktop_connection"); step.DesktopTransport != "" && actual != nil &&
			(!verifiedUSB(actual) || actual["boot_id"] != connection["boot_id"]) {
			return r.unknown(a)
		}
		if item["verdict"] != "PASS" {
			return errors.New("桌面断言未通过，请查看对应步骤和截图")
		}
		selected = selected || item["id"] == step.CaseID
	}
	if !selected && !strings.HasPrefix(step.Stage, "team-") {
		return r.unknown(a)
	}
	r.previousVisual = ""
	if link.Handoff != "" {
		r.previousVisual = str(a, "run_id")
	}
	return nil
}

// Cross-check the worker receipt before chaining another run. No credentials
// or account fingerprints are copied into the parent task.
func verifiedPlanLogin(login Object, link stationcases.LoginSequence, report []Object) bool {
	boot := str(login, "boot_id")
	if login["executor"] != "GNOME" || login["desktop_cleanup_confirmed"] != true || boot == "" ||
		link.Step < 1 || link.Step > len(report) || link.Previous != "" && link.Step < 2 {
		return false
	}
	row := report[link.Step-1]
	row["login_boot_id"] = boot
	if v := obj(login, "desktop_handoff"); v != nil {
		if v["boot_id"] != boot || str(v, "session") == "" || link.Handoff == "verify-empty" {
			return false
		}
		row["login_session"] = v["session"]
	} else if link.Handoff == "lock" || link.Handoff == "logout" || row["stage"] == "team-login-desktop" || row["stage"] == "login-desktop" {
		return false
	}
	if link.Previous == "" {
		return true
	}
	prev := report[link.Step-2]
	if prev["login_boot_id"] != boot {
		return false
	}
	switch prev["session_handoff"] {
	case "lock":
		return prev["login_session"] != nil && prev["login_session"] == row["login_session"]
	case "logout":
		return str(prev, "login_session") != "" && str(row, "login_session") != "" && prev["login_session"] != row["login_session"]
	case "verify-empty":
		return prev["login_session"] == nil
	}
	return false
}

func (r *planRun) appendStep(i int, step CaseStep) {
	r.row = Object{"step": i + 1, "kind": step.Kind, "state": "running", "started": time.Now().UnixMilli(),
		"name": textOr(r.review.Items[i], "name", str(r.review.Items[i], "title")), "target": r.review.Items[i]["target"]}
	if step.CaseID != "" {
		r.row["case_id"] = step.CaseID
	}
	if step.AfterFlash {
		r.row["after_flash"] = true
	}
	if code := str(r.review.Items[i], "code"); code != "" {
		r.row["case_code"] = code
	}
	if device := str(r.review.Items[i], "device_code"); device != "" {
		r.row["device_code"] = device
	}
	for _, key := range []string{"team_batch", "batch_index", "total_rounds", "temporary_role", "temporary_upload", "temporary_command_sha256", "mixed_id", "mixed_revision", "mixed_name", "mixed_step", "project", "release_check", "chip", "required_medium", "required_system", "required_desktop", "script_channels", "script_sha256", "visual_sha256", "execution_mode", "stage", "setup_profile", "desktop_profile", "desktop_probe", "desktop_transport", "initial_user_run_id", "session_handoff", "fixture", "image", "firmware", "verify", "skip_ec", "target_storage", "revision", "wiring_revision"} {
		if v := r.review.Items[i][key]; v != nil {
			r.row[key] = v
		}
	}
	r.report = append(r.report, r.row)
}
