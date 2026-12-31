package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
)

const sshOpenTask = "ssh-connect"
const adbOpenTask = "adb-connect"

func terminalOpenTaskKind(kind string) bool {
	return kind == sshOpenTask || kind == adbOpenTask
}

// A new terminal owns its own remote stream. Opening it still takes the
// short connection task hold to serialize identity changes and recovery.
func checkTerminalLease(ctx context.Context, tx *sql.Tx, serial, actor, client string, proof *boardLeaseProof, now float64) error {
	if proof != nil {
		return requireBoardLease(ctx, tx, serial, actor, client, proof, now)
	}
	if err := checkExclusiveOwner(ctx, tx, serial, now); err != nil {
		return err
	}
	return checkChannelRecovery(ctx, tx, serial)
}

var invalidTerminalOpenTask = &QueueFailure{400, "invalid terminal connection task transition"}
var staleTerminalOpenTask = &QueueFailure{409, "terminal connection task or session changed"}

type terminalOpenStep struct {
	Phase    string `json:"phase"`
	At       int64  `json:"at_ms"`
	Endpoint string `json:"endpoint"`
}

type terminalOpenProgress struct {
	Phase  string             `json:"phase"`
	Done   int                `json:"done"`
	Total  int                `json:"total"`
	Stages []terminalOpenStep `json:"stages"`
}

func terminalOpenPhase(kind, phase string) bool {
	switch phase {
	case "checking-session-target", "session-ready":
		return true
	case "selecting-ssh-address", "reading-ssh-address-from-console", "found-ssh-address",
		"reusing-ssh-session", "reading-ssh-settings", "ssh-credentials-needed", "authenticating-ssh-explicit",
		"authenticating-ssh-saved", "authenticating-ssh-key", "authenticating-ssh-default", "opening-ssh-terminal":
		return kind == sshOpenTask
	case "listing-adb-usb", "matching-adb-board", "verified-adb-port", "verified-moved-adb-port", "opening-adb-terminal",
		"checking-adbd-over-serial", "adb-serial-evidence-unavailable", "adbd-running", "adbd-not-running",
		"adb-gadget-configured", "adb-gadget-detached", "adb-usb-transport-closed", "restarting-adbd-over-serial",
		"adbd-restart-acknowledged", "adbd-restart-unconfirmed", "waiting-adb-recovery":
		return kind == adbOpenTask
	default:
		return kind == sshOpenTask && pendingUARTProbePhase(phase)
	}
}

func validTerminalOpenEndpoint(serial string, step terminalOpenStep) bool {
	if step.Endpoint == "" {
		return true
	}
	switch step.Phase {
	case "found-ssh-address", "authenticating-ssh-explicit", "authenticating-ssh-saved", "authenticating-ssh-key", "authenticating-ssh-default",
		"opening-ssh-terminal":
		_, err := netip.ParseAddr(step.Endpoint)
		return err == nil && len(step.Endpoint) <= 80
	case "listing-adb-usb", "verified-adb-port", "verified-moved-adb-port", "opening-adb-terminal":
		// ADB's single-USB fallback can identify the device without a bus path.
		return step.Endpoint == "USB" || validBoardUSBPort(step.Endpoint, serial)
	case "adb-usb-transport-closed":
		return rtcBootID.MatchString(step.Endpoint)
	default:
		return false
	}
}

func readTerminalOpenProgress(raw json.RawMessage, kind, serial string) (terminalOpenProgress, bool) {
	var p terminalOpenProgress
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&p) != nil || p.Total != 1 ||
		p.Done < 0 || p.Done > p.Total || len(p.Stages) == 0 || len(p.Stages) > 16 ||
		p.Phase != p.Stages[len(p.Stages)-1].Phase || (p.Phase == "session-ready") != (p.Done == 1) {
		return p, false
	}
	for _, step := range p.Stages {
		if step.At <= 0 || !terminalOpenPhase(kind, step.Phase) || !validTerminalOpenEndpoint(serial, step) {
			return p, false
		}
	}
	return p, true
}

type terminalOpenResult struct {
	OK             bool   `json:"ok"`
	SID            string `json:"sid"`
	DeviceKey      string `json:"device_key"`
	Serial         string `json:"serial"`
	Address        string `json:"ip"`
	RecoverFrom    string `json:"recover_from,omitempty"`
	AutoConfigured *bool  `json:"auto_configured,omitempty"`
	Already        *bool  `json:"already_connected,omitempty"`
	LoginSaved     *bool  `json:"ssh_credentials_saved,omitempty"`
	LoginNote      string `json:"ssh_credentials_note,omitempty"`
}

func validTerminalOpenLoginNote(note string) bool {
	switch note {
	case "", "SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存",
		"SSH 已连接，但服务端凭据存储不可用", "SSH 已连接，但凭据保存失败，请检查服务端存储":
		return true
	default:
		return false
	}
}

func checkOpenedSession(ctx context.Context, tx *sql.Tx, raw json.RawMessage, kind, serial, actor, attempt string,
	created float64, progress terminalOpenProgress) error {
	var receipt terminalOpenResult
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 2048 || d.Decode(&receipt) != nil || !receipt.OK || receipt.Serial != serial ||
		receipt.DeviceKey == "" || len(receipt.DeviceKey) > 512 || strings.ContainsFunc(receipt.DeviceKey, unicode.IsControl) ||
		!terminalSessionID.MatchString(receipt.SID) || !strings.HasPrefix(receipt.SID, strings.TrimSuffix(kind, "-connect")) ||
		!validTerminalOpenLoginNote(receipt.LoginNote) || receipt.Address == "" || len(receipt.Address) > 80 {
		return invalidTerminalOpenTask
	}
	if kind == adbOpenTask && (receipt.LoginSaved != nil || receipt.LoginNote != "" || receipt.AutoConfigured != nil ||
		receipt.Already != nil || receipt.RecoverFrom != "" &&
		(actor != "web" || !taskReceiptID.MatchString(receipt.RecoverFrom) || attempt != "adb-recovery-"+receipt.RecoverFrom)) ||
		kind == sshOpenTask && receipt.RecoverFrom != "" {
		return invalidTerminalOpenTask
	}
	bound := created
	if kind == sshOpenTask && actor != "web" {
		for _, step := range progress.Stages {
			if step.Phase == "reusing-ssh-session" {
				bound = 0
				break
			}
		}
	}
	// A terminal may close immediately after the adapter returned its SID.
	// Its archived address and original actor still prove which session opened.
	var exists bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sessions WHERE sid=? AND serial=?
		AND actor=? AND ip=? AND started>=?)`, receipt.SID, receipt.Serial, actor, receipt.Address, bound).Scan(&exists)
	if err == nil && !exists {
		return staleTerminalOpenTask
	}
	return err
}

type terminalOpenFailure struct {
	Cleanup *bool   `json:"cleanup_confirmed"`
	Code    string  `json:"code"`
	User    *string `json:"ssh_user"`
}

func applyTerminalOpenFailure(raw json.RawMessage, kind string, value map[string]json.RawMessage) error {
	var failure terminalOpenFailure
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 1024 || d.Decode(&failure) != nil || failure.Cleanup == nil && failure.Code == "" {
		return invalidTerminalOpenTask
	}
	if failure.Code != "" || failure.User != nil {
		switch {
		case kind == sshOpenTask && (failure.Code == "ssh-authentication-failed" || failure.Code == "ssh-credentials-required" || failure.Code == "ssh-key-failed"):
			if failure.User == nil || len(*failure.User) > 512 || strings.ContainsFunc(*failure.User, unicode.IsControl) {
				return invalidTerminalOpenTask
			}
			value["ssh_user"], _ = json.Marshal(*failure.User)
		case kind == adbOpenTask && failure.Code == "adb-recovery-not-issued" && failure.User == nil &&
			failure.Cleanup != nil && *failure.Cleanup:
		case kind == sshOpenTask && failure.Code == "ssh-target-not-identified" && failure.User == nil:
		default:
			return invalidTerminalOpenTask
		}
		value["code"] = json.RawMessage(strconv.Quote(failure.Code))
	}
	if failure.Cleanup != nil {
		if !*failure.Cleanup {
			return invalidTerminalOpenTask
		}
		value["cleanup_confirmed"] = json.RawMessage("true")
	}
	return nil
}

func terminalOpenError(kind string, cancelled bool, value map[string]json.RawMessage, progress terminalOpenProgress) string {
	if cancelled {
		return "terminal connection cancelled"
	}
	switch string(value["code"]) {
	case `"ssh-key-failed"`:
		return SSHKeyLoginDenied
	case `"ssh-authentication-failed"`:
		return "SSH 认证失败，请填写 SSH 用户和密码后重试"
	case `"ssh-credentials-required"`:
		return "请填写该系统的 SSH 用户和密码"
	case `"ssh-target-not-identified"`:
		return "SSH 连接需要核实串口身份和 IP，请在设备菜单中识别或核对板卡"
	case `"adb-recovery-not-issued"`:
		return "板卡身份、启动编号、串口权限或 adbd 状态未通过核对，请重新诊断。"
	}
	if kind == sshOpenTask {
		return "建立 SSH 会话失败，请核对连接步骤和 SSH 设置"
	}
	switch progress.Phase {
	case "adb-gadget-detached":
		return "串口确认板端 USB 设备控制器未连接，请检查调试线和端口"
	case "adbd-not-running":
		return "串口确认板端 adbd 服务未运行，请检查该服务状态"
	case "adb-usb-transport-closed":
		return "本次启动的 ADB USB 连接已关闭，可在后台任务中恢复原板卡的 ADB 服务"
	default:
		return "无法建立 ADB 终端，请核对连接步骤和串口"
	}
}

func changeTerminalOpenTask(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	if !taskReceiptID.MatchString(req.TaskID) || req.Control || req.ShellCase || req.Identify || req.ArtifactID != "" || req.Outcome != "" ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) ||
		(req.Event != "issue" && req.Proof != nil) || len(req.Error) > 2048 {
		return false, invalidTerminalOpenTask
	}
	if req.Event == "update" && ((req.Progress == nil) == (req.Result == nil)) ||
		req.Event == "complete" && (req.Result == nil || req.Progress != nil) ||
		(req.Event == "fail" || req.Event == "issue") && (req.Result != nil || req.Progress != nil) {
		return false, invalidTerminalOpenTask
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		var row request
		var actor, client, serial, connection, document, savedProgress string
		var saved sql.NullString
		var cancelled bool
		var created float64
		err := tx.QueryRowContext(ctx, `SELECT t.kind,t.state,t.actor,t.client_id,x.serial,x.connection_id,
			d.document,t.result,t.cancel_requested,t.created,t.progress FROM tasks t JOIN `+boardSingleTarget+`
			JOIN flash_details d ON d.task_id=t.id WHERE t.id=?`, req.TaskID).
			Scan(&row.Kind, &row.State, &actor, &client, &serial, &connection,
				&document, &saved, &cancelled, &created, &savedProgress)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !terminalOpenTaskKind(row.Kind) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		if row.State != "running" && (row.State != "queued" || req.Event != "fail") {
			return false, nil
		}
		var binding boardTaskBinding
		if json.Unmarshal([]byte(document), &binding) != nil || !binding.valid(serial, row.Kind) {
			return false, staleTerminalOpenTask
		}
		if binding.Identify != nil && actor != "web" {
			return false, staleTerminalOpenTask
		}
		resources := boardResources(serial, "")
		if binding.Identify != nil {
			serial = binding.IdentifiedSerial
			resources = binding.uartIdentifyResources(serial, connection)
		}
		value, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		now := desktopJournalTime()
		state, outcome := row.State, journalOutcome(value)
		message, terminal, release := "", false, false
		progress, _ := readTerminalOpenProgress(json.RawMessage(savedProgress), row.Kind, serial)
		switch req.Event {
		case "issue":
			if cancelled {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if binding.Issued || outcome != "not-issued" || progress.Phase != "checking-session-target" {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			if binding.LeaseID == "" && req.Proof != nil || binding.LeaseID != "" &&
				(req.Proof == nil || req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision) {
				return false, deniedBoardLease("stale-lease")
			}
			if binding.Identify != nil {
				if serial != "" {
					return false, staleTerminalOpenTask
				}
				if err := validateUnboundUART(ctx, tx, connection, req.TaskID); err != nil {
					return false, err
				}
			} else {
				if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
					return false, err
				}
				if err := checkLinkPaths(ctx, tx, serial, linkTaskPaths(row.Kind)...); err != nil {
					return false, err
				}
				if err := checkTerminalLease(ctx, tx, serial, actor, client, req.Proof, now); err != nil {
					return false, err
				}
			}
			if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active", resources, staleTerminalOpenTask); err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details
				SET document=json_set(document,'$.board_dispatch_issued',json('true')) WHERE task_id=?`, req.TaskID); err != nil {
				return false, err
			}
			outcome = "issued"
			value["cleanup_confirmed"] = json.RawMessage("false")
		case "update":
			if req.Progress != nil {
				updated, valid := readTerminalOpenProgress(req.Progress, row.Kind, serial)
				if !valid || !binding.Issued && updated.Phase != "checking-session-target" {
					return false, invalidTerminalOpenTask
				}
				if binding.Identify != nil && serial == "" && !pendingUARTProbePhase(updated.Phase) &&
					updated.Phase != "checking-session-target" && updated.Phase != "selecting-ssh-address" &&
					updated.Phase != "reading-ssh-address-from-console" {
					return false, staleTerminalOpenTask
				}
				_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
				return err == nil, err
			}
			if !binding.Issued || outcome != "issued" {
				return false, staleTerminalOpenTask
			}
			if err := applyTerminalOpenFailure(req.Result, row.Kind, value); err != nil {
				return false, err
			}
			if binding.Identify != nil && serial == "" && pendingUARTProbeUnconfirmed(progress) {
				value["cleanup_confirmed"] = json.RawMessage("false")
			}
		case "complete":
			if serial == "" || !binding.Issued || outcome != "issued" || progress.Phase != "session-ready" {
				return false, staleTerminalOpenTask
			}
			if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
				return false, err
			}
			if err := requireFlashTaskHolds(ctx, tx, req.TaskID, "active", resources, staleTerminalOpenTask); err != nil {
				return false, err
			}
			if err := checkOpenedSession(ctx, tx, req.Result, row.Kind, serial, actor, binding.Attempt, created, progress); err != nil {
				return false, err
			}
			// A pending serial-login task may have closed a pair-only slot
			// before the session opened. Its save outcome is part of the
			// archived task record, so it survives the session receipt.
			slotBinding := value["slot_binding"]
			if err := json.Unmarshal(req.Result, &value); err != nil {
				return false, invalidTerminalOpenTask
			}
			if slotBinding != nil {
				value["slot_binding"] = slotBinding
			}
			value["cleanup_confirmed"] = json.RawMessage("true")
			state, outcome, terminal, release = "completed", "observed", true, true
		case "fail":
			row.Event, row.Outcome = "fail", outcome
			if string(value["code"]) == `"adb-recovery-not-issued"` {
				row.Outcome = "not-issued"
			}
			row.Cancelled, row.Entered, row.CleanupConfirmed = req.Cancelled || cancelled, req.Entered, boardCleanup(value)
			decision, err := decide(row)
			if err != nil {
				return false, err
			}
			state, outcome, terminal = decision.State, decision.Outcome, true
			release = !binding.Issued || row.CleanupConfirmed != nil && *row.CleanupConfirmed
			message = terminalOpenError(row.Kind, row.Cancelled, value, progress)
		default:
			return false, invalidTerminalOpenTask
		}
		value["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		encoded, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state=?,result=?,updated=?,error=? WHERE id=?",
			state, string(encoded), now, message, req.TaskID); err != nil {
			return false, err
		}
		if terminal {
			return true, finishBoardHolds(ctx, tx, req.TaskID, now, release)
		}
		return true, nil
	})
}
