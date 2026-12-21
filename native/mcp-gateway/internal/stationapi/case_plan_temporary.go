package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationcases"
)

// The two scripts are saved board cases. The client owns the file format,
// checks the installed links and verifies absence before printing its final
// marker. DeckLab binds the two calls to one verified upload and one boot.
type temporaryStep struct {
	source *stationcases.TemporaryUpload
	role   string
}

func (p CasePlan) temporaryStep(i int) temporaryStep {
	for offset, role := range []string{"prepare", "test", "cleanup"} {
		j := i + 1 - offset
		if j >= 0 && j < len(p.Steps) && p.Steps[j].Temporary != nil {
			return temporaryStep{p.Steps[j].Temporary, role}
		}
	}
	return temporaryStep{}
}

func (p CasePlan) hasUploads() bool {
	return slices.ContainsFunc(p.Steps, func(step CaseStep) bool { return step.Temporary != nil })
}

func (p CasePlan) validateUploads() error {
	last := -3
	seen := map[string]bool{}
	for i, step := range p.Steps {
		u := step.Temporary
		if u == nil {
			continue
		}
		if i-last < 3 || i < 1 || i+1 >= len(p.Steps) || step.Kind != "titanx" || step.BoardSHA == "" ||
			step.CaseCode == "" || step.Project == "" || step.Rounds != 1 || len(step.Systems) != 0 ||
			!teamWriteID.MatchString(u.RequestID) || seen[u.RequestID] || !revisionHash.MatchString(u.SHA256) ||
			!stationadb.ValidBoot(u.BootID) || u.Size < 1 || u.Size > 1<<30 || p.WritesDisk() {
			return fmt.Errorf("第 %d 步，临时上传需要唯一的上传请求、启动编号和已核版的单次板端用例，且不能与刷机混用", i+1)
		}
		for _, other := range []CaseStep{p.Steps[i-1], p.Steps[i+1]} {
			if other.Kind != "shell" || !slices.Equal(other.Channels, []string{"adb"}) ||
				other.Retries != 0 || other.Wait != 0 || other.Rounds != 0 || len(other.Systems) > 0 {
				return fmt.Errorf("第 %d 步，临时上传前后只能各用一条不重试的 ADB 脚本", i+1)
			}
		}
		if p.Steps[i-1].CaseID == p.Steps[i+1].CaseID {
			return errors.New("准备与清理须引用不同的脚本")
		}
		last, seen[u.RequestID] = i, true
	}
	return nil
}

func (t temporaryStep) marker() string {
	action := "READY"
	if t.role == "cleanup" {
		action = "REMOVED"
	}
	return "DECKLAB_" + action + "_" + t.source.RequestID
}

func (t temporaryStep) path() string { return "/run/decklab-" + t.source.RequestID }

func (t temporaryStep) review(item, summary Object) error {
	u := t.source
	if u == nil {
		return nil
	}
	summary["temporary_role"], summary["temporary_upload"] = t.role, u
	if t.role == "test" {
		if item["target"] != "board" || item["personal"] != true || item["execution_mode"] != "script" {
			return errors.New("临时上传仅支持个人工位的板端脚本")
		}
		return nil
	}
	commands := shellCommands(item)
	if len(commands) != 1 || commands[0]["expected"] != t.marker() {
		return errors.New("临时文件操作须提供本次上传的单条命令和预期标记")
	}
	command := str(commands[0], "command")
	if len(t.guard())+len(command) > 2048 || !strings.Contains(command, t.path()) || !strings.Contains(command, u.BootID) || !strings.Contains(command, u.SHA256) {
		return errors.New("临时文件脚本未绑定原上传路径、内容和本次启动")
	}
	digest := sha256.Sum256([]byte(command))
	summary["temporary_command_sha256"] = hex.EncodeToString(digest[:])
	return nil
}

func (t temporaryStep) matches(item Object) bool {
	if t.source == nil {
		return !has(item, "temporary_role") && !has(item, "temporary_upload")
	}
	u := obj(item, "temporary_upload")
	size, ok := number64(u, "size")
	return item["temporary_role"] == t.role && len(u) == 4 && u["request_id"] == t.source.RequestID &&
		u["boot_id"] == t.source.BootID && u["sha256"] == t.source.SHA256 && ok && size == t.source.Size &&
		(t.role == "test" || revisionHash.MatchString(str(item, "temporary_command_sha256")))
}

func (t temporaryStep) guard() string {
	// BootID has already passed ValidBoot. This runs in the same ADB command
	// as the saved script and does not consume a second attempt.
	return `test "$(cat /proc/sys/kernel/random/boot_id)" = ` + t.source.BootID + " || exit 97; "
}

func (r *planRun) verifyUpload() error {
	u := r.temporary.source
	if u == nil {
		return nil
	}
	data, err := r.session.Original(r.ctx, r.board, u.RequestID)
	task := obj(data, "task")
	result := obj(task, "result")
	size, _ := number64(result, "size")
	generation, _ := number64(result, "lease_generation")
	if err != nil || !receiptID.MatchString(str(task, "id")) || task["kind"] != "file-upload" || task["state"] != "completed" ||
		task["outcome"] != "verified" || task["cancel_requested"] == true || str(task, "error") != "" || !matchedAttachment(task, r.board) ||
		result["channel"] != "adb" || result["overwrite"] != false || result["ok"] != true || result["size"] == nil ||
		result["path"] != r.temporary.path() || size != u.Size || result["sha256"] != u.SHA256 || result["boot_id"] != u.BootID ||
		str(result, "reservation_id") == "" || generation <= 0 || !receiptID.MatchString(str(result, "artifact_id")) {
		return errors.New("未确认当前板卡的原始上传回执、预约或启动编号，停止操作")
	}
	binding := Object{"upload_task_id": task["id"], "upload_artifact_id": result["artifact_id"], "upload_reservation_id": result["reservation_id"], "upload_lease_generation": generation}
	for k, v := range binding {
		if r.temporary.role != "prepare" && r.report[len(r.report)-2][k] != v {
			return errors.New("临时文件的原始上传回执已变化")
		}
		r.row[k] = v
	}
	wire, err := r.session.VerifyADB(r.ctx, r.board, Object{"connection_id": r.board.Connection})
	if err != nil || obj(wire, "adb_binding")["boot_id"] != u.BootID {
		return errors.New("板卡启动或 ADB 连接已变化，停止临时文件操作")
	}
	return nil
}

// Only the explicit closing command may finish a confirmed preparation.
// It still goes through normal selection, permission, lease and journal
// checks. A missing receipt or unknown outcome never grants this exception.
func (r *planRun) stopRequested() bool {
	return r.cancelled && r.temporary.role != "cleanup"
}

func (r *planRun) finishable(err error) bool {
	if r.temporary.role != "test" || r.uncertain || r.ctx.Err() != nil || len(r.report) < 2 {
		return false
	}
	before := r.report[len(r.report)-2]
	if before["state"] != "completed" || before["lease_released"] != true || before["temporary_role"] != "prepare" {
		return false
	}
	if r.row["temporary_stopped"] == true {
		return true
	}
	if !errors.Is(err, context.Canceled) {
		return false
	}
	// Cancellation before dispatch, including a cancellation returned by
	// the checkpoint that durably recorded this test's intent.
	attempts, _ := r.row["attempts"].([]Object)
	if len(attempts) != 0 && (len(attempts) != 1 || attempts[0]["status"] != "not-issued" || attempts[0]["task_id"] != nil) {
		return false
	}
	r.row["temporary_stopped"] = true
	for _, key := range []string{"upload_task_id", "upload_artifact_id", "upload_reservation_id", "upload_lease_generation"} {
		r.row[key] = before[key]
	}
	return true
}
