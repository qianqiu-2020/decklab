package stationtask

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
)

type serialBoardReceipt struct {
	commandFiles
	Command              string             `json:"command"`
	CommandHMAC          string             `json:"command_hmac,omitempty"`
	State                string             `json:"state"`
	ReservationID        string             `json:"reservation_id"`
	Stdout               string             `json:"stdout"`
	ExitCode             *uint8             `json:"exit_code"`
	StartedAt            *float64           `json:"started_at"`
	FinishedAt           *float64           `json:"finished_at"`
	SerialWindow         *boardSerialWindow `json:"serial_window"`
	InputSize            *int64             `json:"stdin_size"`
	InputSHA256          string             `json:"stdin_sha256"`
	InputPath            string             `json:"stdin_path"`
	InputTransfer        json.RawMessage    `json:"stdin_transfer"`
	ScriptPreview        string             `json:"script_preview"`
	EndOff               *uint64            `json:"end_off"`
	WaitRXBytes          *uint64            `json:"wait_rx_bytes,omitempty"`
	StdoutTruncatedBytes *uint64            `json:"stdout_truncated_bytes"`
	TitanX               *serialCaseContext `json:"titanx"`
	LocalCase            *SerialCaseReport  `json:"local_case,omitempty"`
}

type serialCaseContext struct {
	JobID     string `json:"job_id"`
	CommandID string `json:"command_id"`
	CaseCode  string `json:"case_code"`
	Round     *int   `json:"round"`
}

var serialCaseIdentifier = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

func (test *serialCaseContext) valid() bool {
	return test == nil || serialCaseIdentifier.MatchString(test.JobID) &&
		serialCaseIdentifier.MatchString(test.CommandID) &&
		(test.CaseCode == "" || serialCaseIdentifier.MatchString(test.CaseCode)) &&
		(test.Round == nil || *test.Round >= 1 && *test.Round <= 1000000)
}

var serialInputPath = regexp.MustCompile(`^/tmp/\.decklab-stdin-[a-f0-9]{24}$`)

const SerialInputMismatch = "串口输入分片核对不符，已停止发送，请检查原任务和串口"
const SerialInputFrameTimeout = "串口输入未收到完整结束标记，已停止发送，请检查原任务和串口"
const SerialInputCheckTimeout = "串口输入分片回执超时，已停止发送，请检查原任务和串口"
const SerialCommandMismatch = "串口回读与原命令不一致，未发送本步执行指令"
const SerialCheckTimeout = "串口命令校验超时，未发送本步执行指令"
const SerialInputBusy = "串口输入忙，命令未下发"
const maxSerialInputBytes = 1 << 20
const maxSerialResultBytes = 512 << 10

func (value serialBoardReceipt) validInput() bool {
	if value.InputSize == nil {
		return value.InputSHA256 == "" && value.InputPath == "" && value.ScriptPreview == "" && value.InputTransfer == nil &&
			value.State != "staging-input" && value.State != "input-discarded" && value.State != "input-unconfirmed"
	}
	return *value.InputSize >= 0 && *value.InputSize <= maxSerialInputBytes &&
		desktopDigest.MatchString(value.InputSHA256) && serialInputPath.MatchString(value.InputPath) &&
		len(value.ScriptPreview) <= 3*65536 && value.State != "checking"
}

func (value serialBoardReceipt) verifiedInput(serial, connection string) bool {
	if value.InputSize == nil || !validateTransferResult(value.InputTransfer, "file-upload", []transferTarget{{serial, connection}}) {
		return false
	}
	var transfer transferResult
	return json.Unmarshal(value.InputTransfer, &transfer) == nil && transfer.Channel == "serial" &&
		transfer.Path == value.InputPath && transfer.SHA256 == value.InputSHA256 && *transfer.Size == *value.InputSize
}

func (value serialBoardReceipt) validInputProgress(raw json.RawMessage, serial, connection string) bool {
	if value.InputSize == nil || len(raw) > maxBoardResultBytes ||
		!validateTransferProgress(raw, "file-upload", []transferTarget{{serial, connection}}) {
		return false
	}
	var progress transferProgress
	return json.Unmarshal(raw, &progress) == nil && progress.Channel == "serial" &&
		progress.Transfer.Destination.Path == value.InputPath &&
		(progress.Transfer.TotalBytes == nil || *progress.Transfer.TotalBytes == *value.InputSize)
}

func checkSerialInput(ctx context.Context, tx *sql.Tx, req boardTransition, value serialBoardReceipt,
	saved json.RawMessage, binding boardTaskBinding, actor, serial, connection string) error {
	invalid := &QueueFailure{409, "serial command input evidence changed"}
	if !sameSerialCase(saved, value.LocalCase) {
		return invalid
	}
	if report := value.LocalCase; report != nil {
		if binding.Port == nil || serial != "" || !(actor == "web" || binding.SerialCaseMaintainer && boardGrantActor.MatchString(actor)) || !report.valid(value) ||
			req.Event == "complete" && !report.Steps[len(report.Steps)-1].Passed() {
			return invalid
		}
		// An edit while the shell was being checked must invalidate the
		// launch. Once issued the task keeps its immutable snapshot.
		if req.Event == "issue" {
			var current bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM board_test_cases WHERE id=? AND revision=?)",
				report.ID, report.Revision).Scan(&current); err != nil {
				return err
			}
			if !current {
				return &QueueFailure{409, "用例已更新，重新选择后再运行"}
			}
		}
	}
	if binding.InputArtifact == "" && req.Event != "stage-input" {
		if value.InputSize != nil {
			return invalid
		}
		return nil
	}
	if value.InputSize == nil || value.InputTransfer != nil && !value.verifiedInput(serial, connection) {
		return invalid
	}
	if req.Event != "stage-input" {
		var before serialBoardReceipt
		if json.Unmarshal(saved, &before) != nil || before.InputSize == nil ||
			*before.InputSize != *value.InputSize || before.InputPath != value.InputPath ||
			before.InputSHA256 != value.InputSHA256 || before.ScriptPreview != value.ScriptPreview ||
			before.InputTransfer != nil && !sameBoardReceipt(before.InputTransfer, value.InputTransfer) {
			return invalid
		}
	}
	var id, state string
	switch req.Event {
	case "stage-input":
		id, state = req.ArtifactID, "ready"
	case "issue":
		if !value.verifiedInput(serial, connection) {
			return invalid
		}
		id, state = binding.InputArtifact, "consumed"
	default:
		return nil
	}
	artifact, err := readArtifact(ctx, tx, id)
	if err != nil {
		return err
	}
	if artifact.Direction != "upload" || !ownsArtifact(artifact, actor, &serial) ||
		artifact.State != state || artifact.Size != *value.InputSize || artifact.Received != artifact.Size ||
		artifact.SHA256 != value.InputSHA256 ||
		(state == "consumed" && (artifact.TaskID == nil || *artifact.TaskID != req.TaskID)) {
		return invalid
	}
	return nil
}

func parseSerialBoardReceipt(raw json.RawMessage) (adbBoardReceipt, *serialBoardReceipt, bool) {
	var value serialBoardReceipt
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !canonicalBoardReceiptFields(raw) || decoder.Decode(&value) != nil ||
		!validReceiptCommand(value.Command, value.CommandHMAC) ||
		!boardLeaseID.MatchString(value.ReservationID) && !taskReceiptID.MatchString(value.ReservationID) ||
		len(value.Stdout) > 3*4096 || !value.validInput() {
		return adbBoardReceipt{}, nil, false
	}
	if !value.TitanX.valid() || value.WaitRXBytes != nil && value.State != "unconfirmed" {
		return adbBoardReceipt{}, nil, false
	}
	window := value.SerialWindow
	switch value.State {
	case "transport-unavailable":
		if window != nil || value.StartedAt != nil || value.FinishedAt == nil {
			return adbBoardReceipt{}, nil, false
		}
	case "checking":
		if window != nil || value.StartedAt != nil || value.FinishedAt != nil {
			return adbBoardReceipt{}, nil, false
		}
	case "staging-input", "input-discarded", "input-unconfirmed":
		if window == nil || window.StartOff == nil || value.StartedAt != nil ||
			(value.State == "staging-input") != (value.FinishedAt == nil) {
			return adbBoardReceipt{}, nil, false
		}
	case "running", "exited", "unconfirmed":
		if window == nil || window.StartOff == nil || value.StartedAt == nil {
			return adbBoardReceipt{}, nil, false
		}
		if value.State == "running" {
			if value.FinishedAt != nil {
				return adbBoardReceipt{}, nil, false
			}
		} else if value.FinishedAt == nil {
			return adbBoardReceipt{}, nil, false
		}
	default:
		return adbBoardReceipt{}, nil, false
	}
	if value.State == "exited" {
		if value.ExitCode == nil || value.EndOff == nil || *value.EndOff < *window.StartOff ||
			value.StdoutTruncatedBytes == nil {
			return adbBoardReceipt{}, nil, false
		}
	} else if value.ExitCode != nil || value.EndOff != nil || value.Stdout != "" || value.StdoutTruncatedBytes != nil {
		return adbBoardReceipt{}, nil, false
	}
	return adbBoardReceipt{commandFiles: value.commandFiles, remoteBoardEvidence: remoteBoardEvidence{TitanX: value.TitanX}, Command: value.Command, CommandHMAC: value.CommandHMAC, State: value.State, ReservationID: &value.ReservationID,
		ExitCode: value.ExitCode, SerialWindow: window}, &value, true
}

type serialCommandStep struct {
	Phase string `json:"phase"`
	AtMS  uint64 `json:"at_ms"`
}

func validSerialCommandProgress(raw json.RawMessage) bool {
	var progress struct {
		Done   *uint64             `json:"done"`
		Total  *uint64             `json:"total"`
		Phase  string              `json:"phase"`
		Stages []serialCommandStep `json:"stages"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&progress) != nil || progress.Done == nil || progress.Total == nil ||
		*progress.Done != 0 || *progress.Total != 0 || len(progress.Stages) == 0 || len(progress.Stages) > 16 ||
		progress.Stages[len(progress.Stages)-1].Phase != progress.Phase {
		return false
	}
	for _, stage := range progress.Stages {
		switch stage.Phase {
		case "acquiring-console", "checking-shell", "verifying-command", "sending-probe", "waiting-probe-response":
			if stage.AtMS == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
