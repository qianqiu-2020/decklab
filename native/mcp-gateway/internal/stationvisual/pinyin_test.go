//go:build decklab_registry_slice

package stationvisual

import (
	"maps"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
)

func TestPinyinReviewedTeamScope(t *testing.T) {
	approved := Object{"id": 4931, "code": "OS_DEBIAN_FCITX_0001", "visual_sha256": "500a22725e84bbc306efb20a2e4af30edf2c65e11af6df799550a66c47509a7a"}
	steps := func() []Object {
		v := make([]Object, 10)
		for i := range v {
			v[i] = Object{}
		}
		return v
	}
	for _, stage := range []string{"team-login-desktop", "team-desktop"} {
		actions := steps()
		if err := bindTeamEnvironment(stage, approved, actions, nil, false); err != nil {
			t.Fatal(err)
		}
		for i, c := range actions {
			if c["pinyin_step"] != i+1 || c["input_limits"] != nil || pinyinInstructions(i+1) == "" {
				t.Fatalf("%s step %d changed", stage, i+1)
			}
		}
		if err := bindTeamEnvironment(stage, approved, steps()[:9], nil, false); err == nil {
			t.Fatal("missing step accepted")
		}
		if err := bindTeamEnvironment(stage, approved, steps(), nil, true); err == nil {
			t.Fatal("camera accepted")
		}
	}
	for field, replacement := range (Object{"id": 4932, "code": "other", "visual_sha256": "other"}) {
		other := maps.Clone(approved)
		other[field] = replacement
		actions := steps()
		if err := bindTeamEnvironment("team-desktop", other, actions, nil, false); err != nil {
			t.Fatal(err)
		}
		for _, c := range actions {
			if c["pinyin_step"] != nil {
				t.Fatalf("unapproved %s bound", field)
			}
		}
	}
}

func TestPinyinIgnoresSuppliedConfirmation(t *testing.T) {
	for _, ready := range []bool{false, true} {
		r := &registration{}
		result := Object{"verdict": "PASS", "pinyin_input_confirmed": true}
		d := &stationagent.DesktopTurn{Events: []Object{{"ok": true, "tool": "press_desktop_key", "id": "job", "outcome": "acknowledged"}}}
		if err := r.judge(Object{"pinyin_step": 8}, result, d, ready); err != nil {
			t.Fatal(err)
		}
		if result["pinyin_input_confirmed"] != nil || result["verdict"] != "INCONCLUSIVE" {
			t.Fatal("accepted self-reported confirmation")
		}
	}
}
