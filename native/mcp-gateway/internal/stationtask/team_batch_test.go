//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/teamrounds"
)

func TestTeamBatchRecoveryKeepsOriginalMembers(t *testing.T) {
	for _, stage := range []string{"creating", "created", "issued", "terminal", "finished"} {
		t.Run(stage, func(t *testing.T) {
			ctx := t.Context()
			conn, req, _ := teamFixture(t)
			req.CaseID = 0
			for i := range 2 {
				req.Batch = append(req.Batch, teamrounds.Member{Pin: teamrounds.Pin{ID: int64(i + 1), Code: fmt.Sprintf("demo_%d", i), Project: "K3", Target: "board", SHA: strings.Repeat("a", 64), Total: 1}})
			}
			b := append(teamrounds.Batch{}, req.Batch...)
			receipt := func(platform, final bool) json.RawMessage {
				doc := map[string]any{"source": "titanx", "personal": true, "project": "K3", "platform_device": req.PlatformDevice,
					"platform_origin": req.PlatformOrigin, "platform_plan": "DeckLab-" + req.TaskID, "cases": b}
				if platform {
					doc["platform_task_id"] = 42
				}
				if final {
					doc["completed_rounds"] = b.Passed()
				}
				raw, _ := json.Marshal(doc)
				return raw
			}
			if _, err := teamRunJournal(ctx, conn, req); err != nil {
				t.Fatal(err)
			}
			teamAction(t, conn, req, "claim", nil)
			teamAction(t, conn, req, "creating", func(v *teamRunRequest) { v.Result = receipt(false, false) })
			status := 2
			if stage != "creating" {
				teamAction(t, conn, req, "created", func(v *teamRunRequest) { v.PlatformID = 42 })
			}
			if stage != "creating" && stage != "created" {
				attempt := teamRunRequest{Action: "issue", Actor: req.Actor, TaskID: req.TaskID, PlatformID: 42}
				for _, remote := range []int64{0, 501, 502} {
					b[0].Remote, b[1].Remote = 501, remote
					if remote == 502 {
						b[1].Code = "REPLACED"
					}
					attempt.Result = receipt(true, false)
					if _, err := teamRunJournal(ctx, conn, attempt); err == nil {
						t.Fatal("issued invalid members")
					}
				}
				b[1].Code = req.Batch[1].Code
				teamAction(t, conn, req, "issue", func(v *teamRunRequest) { v.PlatformID, v.Result = 42, receipt(true, false) })
				if _, err := teamRunJournal(ctx, conn, attempt); err == nil {
					t.Fatal("second start intent")
				}
			}
			if stage == "terminal" || stage == "finished" {
				teamAction(t, conn, req, "terminal", func(v *teamRunRequest) { v.PlatformID, v.PlatformStatus = 42, &status })
			}
			if stage == "finished" {
				for i := range b {
					m := &b[i]
					m.Completed, m.State, m.Job = new(int), "completed", "42_1"
					*m.Completed = 1
					m.Rounds = []teamrounds.Round{{Remote: m.Remote, Job: m.Job, Number: 1, Status: "passed"}}
				}
				finish := teamRunRequest{Action: "finish", Actor: req.Actor, TaskID: req.TaskID}
				b[1].Remote, b[1].Rounds[0].Remote = 503, 503
				finish.Result = receipt(true, true)
				if _, err := teamRunJournal(ctx, conn, finish); err == nil {
					t.Fatal("accepted replacement record")
				}
				b[1].Remote, b[1].Rounds[0].Remote = 502, 502
				finish.Result = receipt(true, true)
				if _, err := teamRunJournal(ctx, conn, finish); err != nil {
					t.Fatal(err)
				}
				if state, out := teamState(t, conn, req.TaskID); state != "completed" || out != "observed" {
					t.Fatal(state, out)
				}
			} else {
				if n, err := RecoverStation(ctx, conn); err != nil || n != 1 {
					t.Fatal(n, err)
				}
				want := map[string]string{"creating": "unknown", "created": "not-issued", "issued": "unknown", "terminal": "observed"}[stage]
				if state, out := teamState(t, conn, req.TaskID); state != "interrupted" || out != want {
					t.Fatal(state, out)
				}
			}
			if got, e := teamRunJournal(ctx, conn, req); e != nil || !got.Replayed || got.TaskID == nil || *got.TaskID != req.TaskID {
				t.Fatal("replayed", got, e)
			}
			if hold := teamHolds(t, conn, req.TaskID); (hold != "") != (stage == "issued") {
				t.Fatal(hold)
			}
			if stage != "issued" {
				return
			}
			recover := teamRunRequest{Action: "recover", TaskID: req.TaskID, Actor: "web", AttemptID: req.RequestID,
				Reason: "checked original plan", PlatformID: 43, PlatformOrigin: req.PlatformOrigin, PlatformStatus: &status, WorkerActive: new(bool)}
			if _, err := teamRunJournal(ctx, conn, recover); err == nil {
				t.Fatal("unrelated plan released the board")
			}
			recover.PlatformID = 42
			for range 2 {
				if _, err := teamRunJournal(ctx, conn, recover); err != nil {
					t.Fatal(err)
				}
			}
			if teamHolds(t, conn, req.TaskID) != "" {
				t.Fatal("still held")
			}
			if state, _ := teamState(t, conn, req.TaskID); state != "interrupted" {
				t.Fatal("recovery rewrote failed case", state)
			}
		})
	}
}
