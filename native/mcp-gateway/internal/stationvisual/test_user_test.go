//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

func TestFirstUserSharesParentBoardSlot(t *testing.T) {
	s := fixture(t, Object{"id": "GUI-25", "title": "Login", "steps": "Sign in", "assertion": "Desktop", "session": "login", "desktop": "interact", "login_action": "sign-in"})
	first := testBoard()
	setup := setupTestRequest(t, s, simulate(t))
	login := func(b Object) (string, error) {
		id := uid()
		r, _, err := s.begin(Object{"run_id": id, "stage": "login", "connection_id": b["connection_id"], "revision": setup["revision"]}, "web", b, false)
		if err == nil {
			t.Cleanup(func() { _ = r.finish() })
		}
		return id, err
	}
	parent, err := login(first)
	if err != nil {
		t.Fatal(err)
	}
	child, _, err := s.beginWithTeam(setup, Caller{Principal: "web", parent: parent}, first, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer child.finish()
	if _, err := login(first); err == nil {
		t.Fatal("second login admitted during setup")
	}
	if _, err := login(Object{"key": "b", "serial": "board-two", "connection_id": "second"}); err != nil {
		t.Fatal("single board exhausted the test slots", err)
	}
	if _, err := login(Object{"key": "c", "serial": "board-three", "connection_id": "third"}); err == nil {
		t.Fatal("third concurrent board admitted")
	}
}

func TestFreshImageLogin(t *testing.T) {
	for _, name := range []string{"fresh", "installed", "unsupported", "missing-result", "wrong-release", "changed-boot", "changed-connection", "bad-probe", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			signin := Object{"id": "GUI-25", "title": "Login", "steps": "Sign in", "assertion": "Desktop", "session": "login", "desktop": "interact", "login_action": "sign-in"}
			desktop := Object{"id": "UI", "title": "桌面", "steps": "查看桌面", "assertion": "桌面可见", "session": "desktop", "desktop": "observe"}
			camera := maps.Clone(desktop)
			camera["id"], camera["camera_test_card"] = "CAMERA", true
			s := fixture(t, signin, camera, desktop)
			// An older installed catalogue names a different media account.
			// The signed-in test user's own indexed file must be used.
			const sample = "release-tone.ogg"
			const folder = "/home/" + TestUser + "/Music/DeckLabReleaseSelftest"
			data := []byte("fixture")
			if name == "fresh" {
				media := maps.Clone(desktop)
				media["id"], media["fixture"], media["steps"] = "MUSIC", sample, "检查 {sample}"
				doc := Object{"gui_checks": []Object{signin, camera, desktop, media}, "media_test_user": "former"}
				if err := saveJSON(filepath.Join(s.base, "visual-cases.json"), doc); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(s.mediaRoot(), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(s.mediaRoot(), sample), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			b := &testDesktop{simulation: simulate(t), fault: "initial-test", action: 'L'}
			b.secret = TestUser
			board := testBoard()
			serial := str(board, "serial")
			req := setupTestRequest(t, s, b.simulation)
			req["stage"] = "login"
			delete(req, "login_account_revision")
			delete(req, "desktop_transport")
			delete(req, "boot_id")
			caller := Caller{Principal: b.actor, CaseMaintainer: true}
			claims, submits, opens := 0, 0, 0
			first := ""
			boot := setupBoot
			empty := "true"
			if name == "installed" {
				empty = "false"
			}
			bind := func(ctx context.Context) (*Backend, error) {
				backend, _ := b.bind(ctx)
				backend.Request = func(ctx context.Context, path string, d Object, post bool) (Object, error) {
					if path == "/api/input-claim" {
						claims++
						b.released = false
						b.proof = Object{"id": uid(), "generation": claims, "token": uid()}
					}
					if path == "/api/desktop/reserved-open" {
						b.closed = false
					}
					if cmd := str(d, "command"); path == "/api/task-start" && (strings.Contains(cmd, mediaProbe) || strings.Contains(cmd, "xdg-user-dir")) {
						if !strings.Contains(cmd, "user="+TestUser+";") || b.desktop != "no" {
							t.Error("media checked outside the newly created user's desktop")
						}
						stdout := fmt.Sprintf("%s\ng%d\n", boot, b.generation+2)
						if strings.Contains(cmd, "xdg-user-dir") {
							stdout = folder + "\n" + sample + " " + digest(data) + "\nindexed\n"
						}
						out, err := b.simulation.request(ctx, path, d, post)
						obj(obj(obj(out, "task"), "result"), "adb_receipt")["stdout"] = stdout
						return out, err
					}
					if path == "/api/task-start" && d["command"] == releaseIdentity {
						out, err := b.simulation.request(ctx, path, d, post)
						obj(obj(obj(out, "task"), "result"), "adb_receipt")["stdout"] = digest([]byte("packages")) + "  -\n6.1\n" + boot + "\n"
						return out, err
					}
					if path == "/api/task-start" && d["command"] == testImageState {
						out, err := b.simulation.request(ctx, path, d, post)
						if name == "bad-probe" {
							empty = "unknown"
						}
						state := boot + "\nb " + empty + "\n"
						if name == "unsupported" {
							state = "unsupported-desktop\n"
						}
						obj(obj(obj(out, "task"), "result"), "adb_receipt")["stdout"] = state
						return out, err
					}
					if path == "/api/desktop/reserved-open" && d["initial_setup"] == true {
						first = str(d, "initial_run_id")
						if first == "" || first == req["run_id"] || d["auto_usb"] != true {
							t.Error("setup missing private run")
						}
						opens++
						out, err := b.request(ctx, path, d, post)
						obj(out, "session")["login_stage"] = "initial"
						return out, err
					}
					if path == initialUserPath {
						if d["run_id"] != first || d["boot_id"] != boot || d["sid"] != b.session || !maps.Equal(b.proof, obj(d, "execution_lease")) {
							t.Error("identity changed")
						}
						out := Object{"run_id": first, "phase": d["phase"], "boot_id": boot, "operation_idle": true}
						switch d["phase"] {
						case "prepare":
							if d["username"] != TestUser || has(d, "secret") {
								t.Error("unexpected setup identity")
							}
							out["status"] = "ready"
							return out, nil
						case "submit":
							submits++
							if d["secret"] != TestUser || empty != "true" {
								t.Error("unexpected or duplicate submission")
							}
							if name == "missing-result" {
								return nil, problem(503, "lost reply")
							}
							empty = "false"
							out["status"], out["wizard_closed"], out["session_state"] = "created", false, "unknown"
						case "finish":
							out["status"], out["wizard_closed"], out["session_state"] = "finished", true, "empty"
						case "observe":
							return nil, problem(503, "lost observation")
						default:
							t.Error("unexpected operation")
						}
						out["uid"], out["account_confirmed"], out["administrator_confirmed"] = "1001", true, true
						return out, nil
					}
					if path == "/api/input-release" && name == "wrong-release" {
						out, err := b.request(ctx, path, d, post)
						obj(out, "released_lease")["generation"] = claims + 1
						return out, err
					}
					if name == "cancelled" && claims == 2 {
						return nil, problem(403, "revoked")
					}
					return b.request(ctx, path, d, post)
				}
				return backend, nil
			}
			run := func() Object {
				if _, e := s.StartWithTeam(req, caller, board, bind, nil, nil); e != nil {
					t.Fatal(e)
				}
				return completion(t, s, str(req, "run_id"))
			}
			r := run()
			if name == "installed" || name == "bad-probe" || name == "unsupported" {
				if r["state"] != "failed" || opens != 0 || submits != 0 || b.opens != 0 || b.secrets != 0 || !b.released {
					t.Fatal("existing / unknown state used for login", r["error"])
				}
				return
			}
			if submits != 1 || first == "" || obj(r, "test_setup")["run_id"] != first {
				t.Fatal("not exactly one recoverable setup", r["error"])
			}
			if r2 := run(); r["state"] != r2["state"] || opens != 1 || submits != 1 {
				t.Fatal("retry submitted a second time")
			}
			if name == "missing-result" || name == "wrong-release" || name == "cancelled" {
				if r["state"] != "failed" || b.secrets != 0 {
					t.Fatal("uncertain receipt used for login")
				}
			} else if r["state"] != "completed" || !stationcases.VerifiedInitialExit(obj(r, "initial_user_desktop_exit")) || b.secrets != 1 || claims != 2 {
				t.Fatal("fresh image login failed", r["error"], b.secrets, claims)
			}
			reopened := new(Service)
			reopened.Init(s.base, s.root, false)
			s = reopened
			prior, err := s.InitialRun(serial, boot)
			if err != nil || prior != first {
				t.Fatal("no durable original", err)
			}
			created, err := s.Status(prior, b.actor, serial)
			if err != nil || created["stage"] != "initial-user" || created["principal"] != nil {
				t.Fatal("unreadable setup", err)
			}
			if name == "fresh" {
				if r["lease_released"] != true || obj(created, "lease")["id"] == obj(r, "lease")["id"] || obj(created, "initial_user")["login_ready"] != true {
					t.Fatal("leases not independent")
				}
				history, err := s.History(serial, "")
				if err != nil || !slices.ContainsFunc(rows(history["runs"]), func(item Object) bool {
					return item["run_id"] == r["run_id"] && maps.Equal(obj(item, "test_setup"), Object{"run_id": first})
				}) {
					t.Fatal("missing first-user link on reopen", err)
				}
			}
			if name == "cancelled" {
				return
			}
			before := b.secrets
			switch name {
			case "changed-boot":
				boot = "01234567-1234-4567-89ab-0123456789ac"
			case "changed-connection":
				board["connection_id"] = "other"
				req["connection_id"] = "other"
			}
			req["run_id"] = uid()
			next := run()
			if submits != 1 || opens != 1 {
				t.Fatal("duplicate setup after restart")
			}
			if name == "fresh" {
				if next["state"] != "completed" || b.secrets != before+1 || obj(next, "test_setup")["run_id"] != first {
					t.Fatal("reuse failed", next["error"])
				}
				t.Run("post-setup", func(t *testing.T) {
					req["run_id"], req["stage"] = uid(), "post-setup"
					load := func(context.Context) (*Model, error) {
						return &Model{Name: "test", Run: func(ctx context.Context, msg, assertion string, d *stationagent.DesktopTurn, c *stationagent.Chats, turn string) (Object, error) {
							if d.Mode != "observe" || d.SessionID != b.session || d.SessionID == "" || b.closed || b.released {
								t.Error("observation lost the login desktop")
							}
							if msg != desktop["steps"] && msg != "检查 "+folder+"/"+sample {
								t.Error("expected media in the logged-in test user's directory")
							}
							_, err := d.Capture(ctx)
							return Object{"verdict": "PASS", "answer": "已看到桌面"}, err
						}}, nil
					}
					if _, e := s.StartWithTeam(req, caller, board, bind, load, nil); e != nil {
						t.Fatal(e)
					}
					group := completion(t, s, str(req, "run_id"))
					release := obj(group, "release_identity")
					if find(group["results"], "MUSIC")["verdict"] != "PASS" {
						t.Fatal("missing test user's indexed file", group["error"], find(group["results"], "MUSIC")["answer"])
					}
					if group["state"] != "completed" || find(group["results"], "CAMERA")["verdict"] != "INCONCLUSIVE" ||
						find(group["results"], "UI")["verdict"] != "PASS" || obj(group, "test_setup")["run_id"] != first || submits != 1 ||
						obj(release, "after")["boot_id"] != boot || !maps.Equal(obj(release, "before"), obj(release, "after")) ||
						!stationcases.VerifiedInitialExit(obj(group, "initial_user_desktop_exit")) {
						t.Fatal("an optional camera must not prevent desktop checks, version readback or logout", group["error"], len(rows(group["results"])))
					}
				})
			} else if next["state"] != "failed" || b.secrets != before {
				t.Fatal("stale or failed run reused", next["error"])
			}
		})
	}
}
