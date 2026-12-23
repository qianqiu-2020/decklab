package stationapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/teamrounds"
)

// One intent per group, checkpointed on every member before the only POST.
// Keep the caseOnlyId local to the member even during a live refresh.
func (r *planRun) syncBatch() {
	if len(r.batch) == 0 {
		return
	}
	list, _ := r.batch[0]["attempts"].([]Object)
	if len(list) != 1 {
		return
	}
	for _, row := range r.batch[1:] {
		a := maps.Clone(list[0])
		if ref := row["task_case_id"]; ref != nil {
			a["task_case_id"] = ref
		} else {
			delete(a, "task_case_id")
		}
		row["attempts"] = []Object{a}
	}
}

func (r *planRun) finishBatch(err error) {
	r.syncBatch()
	now := time.Now().UnixMilli()
	for _, row := range r.batch {
		row["finished"] = now
		if row["state"] == "completed" {
			r.done++
			continue
		}
		if row["state"] == "running" {
			row["state"] = "interrupted"
		}
		if err != nil {
			row["message"] = err.Error()
		}
	}
	r.row = r.batch[len(r.batch)-1]
	r.batch = nil
}

func (r *planRun) runBatch(number int) error {
	attempt, err := r.intent("titanx", 0)
	if err != nil {
		return err
	}
	reply, e := r.session.Submit(r.ctx, r.board, "board-test", str(attempt, "request_id"), Object{"source": "titanx", "team_batch": number})
	task, err := r.wait(attempt, reply, e, nil, nil)
	if err != nil {
		return err
	}
	if task["state"] == "cancelled" && r.cancelled {
		return context.Canceled
	}
	if obj(task, "result")["platform_created"] == false {
		return errors.New("未创建团队计划，批次未执行")
	}
	for _, row := range r.batch {
		if row["state"] != "completed" || task["state"] != "completed" {
			return errors.New("团队批次未全部通过，请核对原任务下各用例的轮次")
		}
	}
	return nil
}

// Validate the entire map before crediting any individual case. The active
// receipt may only have reached the create or issue checkpoint.
func (r *planRun) batchProgress(attempt, task Object) error {
	result := obj(task, "result")
	if task["kind"] != "team-plan" || !oneBoard(task, r.board.Serial) {
		return r.unknown(attempt)
	}
	if !has(result, "cases") {
		if has(result, "platform_task_id") || has(attempt, "platform_task_id") || task["state"] == "completed" {
			return r.unknown(attempt)
		}
		return nil
	}
	raw, _ := json.Marshal(result["cases"])
	b, err := teamrounds.DecodeBatch(raw)
	if err != nil || len(b) != len(r.batch) || result["source"] != "titanx" || result["personal"] != true ||
		result["platform_plan"] != "DeckLab-"+str(task, "id") || result["platform_device"] != r.batch[0]["device_code"] {
		return r.unknown(attempt)
	}
	issued, final := b[0].Remote != 0, b[0].Completed != nil
	id, hasID := number64(result, "platform_task_id")
	if !b.Valid(b.Total(), issued, final) || hasID != (id > 0) || has(result, "platform_task_id") != hasID || issued && !hasID ||
		!optional(attempt, "platform_task_id", result["platform_task_id"]) {
		return r.unknown(attempt)
	}
	count, ok := number64(result, "completed_rounds")
	if final && (!ok || int(count) != b.Passed() || !observed(task) || result["cleanup_confirmed"] != true ||
		task["state"] != "completed" && task["state"] != "cancelled" && task["state"] != "failed") ||
		!final && has(result, "completed_rounds") || task["state"] == "completed" && !b.Complete() ||
		result["platform_created"] == false && (hasID || task["outcome"] != "not-issued" || result["cleanup_confirmed"] != true) {
		return r.unknown(attempt)
	}
	env := obj(result, "environment")
	for i, m := range b {
		row := r.batch[i]
		if fmt.Sprint(m.ID) != row["case_id"] || m.Code != row["case_code"] || m.Target != row["target"] || m.Project != row["project"] ||
			m.Project != result["project"] || m.Total != row["total_rounds"] || m.SHA != row["script_sha256"] ||
			row["device_code"] != result["platform_device"] || !optional(row, "task_case_id", m.Remote) {
			return r.unknown(attempt)
		}
		if chip := str(row, "chip"); hasID && chip != "" && (env["chip"] != chip || env["debian"] != true ||
			!stationadb.ValidBoot(str(env, "boot_id")) || row["release_check"] == "SYS-09" && env["memtester"] != true ||
			str(env, "medium") != str(row, "required_medium")) {
			return r.unknown(attempt)
		}
	}
	for i, m := range b {
		row := r.batch[i]
		if hasID {
			row["platform_task_id"], attempt["platform_task_id"] = result["platform_task_id"], result["platform_task_id"]
			if env != nil {
				row["environment"] = env
			}
		}
		if issued {
			row["task_case_id"] = m.Remote
		}
		if result["platform_created"] == false {
			row["platform_created"] = false
		}
		if clean, ok := result["cleanup_confirmed"].(bool); ok {
			row["team_cleanup_confirmed"] = clean
		}
		if final {
			row["job_id"], row["state"], row["completed_rounds"] = m.Job, m.State, *m.Completed
		}
	}
	if issued {
		attempt["task_case_id"] = b[0].Remote
	}
	return nil
}
