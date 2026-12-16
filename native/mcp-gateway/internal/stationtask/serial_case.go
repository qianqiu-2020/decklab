package stationtask

import (
	"encoding/json"
	"reflect"
	"strings"
	"unicode/utf8"
)

// A serial case is one serial-command on one attachment. Keep the saved
// revision and each observed exit with the task even if the case is edited.
type SerialCaseReport struct {
	ID       string           `json:"id"`
	Revision int64            `json:"revision"`
	Name     string           `json:"name"`
	Timeout  int              `json:"timeout"`
	Steps    []SerialCaseStep `json:"steps"`
}

type SerialCaseStep struct {
	Command   string   `json:"command"`
	Expected  string   `json:"expected"`
	Started   *float64 `json:"started_at,omitempty"`
	Finished  *float64 `json:"finished_at,omitempty"`
	Exit      *int     `json:"exit_code,omitempty"`
	Matched   *bool    `json:"expected_matched,omitempty"`
	Stdout    string   `json:"stdout,omitempty"`
	Truncated int      `json:"stdout_truncated_bytes,omitempty"`
}

func (s SerialCaseStep) Passed() bool {
	return s.Exit != nil && *s.Exit == 0 && (s.Matched == nil || *s.Matched)
}

func (s *SerialCaseReport) valid(value serialBoardReceipt) bool {
	if !shellCaseID.MatchString(s.ID) || s.Revision < 1 || len(s.Steps) < 1 || len(s.Steps) > 16 ||
		s.Timeout < 1 || s.Timeout > 180 || s.Name == "" || utf8.RuneCountInString(s.Name) > 80 ||
		value.InputSize != nil || value.TitanX != nil {
		return false
	}
	last, size := -1, 0
	for i, step := range s.Steps {
		size += len(step.Command) + len(step.Expected)
		if !checkedShellCaseScript(step.Command) || len(step.Expected) > 256 || size > 8192 ||
			len(step.Stdout) > 3*4096 || step.Truncated < 0 {
			return false
		}
		if step.Started != nil {
			if i > 0 && !s.Steps[i-1].Passed() {
				return false
			}
			last = i
		}
		if step.Exit == nil {
			if step.Finished != nil || step.Matched != nil || step.Stdout != "" || step.Truncated != 0 {
				return false
			}
		} else if step.Started == nil || step.Finished == nil || *step.Exit < 0 || *step.Exit > 255 ||
			(step.Expected != "") != (step.Matched != nil) ||
			step.Matched != nil && step.Truncated == 0 && *step.Matched != strings.Contains(step.Stdout, step.Expected) {
			return false
		}
	}
	if value.State == "checking" {
		return last < 0
	}
	if last < 0 {
		return false
	}
	step := s.Steps[last]
	if value.State == "exited" {
		return step.Exit != nil && value.ExitCode != nil && int(*value.ExitCode) == *step.Exit &&
			(!step.Passed() || last == len(s.Steps)-1)
	}
	return value.State == "running" || value.State == "unconfirmed"
}

func sameSerialCase(saved json.RawMessage, next *SerialCaseReport) bool {
	if saved == nil {
		return true
	}
	var before serialBoardReceipt
	if json.Unmarshal(saved, &before) != nil {
		return false
	}
	prev := before.LocalCase
	if prev == nil || next == nil {
		return prev == next
	}
	if prev.ID != next.ID || prev.Revision != next.Revision || prev.Name != next.Name ||
		prev.Timeout != next.Timeout || len(prev.Steps) != len(next.Steps) {
		return false
	}
	for i, step := range prev.Steps {
		n := next.Steps[i]
		if step.Command != n.Command || step.Expected != n.Expected ||
			step.Started != nil && !reflect.DeepEqual(step.Started, n.Started) ||
			step.Exit != nil && !reflect.DeepEqual(step, n) {
			return false
		}
	}
	return true
}
