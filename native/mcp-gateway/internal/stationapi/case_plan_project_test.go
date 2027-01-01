package stationapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationcases"
)

func releaseScriptFixture(t *testing.T, idx *stationcases.ReleaseIndex, labels func(stationcases.ReleaseCheck, *stationcases.ReleaseReference) []string) (*Session, map[string]Object) {
	t.Helper()
	items := map[string]Object{}
	for _, c := range idx.Checks {
		for _, ref := range []*stationcases.ReleaseReference{c.Both, c.K1, c.K3} {
			if ref == nil || ref.Target == "desktop" {
				continue
			}
			var projects []Object
			for _, code := range labels(c, ref) {
				project := Object{"code": code, "name": code}
				if code == "Debian" {
					project["board_models"] = []string{"K1-MUSE-Pi-Pro", "K3-Pico-ITX"}
				}
				projects = append(projects, project)
			}
			item := Object{"target": ref.Target, "id": ref.ID, "name": c.Title, "code": ref.Code, "personal": true, "reviewed": true, "runnable": true, "execution_mode": "script", "script_sha256": ref.SHA, "projects": projects, "projects_explicit": true}
			if len(projects) == 1 {
				item["project"] = projects[0]["code"]
			}
			item["device_code"] = "demo:1"
			if ref.Target == "pc" || item["project"] == "Debian" {
				item["required_system"] = "debian"
			}
			items[ref.ID] = item
		}
	}
	return PlanSession(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Fatal("unexpected write", r.Method)
		}
		enc := json.NewEncoder(w)
		switch r.URL.Path {
		case "/api/board-test-cases":
			enc.Encode(Object{"cases": []Object{{"id": "shell-000000000000000000000001", "revision": 3, "target": "board", "script": "true"}}})
		case "/api/team-test-cases":
			q := r.URL.Query()
			item := items[q.Get("id")]
			if q.Get("view") != "detail" || item == nil || item["code"] != q.Get("case_code") {
				http.Error(w, "stale reference", 409)
				return
			}
			enc.Encode(Object{"case": item, "mapped": true, "configured": true})
		default:
			t.Fatal(r.URL.Path)
		}
	}), true, "test"), items
}

func singleProjects(c stationcases.ReleaseCheck, ref *stationcases.ReleaseReference) []string {
	if ref.Target == "board" {
		return []string{"Debian"}
	}
	if ref == c.K1 {
		return []string{"K1"}
	}
	return []string{"K3"}
}

func TestReleaseParentChecksChildEvidence(t *testing.T) {
	const boot = "01234567-0123-4567-8901-0123456789ab"
	step := CaseStep{Kind: "titanx", CaseID: "2", CaseCode: "EXAMPLE_02", BoardSHA: strings.Repeat("a", 64), Project: "Debian", Rounds: 1,
		Temporary: &stationcases.TemporaryUpload{BootID: boot}}
	meta := Object{"chip": "K1", "device_code": "demo:1", "project": "Debian", "release_check": "SYS-09",
		"personal": true, "code": step.CaseCode, "target": "board", "script_sha256": step.BoardSHA}
	for label, change := range map[string]func(Object, Object){
		"valid":                nil,
		"wrong slot":           func(v, _ Object) { v["platform_device"] = "demo:2" },
		"missing platform ID":  func(v, _ Object) { delete(v, "platform_task_id") },
		"missing environment":  func(v, _ Object) { delete(v, "environment") },
		"project used as chip": func(_, env Object) { env["chip"] = "K3" },
		"chip used as project": func(v, _ Object) { v["project"] = "K1" },
		"previous project":     func(v, _ Object) { v["project"] = "K3" },
		"wrong system":         func(_, env Object) { env["debian"] = false },
		"unknown tool":         func(_, env Object) { delete(env, "memtester") },
		"another boot":         func(_, env Object) { env["boot_id"] = "11234567-0123-4567-8901-0123456789ab" },
		"wrong digest":         func(v, _ Object) { v["script_sha256"] = strings.Repeat("b", 64) },
	} {
		t.Run(label, func(t *testing.T) {
			env := Object{"chip": "K1", "debian": true, "memtester": true, "boot_id": boot}
			result := Object{"source": "titanx", "case_id": json.Number("2"), "case_code": step.CaseCode, "personal": true,
				"project": "Debian", "target": "board", "script_sha256": step.BoardSHA, "environment": env,
				"platform_device": "demo:1", "platform_task_id": json.Number("42"), "completed_rounds": json.Number("1")}
			if change != nil {
				change(result, env)
			}
			r := planRun{row: Object{}, review: PlanReview{Items: []Object{meta}}}
			attempt := Object{}
			err := r.caseProgress(step, attempt, Object{"kind": "team-plan", "result": result})
			if change == nil {
				if err != nil || r.uncertain || r.row["completed_rounds"] != json.Number("1") || obj(r.row, "environment")["chip"] != "K1" {
					t.Fatal(err, r.row)
				}
			} else if err == nil || !r.uncertain || attempt["outcome"] != "unknown" || r.row["completed_rounds"] != nil {
				t.Fatal("unverified round counted", err, r.row)
			}
		})
	}
}

func TestDebianProjectReleaseTemplateAndReview(t *testing.T) {
	idx := releaseFixture()
	s, items := releaseScriptFixture(t, idx, func(c stationcases.ReleaseCheck, ref *stationcases.ReleaseReference) []string {
		if c.ID == "RBT-01" || ref.Target == "board" {
			return []string{"Debian"}
		}
		return []string{"K3"}
	})
	for _, tc := range []struct{ chip, id, medium string }{{"K1", "4", "emmc"}, {"K3", "5", "ufs"}} {
		a := releaseBoardFixture(tc.chip)
		opts := Object{"id": idx.ID, "chip": tc.chip, "suite": "release"}
		reply, err := s.ReleaseTemplate(t.Context(), a, opts, idx, strings.Repeat("e", 64))
		if err != nil {
			t.Fatal(tc.chip, err)
		}
		plan, err := ParseCasePlan(reply["plan"])
		if err != nil {
			t.Fatal(err)
		}
		review, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx)
		if err != nil || len(review.Items) != 6 {
			t.Fatal(tc.chip, err)
		}
		for i, want := range []string{"Debian", "Debian", "Debian", "Debian", "K3"} {
			row := review.Items[i+1]
			if row["chip"] != tc.chip || row["project"] != want || plan.Steps[i+1].Project != want {
				t.Fatal(tc, row)
			}
		}
		if plan.Steps[4].CaseID != tc.id || review.Items[4]["required_medium"] != tc.medium {
			t.Fatal(tc, review.Items[4])
		}
		item := items[tc.id]
		projects := item["projects"]
		item["projects"] = []Object{{"code": "Debian", "board_models": []string{"K3-CoM260"}}}
		if _, err = s.ReviewPlanWithIndex(t.Context(), a, plan, idx); err == nil {
			t.Fatal("accepted a board removed from the project")
		}
		item["projects"] = projects
	}
}

func TestReleaseScriptTemplateAndReview(t *testing.T) {
	idx := releaseFixture()
	s, items := releaseScriptFixture(t, idx, singleProjects)
	for _, chip := range []string{"K1", "K3"} {
		a := releaseBoardFixture(chip)
		opts := Object{"id": idx.ID, "chip": chip, "suite": "release"}
		reply, err := s.ReleaseTemplate(t.Context(), a, opts, idx, strings.Repeat("e", 64))
		if err != nil || reply["chip"] != chip {
			t.Fatal(chip, err)
		}
		plan, err := ParseCasePlan(reply["plan"])
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(plan)
		review, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx)
		if err != nil {
			t.Fatal(chip, err)
		}
		after, _ := json.Marshal(plan)
		if string(after) != string(raw) || strings.Contains(string(raw), "release_check") || len(plan.Steps) != 6 {
			t.Fatal("template changed")
		}
		ids := []string{"1", "2", "3", map[string]string{"K1": "4", "K3": "5"}[chip], "6"}
		for i, id := range ids {
			step := plan.Steps[i+1]
			item := items[id]
			want := CaseStep{Kind: "titanx", CaseID: id, CaseCode: str(item, "code"), Project: str(item, "project")}
			if i < 3 {
				want.BoardSHA, want.Rounds = str(item, "script_sha256"), 1
			} else {
				want.ScriptSHA, want.Rounds = str(item, "script_sha256"), 500
			}
			meta := review.Items[i+1]
			if !reflect.DeepEqual(step, want) || meta["chip"] != chip || meta["project"] != want.Project || meta["required_system"] != "debian" || meta["release_check"] != idx.Checks[i].ID {
				t.Fatal(step, want, meta)
			}
		}
		if review.Items[4]["required_medium"] != map[string]string{"K1": "emmc", "K3": "ufs"}[chip] {
			t.Fatal("missing medium")
		}
		// A K1 plan may never substitute the K3 UFS reboot or vice versa.
		other := map[string]string{"K1": "K3", "K3": "K1"}[chip]
		if _, err := s.ReleaseTemplate(t.Context(), releaseBoardFixture(other), opts, idx, strings.Repeat("e", 64)); err == nil {
			t.Fatal("wrong board")
		}
		if _, err := s.ReviewPlanWithIndex(t.Context(), releaseBoardFixture(other), plan, idx); err == nil {
			t.Fatal("wrong chip on review")
		}
		if chip != "K1" {
			continue
		}
		for _, change := range []func(*Attachment){
			func(a *Attachment) { a.Connection = "other" }, func(a *Attachment) { a.registryDegraded = true },
			func(a *Attachment) { a.Row["alive"] = false }, func(a *Attachment) { a.Row["management_mode"] = "port" },
			func(a *Attachment) { obj(a.Row, "info")["serial"] = "different" }, func(a *Attachment) { obj(a.Row, "info")["model"] = "SpacemiT K1 other board" },
			func(a *Attachment) { delete(a.Row, "info") },
		} {
			b := releaseBoardFixture(chip)
			change(&b)
			if _, err := s.ReleaseTemplate(t.Context(), b, opts, idx, strings.Repeat("e", 64)); err == nil {
				t.Fatal("accepted unverified template board")
			}
			if _, err := s.ReviewPlanWithIndex(t.Context(), b, plan, idx); err == nil {
				t.Fatal("accepted unverified execution board")
			}
		}
		if _, err := s.ReviewPlan(t.Context(), a, plan); err == nil {
			t.Fatal("missing index allowed cross-project execution")
		}
		noCheck := plan
		noCheck.Steps = noCheck.Steps[1:]
		if _, err := s.ReviewPlanWithIndex(t.Context(), a, noCheck, idx); err == nil {
			t.Fatal("unrestricted plan received exception")
		}
		delete(items["1"], "personal")
		if _, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx); err == nil {
			t.Fatal("missing personal mapping allowed borrowing")
		}
		items["1"]["personal"] = true
		items["2"]["device_code"] = "demo:2"
		if _, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx); err == nil {
			t.Fatal("mixed device mapping")
		}
		for _, item := range items {
			item["device_code"] = "demo:2"
		}
		changed, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx)
		if err != nil || review.Fingerprint(plan, a) == changed.Fingerprint(plan, a) {
			t.Fatal("review did not bind platform device", err)
		}
		for _, item := range items {
			item["device_code"] = "demo:1"
		}
		for _, key := range []string{"1", "2", "3", "6"} {
			original := items[key]["projects"]
			items[key]["projects"] = []Object{{"code": "K3"}, {"code": "K1"}}
			if _, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx); err == nil {
				t.Fatal("accepted changed project", key)
			}
			items[key]["projects"] = original
			items[key]["projects_explicit"] = false
			if _, err := s.ReleaseTemplate(t.Context(), a, opts, idx, strings.Repeat("e", 64)); err == nil {
				t.Fatal("unbound project", key)
			}
			items[key]["projects_explicit"] = true
		}
		// Change both the submitted and current digest; the pin still wins.
		original := items["1"]["script_sha256"]
		plan.Steps[1].BoardSHA = fmt.Sprintf("%064x", 99)
		items["1"]["script_sha256"] = plan.Steps[1].BoardSHA
		if _, err := s.ReviewPlanWithIndex(t.Context(), a, plan, idx); err == nil {
			t.Fatal("lost catalogue pin")
		}
		items["1"]["script_sha256"] = original
	}
}
