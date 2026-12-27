//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationtask"
)

func TestPersonalScriptRoundUsesOriginalReceipt(t *testing.T) {
	f := apiStation(t, false)
	digest := strings.Repeat("e", 64)
	row := object{"round": 1, "job_id": "91_234", "task_case_id": 52}
	v := view{f.a, f.a.board}
	for _, target := range []string{"pc", "board", ""} {
		result := object{"case_code": "DEMO_1", "personal": true, "script_sha256": digest}
		if target != "" {
			result["case_id"] = json.Number("37")
			result["target"] = target
		}
		got, err := f.s.teamRound(request{ctx: t.Context(), owner: true, actor: "web"}, v,
			&stationtask.TaskReceipt{ID: strings.Repeat("f", 24)}, result, row, 1)
		if err != nil || got["script_sha256"] != digest || got["target"] != result["target"] ||
			got["execution_mode"] != nil || got["plan_url"] != nil {
			t.Fatalf("personal script round: %v, %v", got, err)
		}
		if got["case_code"] != "DEMO_1" || target != "" && got["case_id"] != int64(37) ||
			target == "" && got["case_id"] != nil || child(got, "round")["task_case_id"] != 52 {
			t.Fatal("catalogue and plan case IDs must remain distinct", got)
		}
	}
}

func TestTeamProjectRequestDigest(t *testing.T) {
	f := apiStation(t, false)
	attempt := func(project any) (string, error) {
		data := object{"source": "titanx", "case": json.Number("19")}
		if project != nil {
			data["project"] = project
		}
		j := job{s: f.s, r: request{ctx: t.Context(), owner: true, actor: "web", data: data}}
		j.admission.Actor, j.admission.Serial, j.admission.ConnectionID, j.admission.RequestID = "web", f.a.serial(), f.a.id, "same-case-123"
		_, err := j.teamCase()
		return j.admission.InputDigest, err
	}
	before, e := attempt(nil)
	if e != nil {
		t.Fatal(e)
	}
	first, e := attempt("FIRST")
	if e != nil {
		t.Fatal(e)
	}
	next, e := attempt("SECOND")
	if e != nil {
		t.Fatal(e)
	}
	if first == "" || before == first || first == next {
		t.Fatal("project not bound to request")
	}
	if replay, e := attempt("FIRST"); e != nil || replay != first {
		t.Fatal("same project changed the request")
	}
	for _, invalid := range []any{"", true, "FIRST ", strings.Repeat("x", 33)} {
		if _, e := attempt(invalid); e == nil {
			t.Fatal("invalid project accepted")
		}
	}
}

func TestTeamVisualSerialIncludesInitialBoot(t *testing.T) {
	begin := time.Date(2026, 1, 1, 9, 0, 0, 0, time.Local)
	end := begin.Add(7 * time.Minute)
	task := &stationtask.TaskReceipt{Created: float64(begin.Unix()), Updated: float64(end.Unix())}
	row := object{"started_at": begin.Format(time.DateTime), "ended_at": end.Format(time.DateTime)}
	if a, b, clipped := teamSerialInterval(task, row, true); !a.Equal(begin) || !b.Equal(end) || clipped {
		t.Fatal("lost initial boot during desktop reconnection", a, b)
	}
	if a, b, clipped := teamSerialInterval(task, row, false); !a.Equal(end.Add(-5*time.Minute)) || !b.Equal(end) || !clipped {
		t.Fatal("script interval changed", a, b)
	}
	for _, bad := range []object{
		{"started_at": row["started_at"]},
		{"started_at": row["ended_at"], "ended_at": row["started_at"]},
		{"started_at": begin.Add(-time.Minute).Format(time.DateTime), "ended_at": row["ended_at"]},
		{"started_at": row["started_at"], "ended_at": end.Add(time.Minute).Format(time.DateTime)},
	} {
		if a, b, _ := teamSerialInterval(task, bad, true); !a.IsZero() || !b.IsZero() {
			t.Fatal("accepted unrelated serial interval", a, b)
		}
	}
}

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

func TestTeamArchivedRoundSurvivesProfileLoss(t *testing.T) {
	f := apiStation(t, false)
	profile := f.s.config.workbench.PersonalPath()
	if err := os.MkdirAll(filepath.Dir(profile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	v := view{f.a, f.a.board}
	task := &stationtask.TaskReceipt{ID: strings.Repeat("a", 24)}
	r := request{ctx: t.Context(), owner: true, actor: "web"}
	for _, personal := range []bool{true, false} {
		result := object{"personal": personal, "case_code": "DEMO_1", "platform_task_id": json.Number("23")}
		row := object{"round": 1, "status": "passed"}
		if personal {
			row["job_id"] = "23_1"
		}
		r.q = nil
		got, err := f.s.teamRound(r, v, task, result, row, 1)
		if err != nil || child(got, "round")["status"] != "passed" || got["case_code"] != "DEMO_1" || got["plan_url"] != nil || got["logs"] != nil {
			t.Fatal("lost original receipt or used another account", got, err)
		}
		warnings, _ := got["warnings"].([]string)
		if len(warnings) < 2 || !strings.Contains(warnings[0], "配置") || !strings.Contains(warnings[len(warnings)-1], "串口") {
			t.Fatalf("missing local evidence checks: %v", warnings)
		}
		r.q = url.Values{"log_cursor": {"7"}}
		if _, err := f.s.teamRound(r, v, task, result, row, 1); err == nil {
			t.Fatal("resolved cursor with invalid profile")
		}
		r.q = nil
		if _, err := f.s.teamRound(r, v, task, result, nil, 1); err == nil {
			t.Fatal("resolved live round with invalid profile")
		}
	}
}
