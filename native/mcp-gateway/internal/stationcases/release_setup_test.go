package stationcases

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func setupFixture(t *testing.T) (*ReleaseIndex, object, PlanStep, object, string) {
	t.Helper()
	var checks, profiles []any
	var item object
	var step PlanStep
	for i, key := range []string{"GUI-01", "GUI-02", "GUI-03", "GUI-17"} {
		action, expect := "inspect "+key, "visible"
		code, name, pre := fmt.Sprintf("OS_DESKTOP_VISUAL_%d", i+1), "sample", "DeckLab "+key+" · setup"
		steps := []object{{"command": action, "expected": expect}}
		sum := VisualDigest(code, name, pre, steps)
		ref := object{"id": fmt.Sprint(i + 1), "code": code, "target": "desktop", "sha256": sum}
		checks = append(checks, object{"mode": "setup", "id": key, "both": ref})
		profiles = append(profiles, object{"id": key, "session": "setup", "steps": action, "assertion": expect})
		if i == 0 {
			step = PlanStep{Kind: "visual", Stage: "team-setup", CaseID: "TX-1", CaseCode: code, VisualSHA: sum, Catalog: strings.Repeat("e", 64), DesktopTransport: "usb"}
			item = object{"id": json.Number("1"), "code": code, "name": name, "prerequisite": pre, "steps": steps, "visual_sha256": sum,
				"target": "desktop", "personal": true, "reviewed": true, "review_status": json.Number("2"), "runnable": true, "execution_mode": "ai_visual",
				"projects_explicit": true, "projects": []any{object{"code": "K3"}}, "project": "K3", "desktop_access": "allowed", "desktop_usb_available": true,
				"required_system": "debian", "required_desktop": "gnome", "device_code": "demo:3", "device_state": "idle"}
		}
	}
	doc := object{"release_plan": object{"checks": checks}, "gui_checks": profiles}
	raw, e := json.Marshal([][]any{checks, profiles})
	if e != nil {
		t.Fatal(e)
	}
	approval := fmt.Sprintf("%x", sha256.Sum256(raw))
	return &ReleaseIndex{setup: approvedSetup(doc, approval)}, doc, step, item, approval
}

func TestK1SetupApprovalAndSelection(t *testing.T) {
	idx, doc, _, _, approval := setupFixture(t)
	if !idx.HasK1Setup() || (*ReleaseIndex)(nil).HasK1Setup() || approvedSetup(doc, setupApproval) != nil {
		t.Fatal("wrong approval")
	}
	full := []string{"GUI-01", "GUI-02", "GUI-03", "GUI-17"}
	if !idx.SetupSelection(full[:1]) || !idx.SetupSelection(full) {
		t.Fatal("missing selection")
	}
	for _, ids := range [][]string{nil, full[:2], full[1:2], full[:3], {"GUI-01", "GUI-03", "GUI-02", "GUI-17"}, {"GUI-01", "GUI-02", "GUI-03", "GUI-04"}, {"GUI-01", "GUI-01", "GUI-03", "GUI-17"}, append(slices.Clone(full), "GUI-17")} {
		if idx.SetupSelection(ids) {
			t.Fatalf("unexpected selection %v", ids)
		}
	}
	for _, mutate := range []func([]any, []any){
		func(c, p []any) { c[2].(object)["both"].(object)["sha256"] = strings.Repeat("f", 64) },
		func(c, p []any) { c[1].(object)["both"].(object)["code"] = "other" },
		func(c, p []any) { c[0].(object)["both"].(object)["id"] = "42" },
		func(c, p []any) { c[3].(object)["mode"] = "login" },
		func(c, p []any) { p[1].(object)["desktop"] = "interact" },
		func(c, p []any) { p[3].(object)["steps"] = "changed" },
		func(c, p []any) { p[2].(object)["required_inputs"] = []string{"type_desktop_text"} },
		func(c, p []any) { c[1], c[2] = c[2], c[1]; p[1], p[2] = p[2], p[1] },
	} {
		_, doc, _, _, _ := setupFixture(t)
		mutate(doc["release_plan"].(object)["checks"].([]any), doc["gui_checks"].([]any))
		if approvedSetup(doc, approval) != nil {
			t.Fatal("accepted changed catalogue")
		}
	}
}

func TestK1SetupMember(t *testing.T) {
	idx, _, step, item, _ := setupFixture(t)
	if id, err := idx.K1SetupMember(step, item); err != nil || id != "GUI-01" || !VisualNeedsBinding("K1", item) || VisualNeedsBinding("K3", item) {
		t.Fatal(id, err)
	}
	if _, err := (*ReleaseIndex)(nil).K1SetupMember(step, item); err == nil {
		t.Fatal("missing index")
	}
	for k, v := range (object{"id": 9, "code": "OTHER", "name": "changed", "prerequisite": "DeckLab GUI-02 · other", "steps": []any{object{"command": "wrong", "expected": "visible"}},
		"visual_sha256": "", "target": "board", "personal": false, "reviewed": false, "review_status": "2", "runnable": false, "execution_mode": "script",
		"projects_explicit": false, "project": "K1", "desktop_access": "blocked", "desktop_usb_available": false, "required_system": "other",
		"required_desktop": "other", "device_code": " ", "device_state": "busy", "projects": []any{object{"code": "K3"}, object{"code": "K1"}}}) {
		m := maps.Clone(item)
		m[k] = v
		if _, e := idx.K1SetupMember(step, m); e == nil {
			t.Error("accepted", k)
		}
		delete(m, k)
		if _, e := idx.K1SetupMember(step, m); e == nil {
			t.Error("accepted missing", k)
		}
	}
	for _, edit := range []func(*PlanStep){
		func(s *PlanStep) { s.CaseCode = "" }, func(s *PlanStep) { s.CaseID = "TX-4" }, func(s *PlanStep) { s.VisualSHA = strings.Repeat("d", 64) }, func(s *PlanStep) { s.Kind = "titanx" },
		func(s *PlanStep) { s.Stage = "team-login" }, func(s *PlanStep) { s.DesktopTransport = "" }, func(s *PlanStep) { s.Catalog = "old" },
	} {
		v := step
		edit(&v)
		if _, err := idx.K1SetupMember(v, item); err == nil {
			t.Error("unapproved step", v)
		}
	}
	for _, native := range []string{"K1", "Debian-K1"} {
		dual := maps.Clone(item)
		dual["projects"] = []object{{"code": "K3"}, {"code": native}}
		if VisualNeedsBinding("K1", dual) {
			t.Error("lost same-chip project", native)
		}
	}
	if VisualNeedsBinding("", object{"code": "SAMPLE"}) || !VisualNeedsBinding("", item) {
		t.Fatal("scope mismatch")
	}
}

func TestPlanSetupBoundToInternalContext(t *testing.T) {
	link := SetupBinding{Plan: strings.Repeat("e", 24), Step: 2, Serial: "example", Key: "demo", Connection: "current", Device: "demo:3", Profile: "GUI-01"}
	ctx := t.Context()
	if _, ok := PlanSetup(ctx); ok || !link.Valid() {
		t.Fatal("invalid initial context")
	}
	if got, ok := PlanSetup(WithSetupBinding(ctx, link)); !ok || got != link {
		t.Fatal("lost binding")
	}
	link.Profile = "GUI-02"
	if link.Valid() {
		t.Fatal("no previous boot")
	}
	link.Boot = "initial"
	link.Step++
	if !link.Valid() {
		t.Fatal("missing next binding")
	}
	link.Profile = "GUI-01"
	if link.Valid() {
		t.Fatal("repeated first step")
	}
	link.Profile = "GUI-05"
	if link.Valid() {
		t.Fatal("different group")
	}
}
