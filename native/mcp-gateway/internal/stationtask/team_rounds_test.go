//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/teamrounds"
)

func TestLongTeamRunJournal(t *testing.T) {
	for _, test := range []struct {
		n, passed, status int
		state             string
	}{
		{101, 101, 2, "completed"}, {500, 500, 2, "completed"}, {500, 20, 2, "failed"}, {1000, 999, 2, "failed"},
		{1000, 1000, 2, "failed"}, {1000, 1000, 2, "completed"}, {1000, 499, -2, "cancelled"}, {500, 18, -3, "failed"},
	} {
		t.Run(fmt.Sprintf("%d-%d-%s", test.n, test.passed, test.state), func(t *testing.T) {
			conn, q, _ := teamFixture(t)
			if _, err := conn.ExecContext(t.Context(), "ALTER TABLE task_flash_targets ADD COLUMN generation TEXT"); err != nil {
				t.Fatal(err)
			}
			q.Rounds = test.n
			q.PlatformDevice = "pc-example:4"
			if _, err := teamRunJournal(t.Context(), conn, q); err != nil {
				t.Fatal(err)
			}
			teamAction(t, conn, q, "claim", nil)
			teamAction(t, conn, q, "creating", func(r *teamRunRequest) {
				r.Result = teamStartResult(q, fmt.Sprintf(`,"personal":true,"target":"pc","script_sha256":%q`, strings.Repeat("e", 64)))
			})
			plan := func(r *teamRunRequest) { r.PlatformID = 42 }
			teamAction(t, conn, q, "created", plan)
			teamAction(t, conn, q, "issue", plan)
			teamAction(t, conn, q, "progress", func(r *teamRunRequest) {
				r.Progress = json.RawMessage(fmt.Sprintf(`{"phase":"reading-team-results","total":%d,"done":%d}`, test.n, test.passed))
			})
			teamAction(t, conn, q, "terminal", func(r *teamRunRequest) { plan(r); r.PlatformStatus = &test.status })
			arch := &teamrounds.Archive{Job: "42_1", Case: 9007199254740993, States: make([]string, test.n), Times: make([][2]string, test.n)}
			for i := range arch.States {
				arch.Times[i] = [2]string{"2026-01-02 00:00:01", "2026-01-02 00:00:02"}
				switch {
				case i < test.passed:
					arch.States[i] = "passed"
				case i == test.passed:
					arch.States[i] = "failed"
				default:
					arch.States[i] = "uncertain"
				}
			}
			finish := teamRunRequest{TaskID: q.TaskID, Actor: q.Actor, Action: "finish", Archive: arch}
			if test.state != "completed" {
				finish.Error = "plan stopped"
			}
			finish.Cancelled = test.state == "cancelled"
			data, _ := json.Marshal(finish)
			if len(data)+256 > MaxBoardRegistryRequestBytes {
				t.Fatal("oversized request", len(data))
			}
			arch.States[0] = "invalid"
			if _, err := teamRunJournal(t.Context(), conn, finish); err == nil {
				t.Fatal("accepted invalid archive")
			}
			arch.States[0] = "passed"
			if test.passed != test.n {
				bad := finish
				bad.Error = ""
				bad.Cancelled = false
				ok := true
				bad.Completed = &ok
				if _, err := teamRunJournal(t.Context(), conn, bad); err == nil {
					t.Fatal("accepted partial success")
				}
			}
			if _, err := teamRunJournal(t.Context(), conn, finish); err != nil {
				t.Fatal(err)
			}
			if reply, err := teamRunJournal(t.Context(), conn, finish); err != nil || !reply.Replayed {
				t.Fatal("not replayed", err)
			}
			if state, outcome := teamState(t, conn, q.TaskID); state != test.state || outcome != "observed" || teamHolds(t, conn, q.TaskID) != "" {
				t.Fatal(state, outcome)
			}
			lookup := ReceiptQuery{TaskID: &q.TaskID, Actor: q.Actor, Serial: &q.Serial}
			read := ReadReceipt(t.Context(), conn, lookup)
			if read.Task == nil || len(read.Task.Result) > 8192 || bytes.Contains(read.Task.Flash, []byte("round_archive")) {
				t.Fatalf("unexpected task: status=%v error=%v", read.Status, read.Detail)
			}
			var result struct {
				Total  int                   `json:"total_rounds"`
				Passed int                   `json:"completed_rounds"`
				First  struct{ Round int }   `json:"first_issue"`
				Recent []struct{ Round int } `json:"recent_rounds"`
			}
			if err := json.Unmarshal(read.Task.Result, &result); err != nil || result.Passed != test.passed || result.Total != test.n ||
				len(result.Recent) != teamrounds.Recent || result.Recent[len(result.Recent)-1].Round != test.n ||
				test.n != test.passed && result.First.Round != test.passed+1 {
				t.Fatal("wrong summary", result, err)
			}
			lookup.TeamArchive = true
			detail := ReadReceipt(t.Context(), conn, lookup)
			var d teamRunDetails
			if detail.Task == nil || json.Unmarshal(detail.Task.Flash, &d) != nil || !d.Archive.Valid(test.n) || d.Archive.Row(test.passed)["status_source"] != "round_log" {
				t.Fatal("lost archive")
			}
			other := "other-board"
			lookup.Serial = &other
			if ReadReceipt(t.Context(), conn, lookup).Task != nil {
				t.Fatal("cross-board archive")
			}
		})
	}
}

func TestTeamRunRejectsOversizedPlans(t *testing.T) {
	_, q, _ := teamFixture(t)
	for _, n := range []int{1001, 101} {
		q.Rounds = n
		*q.Delegated = n > 1000
		if validateTeamRun(q) == nil {
			t.Fatal("unexpected admission", n)
		}
	}
}
