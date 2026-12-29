//go:build decklab_registry_slice

package stationvisual

import (
	"encoding/json"
	"maps"
	"strings"
	"sync"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func visualTeamFixture(t *testing.T, s *Service) (Object, Object) {
	t.Helper()
	steps := []Object{
		{"command": "点击文档", "expected": "内容可见"},
		{"command": "关闭文档", "expected": "显示桌面"},
	}
	hash := stationcases.VisualDigest("DOC", "阅读文档", "桌面已登录", steps)
	catalogue, err := s.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	req := Object{"stage": "team-desktop", "case_id": "TX-8", "visual_sha256": hash, "run_id": uid(), "revision": catalogue["revision"]}
	item := Object{"id": json.Number("8"), "code": "DOC", "name": "阅读文档", "execution_mode": "ai_visual", "personal": true, "target": "desktop", "review_status": json.Number("2"), "reviewed": true, "runnable": true,
		"desktop_access": "allowed", "visual_sha256": hash, "prerequisite": "桌面已登录", "steps": []any{steps[0], steps[1]}}
	return req, Object{"configured": true, "key": "demo", "mapped": true, "case": item}
}

func TestVisualTeamProfileRetainsInstalledSystem(t *testing.T) {
	profile := Object{"id": "GUI-01", "session": "desktop", "desktop": "observe", "required_system": "debian"}
	def := Object{"code": "CUSTOM_0001", "prerequisite": "DeckLab GUI-01 · demo"}
	if err := bindTeamEnvironment("team-desktop", def, []Object{{}}, []Object{profile}, false); err != nil {
		t.Fatal(err)
	}
	if def["required_system"] != "debian" || def["required_desktop"] != "gnome" {
		t.Fatal("changed code dropped profile requirements")
	}
}

func TestVisualTeamReviewedStepsOnly(t *testing.T) {
	s := fixture(t)
	req, detail := visualTeamFixture(t, s)
	req["case_code"] = "DOC"
	lookups := 0
	fetch := func(id int64) (Object, error) {
		if id != 8 {
			t.Fatalf("unexpected ID %v", id)
		}
		lookups++
		return detail, nil
	}
	r, run, err := s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
	if err != nil || r == nil {
		t.Fatalf("team registration: %v", err)
	}
	if len(rows(run["cases"])) != 2 || obj(run, "team_case")["code"] != "DOC" || run["case_code"] != "DOC" || run["visual_sha256"] != req["visual_sha256"] {
		t.Fatal("lost team reference")
	}
	for i, c := range rows(run["cases"]) {
		step := rows(obj(detail, "case")["steps"])[i]
		if !strings.Contains(str(c, "steps"), "桌面已登录") || !strings.HasSuffix(str(c, "steps"), str(step, "command")) ||
			c["assertion"] != step["expected"] || c["session"] != "desktop" || c["desktop"] != "interact" {
			t.Errorf("wrong step %d: %v", i, c)
		}
	}
	catalogue, _ := s.Catalogue()
	if catalogue["revision"] != req["revision"] || len(rows(catalogue["cases"])) != 1 {
		t.Fatal("mutated local catalogue")
	}
	second, receipt, err := s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
	if err != nil || second != nil || receipt["run_id"] != req["run_id"] || lookups != 1 {
		t.Fatalf("failed duplicate lookup: %v", err)
	}
	other := maps.Clone(req)
	other["case_code"] = "OTHER"
	_, _, err = s.beginWithTeam(other, Caller{Principal: "web"}, testBoard(), fetch)
	wantStatus(t, err, 409)
	delete(other, "case_code")
	other["visual_sha256"] = strings.Repeat("a", 64)
	_, _, err = s.beginWithTeam(other, Caller{Principal: "web"}, testBoard(), fetch)
	wantStatus(t, err, 409)
	if lookups != 1 {
		t.Fatal("contacted platform for an existing run")
	}
	if err := r.finish(); err != nil {
		t.Fatal(err)
	}
}

func TestVisualTeamBrowserPreference(t *testing.T) {
	s := fixture(t)
	req, detail := visualTeamFixture(t, s)
	fetch := func(int64) (Object, error) { return detail, nil }
	for _, bad := range []any{nil, "", "Firefox\n额外操作", []any{"Firefox"}} {
		req["preferred_browser"] = bad
		_, _, err := s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
		wantStatus(t, err, 400)
	}
	req["preferred_browser"] = "Firefox"
	plain := maps.Clone(req)
	plain["stage"] = "desktop"
	delete(plain, "visual_sha256")
	_, _, err := s.begin(plain, "web", testBoard(), false)
	wantStatus(t, err, 400)
	r, run, err := s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
	if err != nil {
		t.Fatal(err)
	}
	defer r.finish()
	if run["preferred_browser"] != "Firefox" || obj(run, "team_case")["visual_sha256"] != req["visual_sha256"] ||
		obj(run, "team_case")["preferred_browser"] != nil || rows(obj(run, "team_case")["steps"])[0]["command"] != "点击文档" {
		t.Fatal("preference changed the reviewed snapshot or was not recorded")
	}
	for _, c := range rows(run["cases"]) {
		if strings.Contains(str(c, "steps"), "Firefox") {
			t.Fatal("run preferences must not be copied into the archived steps")
		}
	}
	req["preferred_browser"] = "Chromium"
	_, _, err = s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
	wantStatus(t, err, 409)
}

func TestVisualTeamCompoundStep(t *testing.T) {
	req, detail := visualTeamFixture(t, fixture(t))
	item := obj(detail, "case")
	step := Object{"command": "新建文档，再从最近使用列表打开它", "expected": "打开的是刚才保存的文档"}
	item["steps"] = []any{step}
	hash := stationcases.VisualDigest("DOC", "阅读文档", "桌面已登录", []Object{step})
	item["visual_sha256"], req["visual_sha256"] = hash, hash
	def, steps, err := teamSteps(req, func(int64) (Object, error) { return detail, nil })
	if err != nil || len(steps) != 1 {
		t.Fatalf("compound step lost: %v", err)
	}
	message := str(steps[0], "steps")
	if !strings.HasPrefix(message, teamStepInstructions) || !strings.HasSuffix(message, str(step, "command")) ||
		steps[0]["assertion"] != step["expected"] || def["visual_sha256"] != hash ||
		rows(def["steps"])[0]["command"] != step["command"] {
		t.Fatal("execution guidance must not alter a reviewed command or its expectation")
	}
}

func TestVisualTeamRejectsStaleOrMalformedSource(t *testing.T) {
	s := fixture(t)
	cases := []struct {
		name   string
		change func(Object, Object, Object)
		status int
	}{
		{"wrong-id", func(_, _, c Object) { c["id"] = 9 }, 409},
		{"unreviewed", func(_, _, c Object) { c["reviewed"] = false }, 409},
		{"script", func(_, _, c Object) { c["execution_mode"] = "script" }, 409},
		{"unmapped", func(_, d, _ Object) { d["mapped"] = false }, 409},
		{"denied", func(_, _, c Object) { c["desktop_access"] = "disabled" }, 409},
		{"new-prerequisite", func(_, _, c Object) { c["prerequisite"] = "已注销" }, 409},
		{"new-expected", func(_, _, c Object) { rows(c["steps"])[1]["expected"] = "其他" }, 409},
		{"reordered", func(_, _, c Object) { v := c["steps"].([]any); v[0], v[1] = v[1], v[0] }, 409},
		{"malformed-step", func(_, _, c Object) { c["steps"] = append(c["steps"].([]any), nil) }, 409},
		{"bad-reference", func(p, _, _ Object) { p["case_id"] = "TX-08" }, 400},
		{"changed-code", func(p, _, _ Object) { p["case_code"] = "OTHER" }, 409},
		{"missing-hash", func(p, _, _ Object) { delete(p, "visual_sha256") }, 400},
		{"local-injection", func(p, _, c Object) { p["team_case"] = c }, 400},
		{"wrong-stage", func(p, _, _ Object) { p["stage"] = "desktop" }, 400},
		{"stale-catalogue", func(p, _, _ Object) { p["revision"] = uid() }, 409},
		{"oversized", func(p, _, c Object) {
			rows(c["steps"])[0]["command"] = strings.Repeat("看", 2001)
			digest := stationcases.VisualDigest("DOC", "阅读文档", "桌面已登录", rows(c["steps"]))
			c["visual_sha256"], p["visual_sha256"] = digest, digest
		}, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, d := visualTeamFixture(t, s)
			tc.change(p, d, obj(d, "case"))
			r, _, err := s.beginWithTeam(p, Caller{Principal: "web"}, testBoard(), func(int64) (Object, error) { return d, nil })
			wantStatus(t, err, tc.status)
			if r != nil || !s.Idle() {
				t.Fatal("invalid run started")
			}
		})
	}
	req, _ := visualTeamFixture(t, s)
	for _, a := range []struct {
		user  string
		agent bool
	}{{"maintainer", false}, {"web", true}} {
		_, _, err := s.beginWithTeam(req, Caller{Principal: a.user, FromAgent: a.agent}, testBoard(), func(int64) (Object, error) { t.Fatal("unauthorized lookup"); return nil, nil })
		wantStatus(t, err, 403)
	}
}

func TestVisualTeamConcurrentReference(t *testing.T) {
	s := fixture(t)
	req, detail := visualTeamFixture(t, s)
	started, proceed := make(chan struct{}, 2), make(chan struct{})
	fetch := func(int64) (Object, error) { started <- struct{}{}; <-proceed; return detail, nil }
	var wg sync.WaitGroup
	owners := make(chan *registration, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, reply, err := s.beginWithTeam(req, Caller{Principal: "web"}, testBoard(), fetch)
			if err != nil || reply["run_id"] != req["run_id"] {
				t.Errorf("unexpected duplicate: %v", err)
			}
			if r != nil {
				owners <- r
			}
		}()
	}
	<-started
	<-started
	close(proceed)
	wg.Wait()
	if len(owners) != 1 {
		t.Fatalf("started %d workers", len(owners))
	}
	if err := (<-owners).finish(); err != nil {
		t.Fatal(err)
	}
}

func TestMigratedTeamCasesUseInstalledEnvironment(t *testing.T) {
	for _, tt := range []struct {
		stage, session, mode string
		settings             Object
	}{
		{"team-setup", "setup", "observe", Object{"pixel_check": "true"}},
		{"team-desktop", "desktop", "interact", Object{"camera_test_card": true}},
		{"team-desktop", "desktop", "interact", Object{"fixture": "release-image.png"}},
		{"team-login", "login", "interact", Object{"login_action": "sign-in"}},
	} {
		t.Run(tt.stage, func(t *testing.T) {
			local := Object{"id": "GUI-01", "session": tt.session, "title": "check", "desktop": tt.mode, "steps": "inspect {sample}", "assertion": "visible"}
			maps.Copy(local, tt.settings)
			s := fixture(t, local)
			req, detail := visualTeamFixture(t, s)
			item := obj(detail, "case")
			setStep := func(command string) {
				step := Object{"command": command, "expected": "visible"}
				pre := "DeckLab GUI-01 · inspect"
				hash := stationcases.VisualDigest("DOC", "阅读文档", pre, []Object{step})
				item["prerequisite"], item["visual_sha256"], item["steps"] = pre, hash, []any{step}
				req["visual_sha256"] = hash
			}
			setStep("inspect {sample}")
			load := func(int64) (Object, error) { return detail, nil }
			req["stage"] = tt.stage
			who := Caller{Principal: "web"}
			if tt.session != "desktop" {
				req["stage"] = "team-desktop"
				if _, _, e := s.beginWithTeam(req, who, testBoard(), load); e == nil {
					t.Fatal("ran in wrong session")
				}
				req["stage"] = tt.stage
			}
			if tt.settings["camera_test_card"] == true {
				if _, _, e := s.beginWithTeam(req, who, testBoard(), load); e == nil {
					t.Fatal("unconfirmed camera")
				}
				req["camera_test_card"] = true
			}
			if tt.session == "login" {
				account, e := s.Account("example-board", true, Object{"action": "save", "username": "demo", "password": "example-password"})
				if e != nil {
					t.Fatal(e)
				}
				req["login_account_revision"] = account["revision"]
				if _, _, e := s.beginWithTeam(req, Caller{Principal: "shared-agent/test", CaseMaintainer: true}, testBoard(), load); e == nil {
					t.Fatal("login access bypassed")
				}
				setStep("other login action")
				if _, _, e := s.beginWithTeam(req, who, testBoard(), load); e == nil {
					t.Fatal("unrecognized login action")
				}
				setStep("inspect {sample}")
			}
			reg, run, e := s.beginWithTeam(req, who, testBoard(), load)
			if e != nil {
				t.Fatal(e)
			}
			cases := rows(run["cases"])
			if len(cases) != 1 || cases[0]["session"] != tt.session || cases[0]["desktop"] != tt.mode || cases[0]["id"] != "TX-8-1" {
				t.Fatalf("unexpected profile %v", cases)
			}
			for k, v := range tt.settings {
				if cases[0][k] != v {
					t.Fatalf("missing %s setting: %#v", k, cases[0][k])
				}
			}
			if e := reg.finish(); e != nil {
				t.Fatal(e)
			}
			_, receipt, e := s.beginWithTeam(req, who, testBoard(), func(int64) (Object, error) { t.Fatal("retried an existing run"); return nil, nil })
			if e != nil || receipt["state"] != "completed" {
				t.Fatalf("missing receipt: %v", e)
			}
		})
	}
}

func TestOnlyReviewedSetupComparison(t *testing.T) {
	for _, tc := range []struct {
		id, hash, want string
		inputs         []any
	}{
		{"GUI-03", "5481eb59a8a5615d2593a9a227200c49346106198c718a4a2445f439a7a7b771", "menu", []any{"click_desktop", "press_desktop_key"}},
		{"GUI-03", "6fba2eb9f7a0b4b24368d7a305958e7e0ce7f253cf67c9d91f9d2bec132a5d73", "menu", []any{"click_desktop", "press_desktop_key"}},
		{"GUI-17", "2d8da378cce28ae187438ddc19e3329fb43ea92ee9c313616dc4d854f9540b9e", "language", []any{"click_desktop", "type_desktop_text", "click_desktop"}},
		{"GUI-17", "beaae73234e208683ae86ee28090d692f9c14f79c8896741bfd1553a36a0e0be", "language", []any{"click_desktop", "type_desktop_text", "click_desktop"}},
	} {
		// teamSteps has already verified the digest. Recheck the independent
		// local environment here without installing a real catalogue.
		for _, mode := range []string{"verified", "different-digest", "different-stage", "custom", "changed", "more-inputs", "extra-step"} {
			profile := Object{"id": tc.id, "session": "setup", "desktop": "interact", "steps": "action", "assertion": "expected", "required_inputs": tc.inputs, "setup_comparison": "ignored"}
			def := Object{"visual_sha256": tc.hash, "prerequisite": "DeckLab " + tc.id + " · sample", "steps": []Object{{"command": "action", "expected": "expected"}}, "setup_comparison": "ignored"}
			steps := []Object{{}}
			stage := "team-setup"
			switch mode {
			case "different-digest":
				def["visual_sha256"] = strings.Repeat("b", 64)
			case "different-stage":
				stage = "team-login-desktop"
			case "custom":
				profile["custom"] = true
			case "changed":
				profile["steps"] = "other"
			case "more-inputs":
				profile["required_inputs"] = []any{"type_desktop_text"}
			case "extra-step":
				steps = append(steps, Object{})
			}
			e := bindTeamEnvironment(stage, def, steps, []Object{profile}, false)
			if mode == "verified" {
				if e != nil || steps[0]["setup_comparison"] != tc.want {
					t.Fatal(tc.id, mode, e)
				}
			} else if steps[0]["setup_comparison"] != nil || e == nil && mode != "different-digest" && mode != "extra-step" {
				t.Fatal(tc.id, mode, e)
			}
		}
	}
}
