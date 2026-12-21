package stationapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const recipeMixed = "mixed-123456789012345678901234"

func mixedFixture() []CaseStep {
	return []CaseStep{{Kind: "shell", CaseID: recipeShell, Revision: 2, Channels: []string{"adb"}}, {Kind: "visual", Stage: "desktop", CaseID: "screen", Catalog: strings.Repeat("e", 64)}}
}

func TestMixedOnlySavedLocalReferences(t *testing.T) {
	pair := mixedFixture()
	ref := CaseStep{Kind: "mixed", CaseID: recipeMixed, Revision: 1}
	for _, invalid := range []CaseStep{
		ref, {Kind: "local", CaseID: "rtc-wake"}, {Kind: "check", Systems: []string{"debian"}},
		{Kind: "titanx", CaseID: "10"}, {Kind: "visual", CaseID: "TX-10", Stage: "team-desktop", Catalog: pair[1].Catalog, VisualSHA: pair[1].Catalog},
		{Kind: "flash", Storage: "scsi:0", Artifact: strings.Repeat("a", 24), Verify: "required"},
	} {
		if _, err := ParseMixedCase("invalid", append(pair, invalid)); err == nil {
			t.Fatal(invalid)
		}
	}
	for _, single := range pair {
		if _, err := ParseMixedCase("one execution method", []CaseStep{single, single}); err == nil {
			t.Fatal(single)
		}
	}
	if _, err := ParseMixedCase("pair", []Object{{"kind": "shell", "case_id": recipeShell, "case_revision": 2, "command": "inline"}, {"kind": "visual", "stage": "desktop", "case_id": "screen", "catalogue_revision": pair[1].Catalog}}); err == nil {
		t.Fatal("inline command")
	}
	session := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/board-test-cases" {
			t.Fatal(r.URL.Path)
		}
		json.NewEncoder(w).Encode(Object{"cases": []Object{{"kind": "mixed", "id": recipeMixed, "name": "pair", "revision": 1, "steps": pair}}})
	}), true, "test")
	plan := CasePlan{Name: "batch"}
	for i := 0; i < 16; i++ {
		plan.Steps = append(plan.Steps, ref)
	}
	expanded, groups, err := session.ExpandPlan(t.Context(), plan)
	if err != nil || len(expanded.Steps) != 32 || len(groups) != 32 || groups[31].Index != 2 {
		t.Fatal(err, groups)
	}
	plan.Steps = append(plan.Steps, pair[0])
	if _, _, err := session.ExpandPlan(t.Context(), plan); err == nil {
		t.Fatal("excessive expansion")
	}
	plan.Steps = []CaseStep{ref}
	plan.Steps[0].Revision++
	if _, _, err := session.ExpandPlan(t.Context(), plan); err == nil {
		t.Fatal("stale mixed version")
	}
	ref.Channels = []string{"serial"}
	if _, err := ParseCasePlan(CasePlan{Name: "override", Steps: []CaseStep{ref}}); err == nil {
		t.Fatal("route override")
	}
}
