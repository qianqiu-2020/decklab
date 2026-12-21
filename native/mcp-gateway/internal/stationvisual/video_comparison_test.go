//go:build decklab_registry_slice

package stationvisual

import (
	"decklab/mcp-gateway/internal/stationagent"
	"maps"
	"strings"
	"testing"
)

func TestVideoDefinitionScope(t *testing.T) {
	profile := Object{"id": "GUI-20", "session": "desktop", "desktop": "interact", "fixture": "release-video.mp4", "steps": "watch", "assertion": "visible"}
	def := Object{"prerequisite": "DeckLab GUI-20 · Desktop", "steps": []Object{{"command": "watch", "expected": "visible"}},
		"visual_sha256": "0dbfb5f3af37bb71c6004a96644926022d4c275d58d5c0e58a248341fc50dc6e"}
	for _, tc := range []string{"exact", "desktop", "other", "unbound", "custom", "another-profile", "observe", "modified", "expected", "other-media", "camera", "multiple"} {
		t.Run(tc, func(t *testing.T) {
			c, p, stage := maps.Clone(def), maps.Clone(profile), "team-login-desktop"
			steps := []Object{{}}
			switch tc {
			case "desktop":
				stage = "team-desktop"
			case "other":
				c["visual_sha256"] = strings.Repeat("0", 64)
				c["video_comparison"] = true
			case "unbound":
				c["prerequisite"] = "ready"
			case "custom":
				p["custom"] = true
			case "another-profile":
				p["id"] = "GUI-19"
				c["prerequisite"] = "DeckLab GUI-19 · Desktop"
			case "observe":
				p["desktop"] = "observe"
			case "modified":
				p["steps"] = "something else"
			case "expected":
				p["assertion"] = "changed"
			case "other-media":
				p["fixture"] = "release-image.png"
			case "multiple":
				steps = append(steps, Object{})
			}
			err := bindTeamEnvironment(stage, c, steps, []Object{p}, tc == "camera")
			approved := tc == "exact" || tc == "desktop"
			if (err == nil) != (approved || tc == "other" || tc == "unbound") || (steps[0]["video_comparison"] == true) != approved {
				t.Fatal("unexpected comparison scope", err, steps)
			}
		})
	}
}

func TestVideoEvidenceIsLocal(t *testing.T) {
	for _, verdict := range []string{"PASS", "FAIL", "INCONCLUSIVE"} {
		r := &registration{}
		result := Object{"verdict": verdict, "video_comparison": Object{"reported": true, "previous_ms": 0, "current_ms": 1}}
		if err := r.judge(Object{"video_comparison": true}, result, &stationagent.DesktopTurn{}, true); err != nil || result["video_comparison"] != nil || result["verdict"] != "INCONCLUSIVE" {
			t.Fatal(err, result)
		}
	}
}
