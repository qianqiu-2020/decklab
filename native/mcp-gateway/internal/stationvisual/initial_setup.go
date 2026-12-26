//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"time"
)

// Only the private reserved USB path can ever handle an initial account.
// The model, normal desktop input, chat history and shell jobs do not
// participate in this operation.
const InitialUserSupported = true
const initialUserPath = "/api/desktop/reserved-initial-user"

func (w *execution) initialStep(ctx context.Context, phase string) (Object, error) {
	id := str(w.record, "run_id")
	boot := str(w.record, "boot_id")
	payload := Object{"sid": w.teamDesktop.SessionID, "run_id": id, "boot_id": boot, "phase": phase}
	if phase == "prepare" {
		payload["username"] = w.account["username"]
	}
	if phase == "submit" {
		// The durable boundary must precede handing the password to the
		// wizard. GNOME writes the account on *entering* Summary.
		payload["secret"] = w.account["password"]
		defer delete(payload, "secret")
	}
	value, err := w.backend.request(ctx, initialUserPath, payload, true)
	if err != nil || value["run_id"] != id || value["boot_id"] != boot || value["phase"] != phase {
		w.safe = rejected(err)
		return nil, problem(409, "首次设置的操作结果未确认，请按原运行号核对，不要再次提交")
	}
	return value, nil
}

// Only the collector can confirm the user, role and active session. Never
// publish the private uid or copy free-form responses into the run record.
func (w *execution) initialObservation(obs Object) bool {
	entry := obj(w.record, "initial_user")
	uid := str(obs, "uid")
	if obs["account_confirmed"] != true || !validInitialUID(uid) ||
		has(w.record, "initial_uid") && uid != str(w.record, "initial_uid") {
		return false
	}
	w.record["initial_uid"] = uid
	entry["state"] = "created"
	entry["account_confirmed"] = true
	entry["administrator_confirmed"] = obs["administrator_confirmed"] == true
	entry["wizard_closed"] = obs["wizard_closed"] == true
	switch obs["session_state"] {
	case "empty", "active", "unknown":
		entry["session_state"] = obs["session_state"]
	default:
		entry["session_state"] = "unknown"
	}
	return entry["administrator_confirmed"] == true
}

func (w *execution) createInitialUser(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 200*time.Second)
	defer cancel()
	entry := obj(w.record, "initial_user")
	if err := w.checkpoint(); err != nil {
		return err
	}
	w.backend.initialRun = str(w.record, "run_id")
	w.teamDesktop = w.backend.newDesktop(str(w.board, "serial"), "interact", "", false, nil)
	if err := w.teamDesktop.OpenReserved(ctx, true, false); err != nil {
		return err
	}
	w.record["desktop_connection"] = w.teamDesktop.Connection
	if err := w.checkpoint(); err != nil {
		return err
	}
	prepared, err := w.initialStep(ctx, "prepare")
	if err != nil {
		return err
	}
	if prepared["status"] != "ready" {
		return problem(409, "未确认空白首次设置向导，请核对单屏显示、语言页、账号和 USB 连接")
	}
	if err = w.checkAccountRevision(); err != nil {
		return err
	}
	entry["state"] = "unconfirmed"
	entry["submission_started"] = true
	if err = w.checkpoint(); err != nil {
		return err
	}
	saved, err := w.initialStep(ctx, "submit")
	if err != nil {
		w.readInitialAfterLoss(ctx)
		return err
	}
	if !w.initialObservation(saved) || saved["status"] != "created" || saved["wizard_closed"] != false {
		if saved["status"] == "stopped" {
			w.readInitialAfterLoss(ctx)
		}
		return problem(409, "未确认向导已保存唯一的首个管理员，请先核对原运行和本板账号")
	}
	if err = w.checkpoint(); err != nil {
		return err
	}
	if err = w.checkAccountRevision(); err != nil {
		return err
	}
	ended, err := w.initialStep(ctx, "finish")
	if err != nil {
		w.readInitialAfterLoss(ctx)
		return err
	}
	if !w.initialObservation(ended) || ended["status"] != "finished" ||
		ended["wizard_closed"] != true || ended["session_state"] != "empty" {
		if ended["status"] == "stopped" {
			w.readInitialAfterLoss(ctx)
		}
		return problem(409, "账号已创建，请核对向导是否结束，并正常注销本次新用户的桌面")
	}
	if err = w.checkAccountRevision(); err != nil {
		return err
	}
	return w.checkpoint()
}

func (w *execution) readInitialAfterLoss(ctx context.Context) {
	safe := w.safe
	observation, err := w.initialStep(ctx, "observe")
	if err == nil {
		w.initialObservation(observation)
		// Reading an account does not prove an earlier command stopped.
		w.safe = safe || observation["operation_idle"] == true
	} else {
		w.safe = false
	}
}

func (w *execution) checkAccountRevision() error {
	s := w.service
	s.mu.Lock()
	defer s.mu.Unlock()
	current, revision, err := s.loginAccount(str(w.board, "serial"), str(w.account, "revision"))
	if err != nil || current == nil || current["username"] != w.account["username"] ||
		w.record["principal"] != "web" && current["allow_mcp"] != true ||
		digest([]byte(str(w.record, "run_id")+revision)) != w.record["account_binding"] {
		obj(w.record, "initial_user")["account_revision_confirmed"] = false
		return problem(409, "专用账号修订已变化，请核对原运行")
	}
	return nil
}
