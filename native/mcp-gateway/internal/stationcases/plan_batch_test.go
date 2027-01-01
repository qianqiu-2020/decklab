package stationcases

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func groupedPlan(count int) StepPlan {
	p := StepPlan{Name: "Board batch", Steps: []PlanStep{{Kind: "check", Systems: []string{"debian"}}}}
	var group []int
	for i := range count {
		p.Steps = append(p.Steps, PlanStep{Kind: "titanx", Project: "Debian", CaseID: fmt.Sprint(101 + i), CaseCode: fmt.Sprintf("example_%d", i), Rounds: 1, BoardSHA: strings.Repeat("b", 64)})
		group = append(group, i+2)
	}
	p.TeamBatches = [][]int{group}
	return p
}

func TestBatchReferencesAndLimits(t *testing.T) {
	p := groupedPlan(16)
	p.Steps[1].Rounds = 85
	if _, err := ParseStepPlan(p); err != nil {
		t.Fatal(err)
	}
	p.Steps[1].Rounds++
	if _, err := ParseStepPlan(p); err == nil {
		t.Fatal("rounds")
	}
	p = groupedPlan(4)
	old := object{"name": p.Name, "steps": p.Steps}
	if prev, e := ParseStepPlan(old); e != nil || prev.TeamBatches != nil {
		t.Fatal(e)
	}
	for _, g := range []any{nil, []any{}, [][]int{{2}}, [][]int{{0, 1}}, [][]int{{1, 2}}, [][]int{{2, 4}}, [][]int{{3, 2}}, [][]int{{2, 3}, {3, 4}}, [][]int{{4, 5}, {2, 3}}, [][]int{{5, 6}}, []any{[]any{2, "3"}}} {
		old["team_batches"] = g
		if _, err := ParseStepPlan(old); err == nil {
			t.Fatal("ignored invalid selection", g)
		}
	}
	p.TeamBatches = [][]int{{2, 3}, {4, 5}}
	if _, err := ParseStepPlan(p); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		b, n := p.BatchAt(i + 1)
		if b != 1+i/2 || n != 1+i%2 {
			t.Fatal("wrong position")
		}
	}
	for i, change := range []func(*PlanStep){
		func(s *PlanStep) { s.Project = "K1" }, func(s *PlanStep) { s.Project = "" }, func(s *PlanStep) { s.BoardSHA = "" },
		func(s *PlanStep) { s.Rounds = 0 }, func(s *PlanStep) { s.CaseCode = "EXAMPLE_0" }, func(s *PlanStep) { s.CaseID = "101" },
		func(s *PlanStep) { s.Systems = []string{"debian"} }, func(s *PlanStep) { s.BoardSHA, s.ScriptSHA = "", s.BoardSHA },
		func(s *PlanStep) { s.Temporary = &TemporaryUpload{} }, func(s *PlanStep) { s.CaseCode = "" },
		func(s *PlanStep) { s.Kind = "visual" },
	} {
		q := groupedPlan(3)
		change(&q.Steps[2])
		if _, err := ParseStepPlan(q); err == nil {
			t.Fatal("unsafe group", i)
		}
	}
}

func TestSupplementOnlyAppliesToExactReviewedGroup(t *testing.T) {
	idx, gui := environmentFixture()
	p := groupedPlan(8)
	var pins []ReleaseReference
	for i, step := range p.Steps[1:] {
		pins = append(pins, ReleaseReference{ID: step.CaseID, Code: step.CaseCode, SHA: step.BoardSHA, Target: "board"})
		if i < 3 {
			idx.Checks[i].Both = &pins[i]
		}
	}
	source := object{"release_plan": idx, "gui_checks": gui}
	base, root := t.TempDir(), t.TempDir()
	write := func(dir, file string, v any) {
		buf, err := json.Marshal(v)
		if err != nil || os.WriteFile(filepath.Join(dir, file), buf, 0600) != nil {
			t.Fatal("write fixture")
		}
	}
	const file = "release-batch.json"
	write(base, "visual-cases.json", source)
	extra := object{"version": 1, "pins": pins}
	write(base, file, extra)
	check := func(want bool) *ReleaseIndex {
		got, e := InstalledReleaseIndex(base, root)
		if e != nil || got == nil || got.HasBatch() != want {
			t.Fatalf("want %t, got %v %v", want, got, e)
		}
		return got
	}
	check(false)
	write(root, file, extra)
	got := check(true)
	for _, model := range []string{"SpacemiT K3 CoM260 IFX", "SpacemiT K3 Pico-ITX", "spacemit k1-x MUSE-Pi-Pro board"} {
		scoped, err := got.ForBatch(p, 1, model)
		if err != nil || scoped == got || len(scoped.Checks) != len(got.Checks)+5 {
			t.Fatal(model, err)
		}
		for i, ref := range pins {
			step := p.Steps[i+1]
			if _, e := scoped.ScriptCheck(step, BoardChip(model), releaseItem(&ref, "Debian")); e != nil {
				t.Fatal(model, e)
			}
			if i >= 3 {
				if _, e := scoped.ScriptCheck(step, BoardChip(model), releaseItem(&ref, "K1", "K3")); e == nil {
					t.Fatal("extra project")
				}
				if key, _ := got.ScriptCheck(step, BoardChip(model), releaseItem(&ref, "Debian")); key != "" {
					t.Fatal("scope leaked to a single case")
				}
			}
		}
	}
	if SameBatchModel("SpacemiT K3 CoM260 IFX", "SpacemiT K3 Pico-ITX") {
		t.Fatal("wrong model")
	}
	if _, e := got.ForBatch(p, 1, "SpacemiT K3 other"); e == nil {
		t.Fatal("unknown model")
	}
	for i, change := range []func(*StepPlan){
		func(q *StepPlan) { q.TeamBatches[0] = q.TeamBatches[0][:7] }, func(q *StepPlan) { q.Steps[0].Systems = []string{"bianbu"} },
		func(q *StepPlan) { q.Steps[6].Project = "K3" },
		func(q *StepPlan) { q.Steps[6].CaseCode = "EXAMPLE_5" }, func(q *StepPlan) { q.Steps[4], q.Steps[7] = q.Steps[7], q.Steps[4] },
		func(q *StepPlan) { q.Steps[4].BoardSHA = strings.Repeat("c", 64) }, func(q *StepPlan) { q.Steps[6].Rounds = 2 },
	} {
		q := groupedPlan(8)
		change(&q)
		if _, e := got.ForBatch(q, 1, "SpacemiT K3 Pico-ITX"); e == nil {
			t.Fatal("unsafe reuse", i)
		}
	}
	extra["script"] = "x"
	write(root, file, extra)
	check(false)
	delete(extra, "script")
	pins[6].Code = strings.ToUpper(pins[0].Code)
	write(root, file, extra)
	check(false)
	pins[6].Code = "other"
	pins[0].SHA = strings.Repeat("0", 64)
	write(root, file, extra)
	check(false)
}
