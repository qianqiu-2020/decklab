// Package teamrounds keeps the workstation and collector's limits and
// on-disk representation for long personal script plans in sync.
package teamrounds

import (
	"fmt"
	"regexp"
	"time"
)

const (
	BatchLimit    = 16
	StandardLimit = 100
	ScriptLimit   = 1000
	Recent        = 20
)

// Archive is part of the original task's private details. Each position
// represents round index+1. Job and case identifiers are common to every
// round of a single-device, single-script plan. Keep timestamps in the
// platform's clock, without assuming a time zone.
type Archive struct {
	Job    string      `json:"job_id"`
	Case   int64       `json:"task_case_id"`
	States []string    `json:"states"`
	Times  [][2]string `json:"times,omitempty"`
}

var jobID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// Pack rejects mixed jobs, duplicate rounds and gaps. The caller has
// already verified these identifiers against the issued plan.
func Pack(rows []map[string]any) (*Archive, error) {
	a := &Archive{States: make([]string, len(rows))}
	for i, row := range rows {
		if i == 0 {
			a.Job, _ = row["job_id"].(string)
			a.Case, _ = row["task_case_id"].(int64)
		}
		if row["job_id"] != a.Job || row["task_case_id"] != a.Case || row["round"] != i+1 {
			return nil, fmt.Errorf("inconsistent script round %d", i+1)
		}
		a.States[i], _ = row["status"].(string)
		if row["started_at"] != nil || row["ended_at"] != nil {
			if a.Times == nil {
				a.Times = make([][2]string, len(rows))
			}
			a.Times[i] = [2]string{fmt.Sprint(row["started_at"]), fmt.Sprint(row["ended_at"])}
		}
		if (row["status_source"] == "round_log") != (row["status"] == "passed" && row["started_at"] != nil) {
			return nil, fmt.Errorf("inconsistent script evidence for round %d", i+1)
		}
	}
	if !a.Valid(len(rows)) {
		return nil, fmt.Errorf("invalid script round archive")
	}
	return a, nil
}

func (a *Archive) Valid(total int) bool {
	if a == nil || total <= StandardLimit || total > ScriptLimit || len(a.States) != total ||
		!jobID.MatchString(a.Job) || a.Case <= 0 || a.Times != nil && len(a.Times) != total {
		return false
	}
	for i, s := range a.States {
		if s != "passed" && s != "failed" && s != "uncertain" {
			return false
		}
		if a.Times != nil && a.Times[i] != [2]string{} {
			pair := a.Times[i]
			for _, stamp := range pair {
				when, err := time.Parse(time.DateTime, stamp)
				if err != nil || when.Format(time.DateTime) != stamp {
					return false
				}
			}
			if pair[0] > pair[1] {
				return false
			}
		}
	}
	return true
}

// Row reconstructs the existing per-round API representation.
func (a *Archive) Row(n int) map[string]any {
	if n < 1 || n > len(a.States) {
		return nil
	}
	r := map[string]any{"job_id": a.Job, "task_case_id": a.Case, "round": n, "status": a.States[n-1]}
	if a.Times != nil && a.Times[n-1][0] != "" {
		r["started_at"], r["ended_at"] = a.Times[n-1][0], a.Times[n-1][1]
		if r["status"] == "passed" {
			r["status_source"] = "round_log"
		}
	}
	return r
}
