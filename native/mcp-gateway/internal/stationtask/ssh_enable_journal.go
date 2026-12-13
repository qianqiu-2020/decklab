package stationtask

import (
	"bytes"
	"encoding/json"
)

const sshEnableKind = "ssh-enable"

type sshEnableReceipt struct {
	State        string             `json:"state"`
	SerialWindow *boardSerialWindow `json:"serial_window"`
	StartedAt    *float64           `json:"started_at"`
	FinishedAt   *float64           `json:"finished_at"`
	EndOff       *uint64            `json:"end_off"`
	Service      string             `json:"sshd"`
}

func parseSSHEnableReceipt(raw json.RawMessage) (sshEnableReceipt, bool) {
	var saved sshEnableReceipt
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !canonicalBoardReceiptFields(raw) || decoder.Decode(&saved) != nil ||
		saved.SerialWindow == nil || !taskReceiptID.MatchString(saved.SerialWindow.ConnectionID) ||
		saved.SerialWindow.StartOff == nil || saved.StartedAt == nil || *saved.StartedAt <= 0 {
		return saved, false
	}
	if saved.State == "running" {
		return saved, saved.FinishedAt == nil && saved.EndOff == nil && saved.Service == ""
	}
	closed := saved.FinishedAt != nil && *saved.FinishedAt >= *saved.StartedAt &&
		saved.EndOff != nil && *saved.EndOff >= *saved.SerialWindow.StartOff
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
	return r.Service == "active" || r.Service == "activating"
}
