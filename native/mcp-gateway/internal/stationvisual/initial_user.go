//go:build decklab_registry_slice

package stationvisual

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strconv"

	"decklab/mcp-gateway/internal/stationcases"
)

// Look in the existing run store, including after a browser restart. A
// changed connection must not turn a pending submission into a new one.
// Hold s.mu through admission so two tabs cannot race the first checkpoint.
func (s *Service) initialRunLocked(serial, boot string) (string, error) {
	if serial == "" || !bootPattern.MatchString(boot) {
		return "", problem(400, "请核对本板启动编号")
	}
	files, err := os.ReadDir(s.runs)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	unknown := problem(409, "建号记录无法核实，请查看本板图形执行记录")
	if err != nil {
		return "", unknown
	}
	var found string
	for _, file := range files {
		id := file.Name()
		if !file.IsDir() || !runPattern.MatchString(id) {
			continue
		}
		// Avoid decoding other runs' screenshots and business details.
		var head struct {
			Stage string
			Boot  string `json:"boot_id"`
			Board struct{ Serial string }
		}
		err := readJSON(filepath.Join(s.runs, id, "run.json"), 64<<20, &head)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", unknown
		}
		if head.Stage != "initial-user" || head.Boot != boot || head.Board.Serial != serial {
			continue
		}
		record, err := s.readLocked(id, "web", serial)
		if err != nil {
			return "", unknown
		}
		v := obj(record, "initial_user")
		if record["state"] == "failed" && v["state"] == "not_started" && v["submission_started"] == false &&
			v["account_confirmed"] == false && record["desktop_cleanup_confirmed"] != false &&
			record["lease_released"] != false && (!has(record, "lease") ||
			stationcases.MatchingVisualRelease(serial, obj(record, "lease"), obj(record, "released_lease"))) {
			continue
		}
		if found != "" {
			return "", unknown
		}
		found = id
	}
	return found, nil
}

func (s *Service) InitialRun(serial, boot string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initialRunLocked(serial, boot)
}

// This check is also used after restart. Never infer creation, ownership
// or an empty desktop from a disconnected RDP client or a case verdict.
func validInitialUID(uid string) bool {
	id, err := strconv.Atoi(uid)
	return err == nil && id >= 1000 && id < 60000 && strconv.Itoa(id) == uid
}

func initialUserComplete(run Object) bool {
	result := obj(run, "initial_user")
	connected := obj(run, "desktop_connection")
	boot := str(run, "boot_id")
	authorized := run["principal"] == "web" || str(run, "principal") != "" && run["initial_maintainer"] == true
	return run["state"] == "completed" && run["error"] == nil && authorized &&
		run["stage"] == "initial-user" && !has(run, "external_lease") &&
		run["desktop_transport"] == "usb" && connected["provider"] == "rdp" && connected["transport"] == "usb" &&
		bootPattern.MatchString(boot) && connected["boot_id"] == boot && result["boot_id"] == boot &&
		validInitialUID(str(run, "initial_uid")) && result["state"] == "created" &&
		result["submission_started"] == true && result["account_revision_confirmed"] == true &&
		result["account_confirmed"] == true && result["administrator_confirmed"] == true &&
		result["wizard_closed"] == true && result["session_state"] == "empty" &&
		run["desktop_cleanup_confirmed"] == true && run["lease_released"] == true &&
		stationcases.MatchingVisualRelease(str(obj(run, "board"), "serial"), obj(run, "lease"), obj(run, "released_lease"))
}

// The server obtains both the current board and revision. A client can
// supply only a run ID, never the user ID, password or success bits.
func (s *Service) initialOriginLocked(board Object, id, revision string) (*loginOrigin, error) {
	run, err := s.readLocked(id, "web", str(board, "serial"))
	if err != nil || !maps.Equal(identity(board), obj(run, "board")) || !initialUserComplete(run) ||
		obj(run, "initial_user")["login_ready"] != true || !digestPattern.MatchString(revision) ||
		run["account_binding"] != digest([]byte(id+revision)) {
		return nil, problem(409, "未核实原建号结果、连接或账号版本，请先核对原运行")
	}
	return &loginOrigin{boot: str(run, "boot_id"), uid: str(run, "initial_uid")}, nil
}

func (s *Service) InitialUserBoot(board Object, id, revision string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	origin, e := s.initialOriginLocked(board, id, revision)
	if e != nil {
		return "", e
	}
	return origin.boot, nil
}

// Only the final child carries this observation. Never use it to establish
// that the business cases passed, or force a session to close after an
// uncertain input.
func (w *execution) finishInitialGroup() error {
	l := w.login
	if l == nil || l.origin == nil || l.origin.boot == "" || !w.safe || l.backend.unknown || l.desktop.InputUnconfirmed {
		return problem(409, "无法确认本组最后一次操作，请核对专用桌面")
	}
	action, state := "verify-empty", "already_empty"
	if l.session != "" {
		action, state = "logout", "logged_out"
	}
	if e := l.transition(action); e != nil {
		return e
	}
	w.record["initial_user_desktop_exit"] = Object{"state": state, "empty_confirmed": true}
	return w.checkpoint()
}
