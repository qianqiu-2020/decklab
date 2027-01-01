package stationapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func releaseBoardFixture(chip string) Attachment {
	a := recipeBoard
	model := map[string]string{"K1": "spacemit k1-x MUSE-Pi-Pro board", "K3": "SpacemiT K3 Pico-ITX"}[chip]
	a.Row = Object{"alive": true, "serial": a.Serial, "key": a.Key, "connection_id": a.Connection, "info": Object{"serial": a.Serial, "model": model}}
	return a
}

func releaseFixture() *stationcases.ReleaseIndex {
	ref := func(n int, target string) *stationcases.ReleaseReference {
		return &stationcases.ReleaseReference{ID: fmt.Sprint(n), Code: fmt.Sprintf("EXAMPLE_%02d", n), Target: target, SHA: fmt.Sprintf("%064x", n)}
	}
	checks := []stationcases.ReleaseCheck{
		{ID: "SYS-08", Title: "CPU", Mode: "titanx", Both: ref(1, "board")},
		{ID: "SYS-09", Title: "Memory", Mode: "titanx", Both: ref(2, "board")},
		{ID: "SYS-11", Title: "Boot", Mode: "titanx", Both: ref(3, "board")},
		{ID: "RBT-01", Title: "Reboot", Mode: "reboot", K1: ref(4, "pc"), K3: ref(5, "pc")},
		{ID: "PWR-02", Title: "Wake", Mode: "reboot", Both: ref(6, "pc")},
		{ID: "GUI-25", Title: "Login", Mode: "login", Both: ref(7, "desktop")},
		{ID: "GUI-27", Title: "Reject", Mode: "login", Both: ref(8, "desktop")},
		{ID: "GUI-07", Title: "Editor", Mode: "desktop"},
		{ID: "GUI-05", Title: "Camera", Mode: "manual", Both: ref(9, "desktop")},
		{ID: "MAN-01", Title: "Cable", Mode: "manual"},
		{ID: "MAN-03", Title: "App", Mode: "manual"},
		{ID: "MAN-06", Title: "External", Mode: "manual"},
		{ID: "MAN-10", Title: "Upgrade", Mode: "manual"},
		{ID: "SYS-01", Title: "Info", Mode: "board"},
	}
	return &stationcases.ReleaseIndex{ID: "debian-release", Version: 1, Checks: checks}
}

// Mirror a cold, partially migrated personal station. Template generation
// may resolve references, but never claim a board or start a platform plan.
func TestMCPReleaseTemplate(t *testing.T) {
	idx := releaseFixture()
	revision := strings.Repeat("e", 64)
	for _, chip := range []string{"K1", "K3"} {
		for _, phase := range []string{"old", "migrating", "new"} {
			t.Run(chip+"-"+phase, func(t *testing.T) {
				calls := 0
				recipeBoard := releaseBoardFixture(chip)
				var s *Session
				s = PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					enc := json.NewEncoder(w)
					if r.URL.Path == "/api/case-plans" && r.Method == "POST" {
						var in Object
						d := json.NewDecoder(r.Body)
						d.UseNumber()
						if d.Decode(&in) != nil || in["action"] != "template" || in["serial"] != recipeBoard.Serial || in["request_id"] != nil {
							t.Fatal(in)
						}
						calls++
						out, e := s.ReleaseTemplate(r.Context(), recipeBoard, obj(in, "template"), idx, revision)
						if e != nil {
							t.Fatal(e)
						}
						enc.Encode(out)
						return
					}
					if r.Method != "GET" {
						t.Fatal("unexpected write", r.URL.Path)
					}
					if r.URL.Path == "/api/board-test-cases" {
						enc.Encode(Object{"cases": []Object{{"id": recipeShell, "revision": 2, "target": "board", "script": "true"}}})
						return
					}
					q := r.URL.Query()
					if r.URL.Path != "/api/team-test-cases" || q.Get("view") != "detail" {
						t.Fatal("unexpected operation", r.URL.Path)
					}
					for _, row := range idx.Checks {
						ref := row.Reference(chip)
						if ref == nil || ref.ID != q.Get("id") || ref.Code != q.Get("case_code") {
							continue
						}
						project := chip
						if ref.Target != "board" && (phase == "new" || phase == "migrating" && row.ID == "RBT-01") {
							project = "Debian-" + chip
						}
						item := Object{"target": ref.Target, "id": ref.ID, "code": ref.Code, "name": row.Title, "personal": true, "runnable": true, "reviewed": true,
							"execution_mode": "script", "script_sha256": ref.SHA, "projects": []Object{{"code": project}}, "projects_explicit": true}
						if ref.Target == "board" {
							item["project"] = "Debian"
							item["projects"] = []Object{{"code": "Debian", "board_models": []string{"K1-MUSE-Pi-Pro", "K3-Pico-ITX"}}}
						}
						if ref.Target == "desktop" {
							item["execution_mode"] = "ai_visual"
							item["prerequisite"] = "DeckLab " + row.ID + " · demo"
							item["visual_sha256"] = ref.SHA
							item["desktop_access"] = "allowed"
							item["desktop_usb_available"] = true
						}
						enc.Encode(Object{"mapped": true, "configured": true, "case": item})
						return
					}
					t.Fatal("unrecognized reference", q)
				}), true, "test")
				render := func(suite string, extra Object) (CasePlan, Object) {
					t.Helper()
					opts := Object{"id": idx.ID, "chip": chip, "suite": suite, "verify_case": Object{"case_id": recipeShell, "case_revision": json.Number("2")}}
					if has(extra, "auto_image") {
						delete(opts, "verify_case")
					}
					for k, v := range extra {
						opts[k] = v
					}
					res, e := s.Case(t.Context(), recipeBoard, "run_test_plan", Object{"action": "template", "device": recipeBoard.Key, "connection_id": recipeBoard.Connection, "template": opts})
					if e != nil || res["ok"] != true || res["review"] != nil || res["task_id"] != nil {
						t.Fatal(suite, e, res)
					}
					plan, e := ParseCasePlan(res["plan"])
					if e != nil || plan.WritesDisk() || !slices.Equal(plan.Steps[0].Systems, []string{"debian"}) || plan.Steps[0].Wait != 180 || plan.Steps[0].Retries != 3 {
						t.Fatal(e, plan)
					}
					return plan, obj(res, "coverage")
				}
				plan, coverage := render("release", nil)
				var order []string
				for _, step := range plan.Steps {
					order = append(order, step.Kind)
					if step.Kind == "shell" && (step.CaseID != recipeShell || step.Revision != 2 || !slices.Equal(step.Channels, []string{"adb"})) {
						t.Fatal(step)
					}
					if step.BoardSHA != "" && (step.Project != "Debian" || step.Rounds != 1) {
						t.Fatal("incorrect Debian project", step)
					}
					if step.ScriptSHA != "" && step.Rounds != 500 {
						t.Fatal("wrong aging budget")
					}
				}
				if strings.Join(order, " ") != "check shell titanx titanx titanx shell titanx shell titanx shell" || plan.Steps[6].CaseID != map[string]string{"K1": "4", "K3": "5"}[chip] {
					t.Fatal(plan)
				}
				if (plan.Steps[6].Project == "Debian-"+chip) != (phase != "old") || (plan.Steps[8].Project == "Debian-"+chip) != (phase == "new") {
					t.Fatal(plan.Steps)
				}
				excluded := obj(coverage, "excluded")
				if len(list(coverage, "selected")) != 5 || len(excluded) != 7 || list(excluded, "requires_previous_release")[0] != "MAN-10" || list(excluded, "requires_fixture")[0] != "GUI-05" {
					t.Fatal(coverage)
				}
				single, report := render("smoke", Object{"checks": []any{"SYS-09"}})
				if len(single.Steps) != 4 || list(report, "selected")[0].(Object)["requires"] != "memtester" {
					t.Fatal(single)
				}
				usb := Object{"desktop_transport": "usb"}
				login, _ := render("login", usb)
				if len(login.Steps) != 5 || login.Steps[2].CaseID != "TX-8" || login.Steps[3].CaseID != "TX-7" || login.Steps[2].DesktopTransport != "usb" {
					t.Fatal(login)
				}
				local, _ := render("local-desktop", usb)
				if len(local.Steps) != 4 || local.Steps[2].CaseID != "GUI-07" || local.Steps[2].Stage != "login-desktop" || local.Steps[2].Catalog != revision || calls != 4 {
					t.Fatal(local, calls)
				}
				image := &stationcases.PlanImage{TaskID: strings.Repeat("1", 24), Name: "demo.tar.gz", SHA256: strings.Repeat("a", 64),
					FirmwareSHA256: strings.Repeat("b", 64), CaseID: recipeShell, Revision: 2, Kernel: "6.12.1"}
				s.PlanImage = func(_ context.Context, a Attachment) (*stationcases.PlanImage, error) {
					if a.Serial != recipeBoard.Serial || a.Connection != recipeBoard.Connection {
						t.Fatal("different attachment")
					}
					return image, nil
				}
				if plain, cov := render("check", Object{"auto_image": false}); has(cov, "image") || len(plain.Steps) != 1 || plain.Steps[0].ImageTaskID != "" {
					t.Fatal("unexpected association on legacy template")
				}
				auto := Object{"auto_image": true}
				linked, cov := render("release", auto)
				if !image.Matches(linked.Steps) || len(linked.Steps) != len(plan.Steps) || obj(cov, "image")["task_id"] != image.TaskID || cov["verify_case"] != true {
					t.Fatal("release lost a pinned verification", linked, cov)
				}
				for i, s := range linked.Steps {
					if (s.Kind == "check" || s.Kind == "shell") != (s.ImageTaskID == image.TaskID) {
						t.Fatal("wrong image pin", i, s)
					}
				}
				check, _ := render("check", auto)
				review, e := s.ReviewPlanWithIndex(t.Context(), recipeBoard, check, idx)
				if e != nil || review.image == nil || *review.image != *image {
					t.Fatalf("review: %v %#v", e, review.image)
				}
				image = &stationcases.PlanImage{TaskID: strings.Repeat("2", 24), Name: "other.img", SHA256: strings.Repeat("c", 64)}
				if _, e = s.ReviewPlanWithIndex(t.Context(), recipeBoard, check, idx); e != errPlanImageChanged {
					t.Fatal("accepted replaced image", e)
				}
				check, cov = render("check", auto)
				if len(check.Steps) != 1 || !image.Matches(check.Steps) || cov["verify_case"] != false {
					t.Fatal("unproven script", check, cov)
				}
				image = nil
				check, cov = render("check", auto)
				if len(check.Steps) != 1 || check.Steps[0].ImageTaskID != "" || !has(cov, "image") || cov["image"] != nil || cov["verify_case"] != false {
					t.Fatal("expected a Debian ID check only", check, cov)
				}
			})
		}
	}
}

func TestReleaseTemplateRejectsUnsafeInputs(t *testing.T) {
	s := PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Fatal("invalid options made a request") }), true, "test")
	idx := releaseFixture()
	for _, extra := range []Object{
		{"auto_image": nil}, {"auto_image": "true"},
		{"auto_image": true, "verify_case": Object{"case_id": recipeShell, "case_revision": json.Number("2")}},
		// An older catalogue must reject layered templates before any team query.
		{"suite": "board"}, {"suite": "board", "layer": "kernel"},
		{"suite": "board", "layer": "power"}, {"suite": "smoke", "layer": "kernel"},
		{"suite": "daily-batch"}, {"suite": "daily-batch", "rounds": json.Number("500")},
		{"suite": "daily-batch", "checks": []any{"SYS-08"}}, {"suite": "system"},
		{"suite": "system", "chip": "K1"}, {"suite": "board", "layer": "io", "rounds": json.Number("1")},
		{"chip": "k3"}, {"suite": "unknown"}, {"rounds": json.Number("501")}, {"rounds": json.Number("0")}, {"target_storage": "disk"},
		{"suite": "smoke", "checks": []any{"GUI-05"}}, {"suite": "login", "checks": []any{"GUI-25", "GUI-25"}},
		{"suite": "release", "checks": []any{"SYS-08"}}, {"suite": "check", "desktop_transport": "usb"},
		{"verify_case": Object{"case_id": recipeMixed, "case_revision": json.Number("1")}}, {"suite": "check", "request_id": "extra"},
	} {
		opts := Object{"id": idx.ID, "chip": "K3", "suite": "release"}
		for k, v := range extra {
			opts[k] = v
		}
		if _, e := s.ReleaseTemplate(t.Context(), releaseBoardFixture("K3"), opts, idx, strings.Repeat("e", 64)); e == nil {
			t.Fatal(opts)
		}
	}
	old := Object{"projects": []any{Object{"code": "K3"}}}
	if _, err := idx.Checks[3].Project("K3", old); err == nil {
		t.Error("unproven label")
	}
	old["projects_explicit"] = false
	if _, err := idx.Checks[3].Project("K3", old); err == nil {
		t.Error("unrestricted label")
	}
	if _, err := idx.Checks[0].Project("K3", old); err == nil {
		t.Error("unexpected legacy smoke project")
	}
	if _, err := s.ReleaseTemplate(t.Context(), recipeBoard, Object{}, nil, strings.Repeat("e", 64)); err == nil {
		t.Error("missing release index")
	}
}
