package stationtask

import (
	"bytes"
	"encoding/json"
	"regexp"
)

type serialBoardReceipt struct {
	Command              string             `json:"command"`
	State                string             `json:"state"`
	ReservationID        string             `json:"reservation_id"`
	Stdout               string             `json:"stdout"`
	ExitCode             *uint8             `json:"exit_code"`
	StartedAt            *float64           `json:"started_at"`
	FinishedAt           *float64           `json:"finished_at"`
	SerialWindow         *boardSerialWindow `json:"serial_window"`
	EndOff               *uint64            `json:"end_off"`
	StdoutTruncatedBytes *uint64            `json:"stdout_truncated_bytes"`
	TitanX               *serialCaseContext `json:"titanx"`
}

type serialCaseContext struct {
	JobID     string `json:"job_id"`
	CommandID string `json:"command_id"`
	CaseCode  string `json:"case_code"`
	Round     *int   `json:"round"`
}

var serialCaseIdentifier = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,100}$`)

func parseSerialBoardReceipt(raw json.RawMessage) (adbBoardReceipt, bool) {
	var value serialBoardReceipt
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !canonicalBoardReceiptFields(raw) || decoder.Decode(&value) != nil ||
		len(value.Command) == 0 || len(value.Command) > 2048 || !boardLeaseID.MatchString(value.ReservationID) ||
		len(value.Stdout) > 3*4096 {
		return adbBoardReceipt{}, false
	}
	if test := value.TitanX; test != nil && (!serialCaseIdentifier.MatchString(test.JobID) ||
		!serialCaseIdentifier.MatchString(test.CommandID) ||
		(test.CaseCode != "" && !serialCaseIdentifier.MatchString(test.CaseCode)) ||
		(test.Round != nil && (*test.Round < 1 || *test.Round > 1000000))) {
		return adbBoardReceipt{}, false
	}
	window := value.SerialWindow
	switch value.State {
	case "checking":
		if window != nil || value.StartedAt != nil || value.FinishedAt != nil {
			return adbBoardReceipt{}, false
		}
	case "running", "exited", "unconfirmed":
		if window == nil || window.StartOff == nil || value.StartedAt == nil {
			return adbBoardReceipt{}, false
		}
		if value.State == "running" {
			if value.FinishedAt != nil {
				return adbBoardReceipt{}, false
			}
		} else if value.FinishedAt == nil {
			return adbBoardReceipt{}, false
		}
	default:
		return adbBoardReceipt{}, false
	}
	if value.State == "exited" {
		if value.ExitCode == nil || value.EndOff == nil || *value.EndOff < *window.StartOff ||
			value.StdoutTruncatedBytes == nil {
			return adbBoardReceipt{}, false
		}
	} else if value.ExitCode != nil || value.EndOff != nil || value.Stdout != "" || value.StdoutTruncatedBytes != nil {
		return adbBoardReceipt{}, false
	}
	return adbBoardReceipt{Command: value.Command, State: value.State, ReservationID: &value.ReservationID,
		ExitCode: value.ExitCode, SerialWindow: window}, true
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
		case "checking-shell", "sending-probe", "waiting-probe-response":
			if stage.AtMS == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}
