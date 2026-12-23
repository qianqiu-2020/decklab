package stationtask

import (
	"bytes"
	"encoding/json"
	"regexp"
)

const sshEnableKind = "ssh-enable"

const (
	SSHKeyStorageError = "工位无法读取或更新本板的 SSH 密钥，请检查工位数据目录和文件权限"
	SSHKeyLoginDenied  = "免密登录失败，请在本板的 SSH 设置重新配置或移除密钥"
	SSHKeyWriteFailed  = "未能更新本板的 SSH 公钥，请检查用户主目录、.ssh 目录及 authorized_keys 的权限"
	SSHKeyPermissions  = "当前通道无权更新目标账号的公钥，请使用该账号、root 或已授权的免密 sudo"
	SSHKeyNoUser       = "板上未找到该 SSH 账号或主目录，请核对用户名"
	SSHKeyChanged      = "本板 SSH 密钥或账号已变化，请刷新 SSH 设置后再操作"
	SSHKeyUnsupported  = "板端缺少配置公钥所需的系统工具，请检查 getent、flock、stat、mktemp 和 base64"
	SSHKeyVerifyFailed = "公钥已写入，SSH 登录验证未通过。请核对 IP、SSH 服务和公钥登录策略，再重新配置或移除密钥"
	SSHKeyUnconfirmed  = "公钥操作结果未确认，请先核对原任务与板端状态"
	SSHKeyNoConsole    = "无法使用串口核对本板身份，请检查 USB ADB 或串口登录状态"
	SSHKeyNoAddress    = "未读到可用的 IPv4 地址，本次未写入公钥。请检查板上的有线或无线网络。"
)

var sshKeyUserPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.-]{0,63}$`)
var sshKeyFingerprint = regexp.MustCompile(`^SHA256:[a-zA-Z0-9+/]{43}$`)

func SSHKeyUser(user string) bool { return sshKeyUserPattern.MatchString(user) }

func SSHKeyFingerprint(value string) bool { return sshKeyFingerprint.MatchString(value) }

type sshEnableReceipt struct {
	State          string             `json:"state"`
	SerialWindow   *boardSerialWindow `json:"serial_window"`
	StartedAt      *float64           `json:"started_at"`
	FinishedAt     *float64           `json:"finished_at"`
	EndOff         *uint64            `json:"end_off"`
	Service        string             `json:"sshd"`
	KeyAction      string             `json:"key_action,omitempty"`
	KeyUser        string             `json:"key_user,omitempty"`
	KeyFingerprint string             `json:"key_fingerprint,omitempty"`
	KeyAutoRestore *bool              `json:"key_auto_restore,omitempty"`
	KeyStatus      string             `json:"key_status,omitempty"`
	Channel        string             `json:"channel,omitempty"`
	USBPort        string             `json:"usb_port,omitempty"`
}

func (r sshEnableReceipt) sameOperation(other sshEnableReceipt) bool {
	return *r.StartedAt == *other.StartedAt && r.KeyAction == other.KeyAction && r.KeyUser == other.KeyUser &&
		(r.KeyAutoRestore == nil && other.KeyAutoRestore == nil ||
			r.KeyAutoRestore != nil && other.KeyAutoRestore != nil && *r.KeyAutoRestore == *other.KeyAutoRestore) &&
		r.KeyFingerprint == other.KeyFingerprint && r.Channel == other.Channel && r.USBPort == other.USBPort
}

func (r sshEnableReceipt) keyValid() bool {
	if r.KeyAction == "" {
		return r.KeyUser == "" && r.KeyFingerprint == "" && r.KeyStatus == "" && r.Channel == "" && r.USBPort == "" && r.KeyAutoRestore == nil
	}
	if !SSHKeyUser(r.KeyUser) || !SSHKeyFingerprint(r.KeyFingerprint) || r.Service != "" {
		return false
	}
	if r.KeyAction == "preference" {
		return r.Channel == "station" && r.USBPort == "" && r.KeyAutoRestore != nil &&
			(r.State != "exited" && r.KeyStatus == "" || r.State == "exited" && (r.KeyStatus == "saved" || r.KeyStatus == "storage-error"))
	}
	if (r.KeyAction != "install" && r.KeyAction != "remove") || r.KeyAction == "remove" && r.KeyAutoRestore != nil ||
		!(r.Channel == "adb" && r.USBPort != "" || r.Channel == "uart" && r.USBPort == "") {
		return false
	}
	if r.State != "exited" {
		return r.KeyStatus == ""
	}
	switch r.KeyStatus {
	case "verified", "verification-failed":
		return r.KeyAction == "install"
	case "removed":
		return r.KeyAction == "remove"
	case "identity-changed", "write-failed", "permission-denied", "unknown-user", "unsupported", "storage-error", "modified":
		return true
	}
	return false
}

func parseSSHEnableReceipt(raw json.RawMessage) (sshEnableReceipt, bool) {
	var saved sshEnableReceipt
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !canonicalBoardReceiptFields(raw) || decoder.Decode(&saved) != nil ||
		!saved.keyValid() || saved.SerialWindow == nil || !taskReceiptID.MatchString(saved.SerialWindow.ConnectionID) ||
		saved.SerialWindow.StartOff == nil || saved.StartedAt == nil || *saved.StartedAt <= 0 {
		return saved, false
	}
	if saved.State == "running" {
		return saved, saved.FinishedAt == nil && saved.EndOff == nil && saved.Service == ""
	}
	closed := saved.FinishedAt != nil && *saved.FinishedAt >= *saved.StartedAt &&
		saved.EndOff != nil && *saved.EndOff >= *saved.SerialWindow.StartOff
	if saved.KeyAction != "" {
		return saved, closed && (saved.State == "unconfirmed" ||
			saved.State == "exited" && (saved.Channel != "uart" || *saved.EndOff > *saved.SerialWindow.StartOff))
	}
	return saved, closed && (saved.State == "unconfirmed" && saved.Service == "" ||
		saved.State == "exited" && *saved.EndOff > *saved.SerialWindow.StartOff && SSHEnableServiceState(saved.Service))
}

// SSHEnableServiceState validates the status emitted by the fixed setup command.
func SSHEnableServiceState(service string) bool {
	switch service {
	case "active", "activating", "inactive", "requires-root", "unsupported-systemd",
		"unsupported-package-manager", "install-failed":
		return true
	default:
		return false
	}
}

func (r sshEnableReceipt) successful() bool {
	if r.KeyAction != "" {
		return r.KeyStatus == "verified" || r.KeyStatus == "removed" || r.KeyStatus == "saved"
	}
	return r.Service == "active" || r.Service == "activating"
}
