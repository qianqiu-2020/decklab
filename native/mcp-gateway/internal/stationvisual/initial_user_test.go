//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"maps"
	"strings"
	"testing"
)

const setupBoot = "01234567-1234-4567-89ab-0123456789ab"

func setupTestRequest(t *testing.T, s *Service, f *simulation) Object {
	t.Helper()
	board := testBoard()
	acc := TestAccount(str(board, "serial"))
	f.secret = TestUser
	cat, err := s.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	return Object{"run_id": uid(), "stage": "initial-user", "connection_id": board["connection_id"], "revision": cat["revision"], "login_account_revision": acc["revision"], "desktop_transport": "usb", "boot_id": setupBoot}
}

// Exercise the production registration, lease, persistence and lookup.
// Only the collector at the other end of the private API is simulated.
func setupTestRun(t *testing.T, fail string) (*Service, Object, Object) {
	t.Helper()
	s, f := fixture(t), simulate(t)
	req := setupTestRequest(t, s, f)
	return s, req, runInitialFixture(t, s, f, req, fail)
}

func runInitialFixture(t *testing.T, s *Service, f *simulation, req Object, fail string) Object {
	t.Helper()
	id, rev := str(req, "run_id"), str(req, "login_account_revision")
	submits, observes := 0, 0
	bind := func(ctx context.Context) (*Backend, error) {
		b, _ := f.bind(ctx)
		b.Request = func(ctx context.Context, path string, d Object, post bool) (Object, error) {
			if path == initialUserPath {
				phase := str(d, "phase")
				if !post || !maps.Equal(obj(d, "execution_lease"), f.proof) || d["sid"] != f.session || d["run_id"] != id || d["boot_id"] != setupBoot ||
					(phase == "prepare") != has(d, "username") || (phase == "submit") != has(d, "secret") {
					t.Error("wrong run or phase")
					return nil, problem(409, "wrong request")
				}
				out := Object{"run_id": id, "boot_id": setupBoot, "phase": phase, "status": "ready"}
				switch phase {
				case "prepare":
					if d["username"] != TestUser {
						t.Error("wrong identity")
					}
					if fail == "wallpaper" {
						out["status"] = "stopped"
					}
					return out, nil
				case "submit":
					submits++
					current, err := s.Status(id, "web", "")
					if err != nil || obj(current, "initial_user")["submission_started"] != true || d["secret"] != f.secret || submits != 1 {
						t.Error("missing durable submit boundary")
					}
					if fail == "unknown" || fail == "saved" {
						return nil, problem(503, "no receipt")
					}
					out["status"] = "created"
				case "finish":
					if fail == "unfinished" {
						return nil, problem(503, "no receipt")
					}
					out["status"] = "finished"
				case "observe":
					observes++
					if fail == "unknown" {
						return nil, problem(503, "no observation")
					}
					out["status"], out["operation_idle"] = "observed", true
				default:
					t.Error("unknown operation")
				}
				out["uid"], out["account_confirmed"], out["administrator_confirmed"] = "1001", true, fail != "ordinary"
				out["wizard_closed"], out["session_state"] = false, "unknown"
				if phase == "finish" {
					out["wizard_closed"], out["session_state"] = true, "empty"
					if fail == "busy" {
						out["session_state"] = "active"
					}
					if fail == "other" {
						out["uid"] = "1002"
					}
				}
				return out, nil
			}
			res, err := f.request(ctx, path, d, post)
			if path == "/api/desktop/reserved-open" {
				if d["initial_setup"] != true || d["auto_usb"] != true || d["initial_run_id"] != id {
					t.Error("missing private gate")
				}
				m := obj(res, "session")
				m["login_stage"], m["connection_id"], m["provider"], m["transport"], m["auto_usb"], m["boot_id"] = "initial", "current", "rdp", "usb", true, setupBoot
				if fail == "replaced" {
					m["boot_id"] = "99999999-1234-4567-89ab-0123456789ab"
				}
			}
			if path == "/api/input-release" && fail == "wrong-release" {
				obj(res, "released_lease")["serial"] = "other-board"
			}
			return res, err
		}
		return b, nil
	}
	first, err := s.Start(req, "web", testBoard(), false, bind, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := completion(t, s, id)
	reread, err := s.Start(req, "web", testBoard(), false, bind, nil)
	if err != nil || reread["state"] != got["state"] || f.opens != 1 || f.inputs != 0 || f.frames != 0 {
		t.Fatal("idempotent lookup or private route failed", err)
	}
	for _, r := range []Object{first, got, reread} {
		public, _ := json.Marshal(r)
		for _, private := range []string{f.secret, rev, "initial_uid", "account_binding", str(f.proof, "token")} {
			if strings.Contains(string(public), private) {
				t.Fatal("private value in run")
			}
		}
	}
	boot, err := s.InitialUserBoot(testBoard(), id, rev)
	if fail == "" {
		if err != nil || boot != setupBoot || got["state"] != "completed" || !f.closed || !f.released || !f.revoked {
			t.Fatal("missing confirmation", got["error"], err)
		}
	} else if err == nil || got["state"] != "failed" {
		t.Fatal("incomplete run was usable", fail)
	}
	if (submits == 1) != (fail != "wallpaper" && fail != "replaced") || (observes == 1) != (fail == "unknown" || fail == "unfinished" || fail == "saved") {
		t.Fatal("wrong calls", submits, observes, got["error"])
	}
	return got
}
func TestInitialUserRun(t *testing.T) {
	for _, fail := range []string{"", "wallpaper", "replaced", "unknown", "saved", "unfinished", "busy", "other", "ordinary", "wrong-release"} {
		t.Run("case-"+fail, func(t *testing.T) {
			s, req, got := setupTestRun(t, fail)
			entry := obj(got, "initial_user")
			if entry["login_ready"] != (fail == "") || fail == "unknown" && (entry["state"] != "unconfirmed" || got["lease_released"] != false) ||
				(fail == "saved" || fail == "unfinished") && (entry["state"] != "created" || entry["wizard_closed"] != false) {
				t.Fatal("incorrect recovery", entry)
			}
			board := testBoard()
			board["connection_id"] = "different"
			if _, e := s.InitialUserBoot(board, str(req, "run_id"), str(req, "login_account_revision")); e == nil {
				t.Fatal("other connection")
			}
			if _, e := s.InitialUserBoot(testBoard(), str(req, "run_id"), digest([]byte("different"))); e == nil {
				t.Fatal("changed account")
			}
		})
	}
}
func TestInitialUserAuthority(t *testing.T) {
	s, f := fixture(t), simulate(t)
	req := setupTestRequest(t, s, f)
	// A stored account must never be copied to a new installation.
	saved, err := s.Account(str(testBoard(), "serial"), true, Object{"action": "save", "username": "demo", "password": uid(), "allow_mcp": true})
	if err != nil {
		t.Fatal(err)
	}
	other := maps.Clone(req)
	other["login_account_revision"] = saved["revision"]
	_, _, err = s.beginWithTeam(other, Caller{Principal: f.actor, CaseMaintainer: true}, testBoard(), nil)
	wantStatus(t, err, 409)
	for _, c := range []Caller{{Principal: f.actor}, {Principal: f.actor, CaseMaintainer: true, FromAgent: true}, {CaseMaintainer: true}} {
		_, _, err := s.beginWithTeam(req, c, testBoard(), nil)
		wantStatus(t, err, 403)
	}
	for k, v := range (Object{"initial_maintainer": true, "case_id": "CHECK", "username": "demo", "secret": "ignored", "initial_user": Object{}, "boot_id": "other", "execution_lease": f.proof, "connection_id": "another", "desktop_transport": "network", "login_account_revision": digest([]byte("old"))}) {
		wrong := maps.Clone(req)
		wrong[k] = v
		if _, _, err := s.beginWithTeam(wrong, Caller{Principal: "web"}, testBoard(), nil); err == nil {
			t.Fatal("accepted", k)
		}
	}
}

func TestInitialUserReopen(t *testing.T) {
	for _, sample := range []string{"", "unknown", "saved", "ordinary", "busy", "wrong-release", "wallpaper"} {
		t.Run("after-"+sample, func(t *testing.T) {
			s, req, run := setupTestRun(t, sample)
			var restarted Service
			restarted.Init(s.base, s.root, false)
			serial := str(testBoard(), "serial")
			id, err := restarted.InitialRun(serial, setupBoot)
			if err != nil {
				t.Fatal(err)
			}
			if sample == "wallpaper" {
				if id != "" || obj(run, "initial_user")["submission_started"] != false {
					t.Fatal("no submission after a clean preflight failure")
				}
				return
			}
			if id != req["run_id"] {
				t.Fatal("lost run reference")
			}
			if other, e := restarted.InitialRun(serial, "12345678-1234-4567-89ab-0123456789ab"); e != nil || other != "" {
				t.Fatal("another boot inherited a run")
			}
			if other, e := restarted.InitialRun("other", setupBoot); e != nil || other != "" {
				t.Fatal("another board inherited a run")
			}
			if _, e := restarted.Status(id, "web", serial); e != nil {
				t.Fatal(e)
			}
			for _, connection := range []string{"current", "replacement"} {
				copy := maps.Clone(req)
				board := testBoard()
				copy["run_id"] = uid()
				copy["connection_id"], board["connection_id"] = connection, connection
				if r, _, e := restarted.begin(copy, "web", board, false); e == nil || r != nil {
					t.Fatal("a second request was admitted", connection)
				}
			}
		})
	}
}
func TestInitialUserConcurrentAdmission(t *testing.T) {
	s, f := fixture(t), simulate(t)
	req := setupTestRequest(t, s, f)
	done := make(chan bool, 2)
	for range 2 {
		go func() {
			payload := maps.Clone(req)
			payload["run_id"] = uid()
			r, _, e := s.begin(payload, "web", testBoard(), false)
			done <- r != nil && e == nil
		}()
	}
	if (<-done) == (<-done) {
		t.Fatal("expected exactly one accepted request")
	}
	var afterRestart Service
	afterRestart.Init(s.base, s.root, false)
	if r, _, e := afterRestart.begin(req, "web", testBoard(), false); e == nil || r != nil {
		t.Fatal("interrupted run treated as new")
	}
}
