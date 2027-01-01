package stationcases

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlanImageReferences(t *testing.T) {
	image := PlanImage{TaskID: strings.Repeat("1", 24), Name: "Debian test.tar.gz", SHA256: strings.Repeat("a", 64),
		FirmwareSHA256: strings.Repeat("b", 64), CaseID: "shell-" + strings.Repeat("3", 24), Revision: 1}
	check := PlanStep{Kind: "check", Channels: []string{"adb"}, Systems: []string{"debian"}, ImageTaskID: image.TaskID}
	verify := *image.VerifyStep()
	plan := StepPlan{Name: "Demo", Steps: []PlanStep{check, verify}}
	out, e := ParseStepPlan(plan)
	if !image.Valid() || e != nil || !image.Matches(out.Steps) {
		t.Fatal(e, out)
	}
	if image.Matches(out.Steps[:1]) {
		t.Fatal("omitted verifier")
	}
	out.Steps[1].Revision++
	if image.Matches(out.Steps) {
		t.Fatal("accepted changed verifier")
	}
	for _, bad := range []struct {
		index int
		key   string
		value any
	}{
		{0, "image_task_id", nil}, {0, "image_task_id", ""}, {0, "image_task_id", "bad-id"},
		{0, "systems", []string{"ubuntu"}}, {0, "channels", []string{"ssh"}},
		{1, "image_task_id", strings.Repeat("c", 24)}, {1, "channels", []string{"serial"}}, {1, "retries", 1},
	} {
		data, _ := json.Marshal(plan)
		var raw map[string]any
		if e := json.Unmarshal(data, &raw); e != nil {
			t.Fatal(e)
		}
		raw["steps"].([]any)[bad.index].(map[string]any)[bad.key] = bad.value
		if _, err := ParseStepPlan(raw); err == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	check.ImageTaskID = ""
	if _, err := ParseStepPlan(StepPlan{Name: "orphan", Steps: []PlanStep{check, verify}}); err == nil {
		t.Fatal("orphan verification")
	}
	for _, name := range []string{"", "https://example.test/image", "a?key=example", "a\\file", "a\nb"} {
		image.Name = name
		if image.Valid() {
			t.Fatal("accepted non-display name", name)
		}
	}
}

func TestPlanImageVersions(t *testing.T) {
	var image PlanImage
	os := map[string]any{"id": "debian", "version_id": "13", "image_version": "1.0.0", "build_id": "2026.01"}
	first := map[string]any{"os": os, "kernels": []any{
		map[string]any{"source": "kernel-banner", "release": "6.12.1+a.2"},
		map[string]any{"source": "modules", "release": "6.12.1"}}}
	disk := map[string]any{"partitions": []any{first, first}}
	if !image.SetVersions([]map[string]any{disk}) {
		t.Fatal("unambiguous whole-disk metadata")
	}
	if image.VersionID != "13" || image.ImageVersion != "1.0.0" || image.BuildID != "2026.01" || image.Kernel != "6.12.1+a.2" {
		t.Fatal(image)
	}
	other := map[string]any{"os": map[string]any{"id": "debian", "build_id": "untrusted value", "version_id": "12"},
		"kernels": []any{map[string]any{"source": "kernel-banner", "release": "6.12.2"}}}
	image.SetVersions([]map[string]any{first, other, first})
	if image.VersionID != "" || image.BuildID != "" || image.Kernel != "" || image.ImageVersion != "1.0.0" {
		t.Fatal("ambiguous values survived", image)
	}
	if image.SetVersions([]map[string]any{disk, {"os": map[string]any{"id": "bianbu"}}}) {
		t.Fatal("mixed system image was trusted")
	}
}

func TestPostFlashGateNeedsAnAdjacentDebianWrite(t *testing.T) {
	flash := PlanStep{Kind: "flash", Artifact: strings.Repeat("1", 24), Storage: "mmc:2", Verify: "required"}
	gate := PlanStep{Kind: "check", Systems: []string{"debian"}, Channels: []string{"adb"}, AfterFlash: true}
	plain := gate
	plain.AfterFlash = false
	for _, steps := range [][]PlanStep{{flash, gate}, {plain, flash, gate, plain, flash, gate}} {
		parsed, err := ParseStepPlan(StepPlan{Name: "test", Steps: steps})
		if err != nil || !parsed.Steps[len(steps)-1].AfterFlash {
			t.Fatal(parsed, err)
		}
	}
	for _, steps := range [][]PlanStep{{gate}, {plain, gate}, {flash, plain, gate}, {flash, gate, gate}} {
		if _, err := ParseStepPlan(StepPlan{Name: "test", Steps: steps}); err == nil {
			t.Fatal(steps)
		}
	}
	for _, change := range []struct {
		index int
		key   string
		value any
	}{
		{0, "after_flash", true}, {1, "after_flash", nil}, {1, "after_flash", false}, {1, "after_flash", "true"},
		{1, "image_task_id", strings.Repeat("b", 24)}, {1, "channels", []string{"adb", "ssh"}}, {1, "systems", []string{"ubuntu"}},
	} {
		raw, _ := json.Marshal(StepPlan{Name: "test", Steps: []PlanStep{flash, gate}})
		var input map[string]any
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
		input["steps"].([]any)[change.index].(map[string]any)[change.key] = change.value
		if _, err := ParseStepPlan(input); err == nil {
			t.Fatal(change)
		}
	}
}
