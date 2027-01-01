//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

// Persist late checkpoints through the real registry and read them back by
// the original request. No worker, platform or device is involved.
func TestLongPlanJournal(t *testing.T) {
	f := apiStation(t, false)
	reg := f.s.registry
	ctx := t.Context()
	const n = stationcases.MaxPlanSteps
	def := stationapi.CasePlan{Name: "Full"}
	var report []object
	for i := 1; i <= n; i++ {
		def.Steps = append(def.Steps, stationapi.CaseStep{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}})
		report = append(report, object{"step": i, "state": "completed", "task_id": fmt.Sprintf("%024x", i), "message": strings.Repeat("x", 1400)})
	}
	if _, e := stationapi.ParseCasePlan(def); e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(def)
	p := stationtask.PlanAdmission{Actor: "web", Client: "first", RequestID: "full-plan-admission", TaskID: randomID(), Serial: f.a.serial(), ConnectionID: f.a.id, Digest: strings.Repeat("a", 64), Steps: n, Definition: raw}
	over := p
	over.Steps++
	if _, e := reg.AdmitPlan(ctx, over); e == nil {
		t.Fatal("accepted oversized plan")
	}
	over.Steps = n
	over.Expanded = raw
	if _, e := reg.AdmitPlan(ctx, over); e == nil {
		t.Fatal("expanded a mixed plan beyond its limit")
	}
	if r, e := reg.AdmitPlan(ctx, p); e != nil || r.Replayed {
		t.Fatal(r, e)
	}
	progress, _ := json.Marshal(object{"done": n, "total": n})
	rows, _ := json.Marshal(report)
	if len(rows) <= 128<<10 {
		t.Fatal("test report too small")
	}
	if ok, e := reg.PlanCheckpoint(ctx, p.TaskID, p.Actor, "completed", "verified", "", progress, rows); e != nil || !ok {
		t.Fatal(ok, e)
	}
	p.TaskID = randomID()
	replay, e := reg.AdmitPlan(ctx, p)
	if e != nil || !replay.Replayed || replay.TaskID == p.TaskID {
		t.Fatal(replay, e)
	}
	task := child(f.call(t, "task?id="+replay.TaskID, nil, 200), "task")
	saved, _ := child(task, "result")["report"].([]any)
	if task["state"] != "completed" || len(saved) != n || fmt.Sprint(saved[n-1].(object)["step"]) != fmt.Sprint(n) {
		t.Fatal("missing late checkpoint", task["state"], len(saved))
	}
}
