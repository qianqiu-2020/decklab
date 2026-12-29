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

// Use synthetic definitions. Neither catalogue metadata nor a local
// "both" reference can widen an installed approval.
func TestK1GroupAdmission(t *testing.T) {
	for _, original := range loginGroups {
		t.Run(original.suite, func(t *testing.T) {
			g := original
			rows, local := []any{}, []any{}
			if g.suite != "login" {
				local = append(local, object{"id": signIn, "login_action": "sign-in"})
			}
			var first PlanStep
			var detail object
			for i, id := range g.order {
				if id == PinyinCheck {
					continue
				}
				_, _, step, item, _ := setupFixture(t)
				step.Stage = "team-login-desktop"
				if g.suite == "login" {
					step.Stage = "team-login"
				}
				key := fmt.Sprint(i + 1)
				step.CaseID = "TX-" + key
				item["id"] = json.Number(key)
				pre := "DeckLab " + id + " · " + g.suite
				item["prerequisite"] = pre
				steps := item["steps"].([]object)
				step.VisualSHA = VisualDigest(step.CaseCode, str(item["name"]), pre, steps)
				item["visual_sha256"] = step.VisualSHA
				rows = append(rows, object{"id": id, "mode": g.suite, "both": object{"id": key, "code": step.CaseCode, "target": "desktop", "sha256": step.VisualSHA}})
				local = append(local, object{"id": id, "session": g.suite, "login_action": K1LoginRule(id).Action, "steps": steps[0]["command"], "assertion": steps[0]["expected"]})
				if i == 0 {
					first, detail = step, item
				}
			}
			doc := object{"release_plan": object{"checks": rows}, "gui_checks": local, "media_test_user": "demo"}
			parts := []any{rows, local}
			if g.suite == "desktop" {
				parts = append(parts, "demo")
			}
			raw, _ := json.Marshal(parts)
			g.approval = fmt.Sprintf("%x", sha256.Sum256(raw))
			index := func() *ReleaseIndex { return &ReleaseIndex{login: approvedLogin(doc, []loginGroup{g})} }
			idx := index()
			if !idx.K1Selection(g.suite, g.order) || (*ReleaseIndex)(nil).HasK1Group(g.suite) || idx.HasK1Group("setup") ||
				idx.K1Selection(g.suite, g.order[1:]) || idx.K1Selection(g.suite, append(slices.Clone(g.order), g.order[0])) || idx.K1Selection("other", g.order) {
				t.Fatal("incorrect suite selection")
			}
			if len(g.order) > 1 {
				reversed := slices.Clone(g.order)
				slices.Reverse(reversed)
				if idx.K1Selection(g.suite, reversed) {
					t.Fatal("order changed")
				}
				id, err := idx.K1VisualMember(first, detail)
				if err != nil || id != g.order[0] {
					t.Fatal(id, err)
				}
				for k, v := range (object{"review_status": 1, "project": "K1", "projects": []object{{"code": "K3"}, {"code": "K1"}}, "projects_explicit": false,
					"desktop_usb_available": false, "required_desktop": "other", "name": "replaced", "personal": false, "device_state": "busy"}) {
					item := maps.Clone(detail)
					item[k] = v
					if _, err := idx.K1VisualMember(first, item); err == nil {
						t.Error("accepted", k)
					}
				}
				first.DesktopTransport = ""
				if _, err := idx.K1VisualMember(first, detail); err == nil {
					t.Fatal("unbound transport")
				}
			}
			local[0].(object)["custom"] = true
			if index().HasK1Group(g.suite) {
				t.Fatal("accepted changed local profile")
			}
		})
	}
}

func TestK1LoginSequence(t *testing.T) {
	for _, g := range loginGroups {
		for i, id := range g.order {
			r := K1LoginRule(id)
			if r.Offset != i || r.Suite != g.suite || (i == 0) != (r.Previous == "") || i > 0 && r.Previous != g.order[i-1] {
				t.Fatal(r)
			}
			b := &LoginBinding{Key: "sample", Serial: "sample", Device: "demo:3", Connection: "current", Profile: id}
			q := LoginSequence{Plan: strings.Repeat("a", 24), Step: i + 2, Handoff: r.Handoff, Release: b}
			if i > 0 {
				q.Previous = strings.Repeat("b", 32)
				b.Boot = "00000000-0000-0000-0000-000000000001"
			}
			ctx := WithLoginSequence(t.Context(), q)
			if v, ok := PlanLogin(ctx); !ok || !v.ValidRelease() {
				t.Fatalf("%s missing binding", id)
			}
			q.Step++
			if !q.ValidRelease() {
				t.Fatal("missing candidate gate")
			}
			q.Step++
			if q.ValidRelease() {
				t.Fatal("unrelated extra step")
			}
			q.Step -= 2
			q.Handoff = "invalid"
			if q.ValidRelease() {
				t.Fatal("handoff not checked")
			}
			q.Handoff = r.Handoff
			q.Previous = "unverified"
			if q.ValidRelease() {
				t.Fatal("invalid prior run")
			}
		}
	}
}

func TestK1VerifiedDesktopReceipt(t *testing.T) {
	for _, id := range []string{"GUI-27", "GUI-28", "GUI-05", "GUI-21"} {
		rule := K1LoginRule(id)
		stage := (LoginBinding{Profile: id}).Stage()
		ref := "TX-1"
		command := []object{{"command": "observe", "expected": "visible"}}
		pre := "DeckLab " + id + " · " + rule.Suite
		sum := VisualDigest("EXAMPLE", "Demo", pre, command)
		def := object{"id": 1, "code": "EXAMPLE", "name": "Demo", "prerequisite": pre, "steps": command, "visual_sha256": sum}
		route := object{"boot_id": "boot", "provider": "rdp", "transport": "usb"}
		login := object{"executor": "GNOME", "desktop_cleanup_confirmed": true, "boot_id": "boot", "desktop_handoff": object{"session": "desktop", "boot_id": "boot"}}
		if rule.Action == "reject-password" {
			delete(login, "desktop_handoff")
		}
		env := object{"observed": object{"chip": "K1", "debian": true, "gnome": true}}
		run := object{"stage": stage, "chip": "K1", "project": "K3", "desktop_transport": "usb", "desktop_connection": route, "case_id": ref, "release_check": id, "team_case": def, "visual_sha256": sum, "environment": env, "login": login}
		run["board"] = object{"serial": "sample"}
		run["lease"] = object{"id": "claim", "generation": int64(3)}
		run["released_lease"] = object{"id": "claim", "generation": json.Number("3"), "serial": "sample"}
		sign := object{"id": ref + "-1", "session": "login", "login_action": rule.Action}
		cases := []object{sign}
		if rule.Suite != "login" {
			sign["id"] = signIn
			c := object{"id": ref + "-1", "session": "desktop"}
			cases = append(cases, c)
			if name := requiredMedia(id); name != "" {
				c["fixture"] = name
				run["media"] = object{"boot_id": "boot", "session": "desktop", "state": "prepared", "music_indexed": true, "expected_sha256": object{name: sum}, "observed_sha256": object{name: sum}}
			}
		}
		var results []object
		for i, c := range cases {
			results = append(results, object{"id": c["id"], "verdict": "PASS", "turn_id": fmt.Sprint(i), "screenshot": object{"id": "sample"}, "desktop_connection": maps.Clone(route)})
		}
		run["cases"], run["results"] = cases, results
		ok := func() bool { return VerifiedLoginResults(run, ref, id, "boot") }
		if !ok() {
			t.Fatal("valid receipt", id)
		}
		reject := func(row object, key string, v any) {
			orig := row[key]
			row[key] = v
			if ok() {
				t.Errorf("%s accepted %s=%v", id, key, v)
			}
			row[key] = orig
		}
		reject(run, "environment", nil)
		reject(run, "released_lease", nil)
		for k, v := range (object{"id": "changed", "generation": 3.4, "serial": "other"}) {
			reject(run["released_lease"].(object), k, v)
		}
		if rule.Action != "reject-password" {
			reject(login, "desktop_handoff", nil)
			reject(login["desktop_handoff"].(object), "session", "")
			reject(login["desktop_handoff"].(object), "boot_id", "other")
		} else {
			reject(login, "desktop_handoff", object{"session": "unexpected"})
		}
		reject(run, "chip", "K3")
		reject(run, "project", "K1")
		reject(login, "boot_id", "changed")
		reject(login, "desktop_cleanup_confirmed", nil)
		reject(def, "name", "changed")
		reject(sign, "login_action", "other")
		for _, result := range results {
			reject(result, "input_unconfirmed", true)
			reject(result, "verdict", "FAIL")
			reject(result, "screenshot", nil)
			reject(result["desktop_connection"].(object), "transport", "network")
		}
		if id == "GUI-21" {
			reject(cases[1], "fixture", nil)
			reject(run, "media", nil)
			reject(run["media"].(object), "music_indexed", false)
			reject(run["media"].(object), "observed_sha256", object{})
		}
	}
}

func TestPinyinReceiptRequiresEveryBusinessStep(t *testing.T) {
	for _, id := range []string{PinyinCheck, "TX-" + debianPinyin.ID} {
		t.Run(id, func(t *testing.T) { checkPinyinReceipts(t, id) })
	}
}

func checkPinyinReceipts(t *testing.T, caseID string) {
	for _, login := range []bool{false, true} {
		var cases, results []object
		d := object{"stage": "team-desktop", "case_id": caseID}
		if login {
			d["stage"] = "team-login-desktop"
			cases = append(cases, object{"session": "login", "login_action": "sign-in", "id": signIn})
			results = append(results, object{"id": signIn, "verdict": "PASS"})
		}
		for i := 1; i <= 10; i++ {
			id := fmt.Sprintf("%s-%d", caseID, i)
			cases = append(cases, object{"id": id, "session": "desktop"})
			results = append(results, object{"id": id, "verdict": "PASS", "pinyin_input_confirmed": true})
		}
		d["cases"], d["results"] = cases, results
		if !PinyinReceipts(d) {
			t.Fatal("full receipt rejected")
		}
		for _, wrong := range []string{"", PinyinCheck, "TX-" + debianPinyin.ID, "TX-1"} {
			d["case_id"] = wrong
			if wrong != caseID && PinyinReceipts(d) {
				t.Fatal("accepted results for another case", wrong)
			}
		}
		d["case_id"] = caseID
		for i, row := range results {
			if login && i == 0 {
				row["verdict"] = "FAIL"
				if PinyinReceipts(d) {
					t.Fatal("failed sign-in")
				}
				row["verdict"] = "PASS"
				continue
			}
			for _, bad := range []any{nil, false, 1, "true"} {
				row["pinyin_input_confirmed"] = bad
				if PinyinReceipts(d) {
					t.Fatal("accepted missing step proof", i)
				}
			}
			row["pinyin_input_confirmed"] = true
			row["input_unconfirmed"] = true
			if PinyinReceipts(d) {
				t.Fatal("accepted uncertain input", i)
			}
			delete(row, "input_unconfirmed")
		}
		results[3], results[4] = results[4], results[3]
		if PinyinReceipts(d) {
			t.Fatal("accepted reordered steps")
		}
	}
}

func TestPinyinReferenceProjectMigration(t *testing.T) {
	for _, current := range []ReleaseReference{pinyinReference, debianPinyin} {
		for _, code := range []ReleaseReference{pinyinReference, debianPinyin} {
			for _, digest := range []ReleaseReference{pinyinReference, debianPinyin} {
				want := current.ID == code.ID && current.ID == digest.ID
				if IsPinyin("TX-"+current.ID, code.Code, digest.SHA) != want {
					t.Fatalf("unexpected match for ID %s, code %s, digest of %s", current.ID, code.Code, digest.ID)
				}
			}
		}
	}
}
