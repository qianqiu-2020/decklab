package teamrounds

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/strictjson"
)

// Pin is immutable from admission. A platform caseOnlyId exists only after
// creation, and is committed with the issue intent before startTestPlan.
type Pin struct {
	ID      int64  `json:"case_id"`
	Code    string `json:"case_code"`
	Target  string `json:"target"`
	SHA     string `json:"script_sha256"`
	Project string `json:"project"`
	Total   int    `json:"total_rounds"`
}

type Member struct {
	Pin
	Remote    int64   `json:"task_case_id,omitempty"`
	Job       string  `json:"job_id,omitempty"`
	State     string  `json:"state,omitempty"`
	Completed *int    `json:"completed_rounds,omitempty"`
	Rounds    []Round `json:"recent_rounds,omitempty"`
}

type Round struct {
	Number  int    `json:"round"`
	Status  string `json:"status"`
	Job     string `json:"job_id"`
	Remote  int64  `json:"task_case_id"`
	Source  string `json:"status_source,omitempty"`
	Started string `json:"started_at,omitempty"`
	Ended   string `json:"ended_at,omitempty"`
}

type Batch []Member

var (
	caseCode = regexp.MustCompile("^[A-Za-z0-9._:-]{1,100}$")
	project  = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,31}$")
	digest   = regexp.MustCompile("^[0-9a-f]{64}$")
)

func CaseCode(code string) bool { return caseCode.MatchString(code) }

func (b Batch) Total() int {
	total := 0
	for _, m := range b {
		total += m.Total
	}
	return total
}

func (b Batch) Passed() int {
	n := 0
	for _, m := range b {
		if m.Completed != nil {
			n += *m.Completed
		}
	}
	return n
}

// Validate all positions against a single job. A missing round or a
// different case's successful round must never fill a gap.
func (b Batch) Valid(total int, issued, final bool) bool {
	if len(b) < 2 || len(b) > BatchLimit || total < 2 || total > StandardLimit || b.Total() != total || final && !issued {
		return false
	}
	for i, m := range b {
		if m.ID <= 0 || m.ID >= 1e15 || !CaseCode(m.Code) || !project.MatchString(m.Project) || b[0].Project != m.Project ||
			m.Target != "board" || !digest.MatchString(m.SHA) || m.Total < 1 || m.Total > StandardLimit || m.Remote < 0 || (m.Remote > 0) != issued {
			return false
		}
		for _, prev := range b[:i] {
			if prev.ID == m.ID || strings.EqualFold(prev.Code, m.Code) || issued && prev.Remote == m.Remote {
				return false
			}
		}
		if !final {
			if m.State != "" || m.Completed != nil || m.Rounds != nil || m.Job != "" {
				return false
			}
			continue
		}
		if !jobID.MatchString(m.Job) || m.Job != b[0].Job || m.Completed == nil || len(m.Rounds) != m.Total {
			return false
		}
		passed, failed := 0, false
		for n, r := range m.Rounds {
			if r.Number != n+1 || r.Job != m.Job || r.Remote != m.Remote {
				return false
			}
			switch r.Status {
			case "passed":
				passed++
			case "failed":
				failed = true
			case "uncertain":
			default:
				return false
			}
			if r.Started != "" || r.Ended != "" {
				for _, v := range []string{r.Started, r.Ended} {
					stamp, err := time.Parse(time.DateTime, v)
					if err != nil || stamp.Format(time.DateTime) != v {
						return false
					}
				}
				if r.Ended < r.Started {
					return false
				}
			}
			if r.Source != "" && r.Source != "round_log" || (r.Source == "round_log") != (r.Status == "passed" && r.Started != "") {
				return false
			}
		}
		expected := "interrupted"
		if failed {
			expected = "failed"
		} else if passed == m.Total {
			expected = "completed"
		}
		if passed != *m.Completed || m.State != expected {
			return false
		}
	}
	return true
}

func (b Batch) Matches(original Batch, issued bool) bool {
	if len(b) != len(original) {
		return false
	}
	for i, m := range b {
		if original[i].Pin != m.Pin || issued && original[i].Remote != m.Remote {
			return false
		}
	}
	return true
}

func (b Batch) Complete() bool {
	if !b.Valid(b.Total(), true, true) {
		return false
	}
	for _, m := range b {
		if m.State != "completed" {
			return false
		}
	}
	return true
}

func DecodeBatch(raw []byte) (Batch, error) {
	if _, err := strictjson.Decode(raw); err != nil {
		return nil, err
	}
	var b Batch
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&b); err != nil {
		return nil, err
	}
	return b, nil
}
