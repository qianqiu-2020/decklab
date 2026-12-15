//go:build decklab_registry_slice

package stationcore

import (
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func TestTeamVisualRequiresReviewedDefinition(t *testing.T) {
	p, err := stationcases.NewPersonal("https://example.test", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("a", 64)
	c := teamCase{platform: p, item: object{"execution_mode": "ai_visual", "runnable": true, "visual_sha256": digest}}
	for _, candidate := range []string{"", strings.Repeat("b", 64), digest} {
		c.plan.VisualSHA256 = candidate
		if (c.verifyDefinition() == nil) != (candidate == digest) {
			t.Fatal("wrong decision for reviewed visual revision")
		}
	}
	c.item["runnable"] = false
	if c.verifyDefinition() == nil {
		t.Fatal("ran an ineligible visual case")
	}
	c.item = object{"execution_mode": "script", "runnable": true}
	if c.verifyDefinition() == nil {
		t.Fatal("silently switched a visual request to shell")
	}
	c.plan.VisualSHA256 = ""
	if err := c.verifyDefinition(); err != nil {
		t.Fatal(err)
	}
}

func TestTeamVisualRequiresAvailableAgentDesktop(t *testing.T) {
	for _, allow := range []bool{false, true} {
		f, c, base := desktopRecoveryFixture(t, "login", "vnc", 0, allow)
		sn := f.a.serial()
		if (f.s.checkTeamDesktop(sn) == nil) != allow || f.s.checkTeamDesktop("OTHER") == nil || c.workers.Load() != 0 {
			t.Fatal("desktop preflight must only read the target board's active settings")
		}
		if !allow {
			continue
		}
		session := child(f.call(t, "desktop/open", base, 200), "session")
		if f.s.checkTeamDesktop(sn) == nil {
			t.Error("offered an in-use desktop")
		}
		base["sid"] = session["id"]
		f.call(t, "desktop/close", base, 200)
		if err := f.s.checkTeamDesktop(sn); err != nil {
			t.Fatal(err)
		}
	}
}
