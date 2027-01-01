//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationcases"
)

type execution struct {
	*registration
	backend     *Backend
	login       *loginRun
	teamDesktop *stationagent.DesktopTurn
	store       *stationagent.Chats
	safe        bool
}

// Register durably before launching the worker. The browser may leave
// immediately after the POST. Reusing the same run ID only reads the receipt.
func (s *Service) Start(payload Object, principal string, board Object, fromAgent bool, bind Bind, load LoadModel) (Object, error) {
	return s.StartWithTeam(payload, Caller{Principal: principal, FromAgent: fromAgent}, board, bind, load, nil)
}

// Caller is constructed from the authenticated request. Never infer a role
// from the submitted definition or replace a maintainer's receipt identity.
type Caller struct {
	parent         string // In-process automatic setup for an admitted login only.
	Principal      string
	CaseMaintainer bool
	FromAgent      bool
	Sequence       *stationcases.LoginSequence
	Setup          *stationcases.SetupBinding
}

func (s *Service) StartWithTeam(payload Object, caller Caller, board Object, bind Bind, load LoadModel, team LoadTeam) (Object, error) {
	registration, response, e := s.beginWithTeam(payload, caller, board, team)
	if registration == nil || e != nil {
		return response, e
	}
	work := &execution{registration: registration, safe: true}
	go work.run(bind, load)
	return response, nil
}
func (w *execution) run(bind Bind, load LoadModel) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	defer func() {
		if recover() != nil {
			w.safe = false
			w.record["error"] = "图形测试意外中断，请核对原板卡占用和桌面会话"
		}
		w.cleanup()
	}()
	if e := w.execute(ctx, bind, load); e != nil {
		w.record["error"] = SafeError(e).Message
	}
}
func (w *execution) cleanup() {
	if w.store != nil {
		_ = w.store.Close()
	}
	if l := w.login; l != nil {
		e := l.close()
		if e != nil && w.record["error"] == nil {
			w.record["error"] = SafeError(e).Message
		}
		w.safe = w.safe && e == nil && !l.backend.unknown && !l.desktop.InputUnconfirmed
		l.backend.record["desktop_cleanup_confirmed"] = e == nil
		if l.boot != "" {
			l.backend.record["boot_id"] = l.boot
		}
		w.record["desktop_cleanup_confirmed"] = e == nil
	} else if w.teamDesktop != nil {
		closed := closeDesktop(context.Background(), w.teamDesktop)
		w.record["desktop_cleanup_confirmed"] = closed
		w.safe = w.safe && closed
		if !closed && w.record["error"] == nil {
			w.record["error"] = "团队用例的桌面会话未确认关闭，请核对原板卡占用"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	b := w.backend
	if b != nil && b.usb != nil && b.usb.unconfirmed {
		w.safe = false
	}
	switch {
	case w.external != nil:
		w.record["lease_reusable"] = w.safe
	case !w.safe:
		w.record["lease_released"] = false
	case b != nil:
		if b.proof != nil {
			strict := w.account["source"] == "titanx" || w.record["stage"] == "initial-user" || has(w.record, "initial_user_run_id") || w.isPinyin() || stationcases.K1LoginRule(str(w.record, "release_check")).Suite != ""
			receipt, ok := b.release(ctx, str(w.board, "serial"), strict)
			w.record["lease_released"] = ok
			if strict && ok {
				w.record["released_lease"] = receipt
			}
		}
		if b.Revoke != nil && (b.proof == nil || w.record["lease_released"] == true) {
			if e := b.Revoke(ctx); e != nil && w.record["error"] == nil {
				w.record["error"] = "临时授权回收待核对"
			}
		}
	}
	if w.teamSequence() {
		w.summarizeTeam()
	}
	// A failed final write leaves the last durable record in "running". Once
	// removed from active, the status reader reports that record as interrupted.
	_ = w.finish()
}

func (w *execution) teamSequence() bool {
	return obj(w.record, "team_case") != nil
}

func (w *execution) isPinyin() bool {
	return stationcases.IsPinyin(str(w.record, "case_id"), str(obj(w.record, "team_case"), "code"), str(w.record, "visual_sha256"))
}

// A completed worker can have a failing test, and cleanup can still fail
// after the last assertion. Preserve each step verdict independently.
func (w *execution) summarizeTeam() {
	w.record["team_verdict"] = "INCONCLUSIVE"
	cases, results := rows(w.record["cases"]), rows(w.record["results"])
	pinyin := w.isPinyin()
	if pinyin {
		w.record["pinyin_input_confirmed"] = false
	}
	for i, c := range cases {
		if i >= len(results) || results[i]["id"] != c["id"] {
			if w.record["current_case"] == c["id"] {
				w.record["team_stopped_at"] = c["id"]
			}
			return
		}
		if pinyin && c["session"] != "login" && results[i]["verdict"] == "PASS" && results[i]["pinyin_input_confirmed"] != true {
			w.record["team_stopped_at"] = c["id"]
			return
		}
		if results[i]["verdict"] != "PASS" {
			w.record["team_stopped_at"] = c["id"]
			if results[i]["verdict"] == "FAIL" {
				w.record["team_verdict"] = "FAIL"
			}
			return
		}
	}
	if len(cases) > 0 && len(results) == len(cases) && w.record["desktop_cleanup_confirmed"] == true &&
		w.record["lease_released"] == true && w.record["error"] == nil {
		if pinyin {
			if !stationcases.PinyinReceipts(w.record) {
				return
			}
			w.record["pinyin_input_confirmed"] = true
		}
		if len(cases) == 2 && cases[1]["team_only"] == true && !stationcases.VerifiedDesktopResults(w.record, str(w.record, "case_id"), str(cases[1], "desktop_probe")) {
			w.record["team_stopped_at"] = cases[1]["id"]
			w.record["error"] = "桌面步骤、系统读回或恢复记录不完整"
			return
		}
		w.record["team_verdict"] = "PASS"
	}
}

func (w *execution) fixture(name string) *fixtureBoard {
	m := Object{"tasks": []Object{}}
	w.record[name] = m
	return &fixtureBoard{backend: w.backend, record: m, checkpoint: w.checkpoint}
}

func (w *execution) execute(ctx context.Context, bind Bind, load LoadModel) error {
	var visual []Object
	cases := rows(w.record["cases"])
	eligible := w.account != nil
	for _, c := range cases {
		if c["session"] != "login" {
			visual = append(visual, c)
		}
		if w.requirement(c) == "" {
			eligible = true
		}
	}
	if !eligible {
		results := []Object{}
		for _, c := range cases {
			results = append(results, Object{"id": c["id"], "verdict": "INCONCLUSIVE", "answer": w.requirement(c)})
		}
		w.record["results"] = results
		return nil
	}
	var model *Model
	var err error
	if len(visual) > 0 {
		model, err = load(ctx)
		if err != nil {
			return err
		}
		w.record["agent_runtime"] = Object{"model": model.Name, "engine": stationagent.Engine}
	}
	initial := w.record["stage"] == "initial-user"
	if !initial {
		w.store, err = stationagent.OpenChats(ctx, w.service.base)
		if err != nil {
			return err
		}
	}
	b, err := bind(ctx)
	w.backend = b
	if err != nil {
		return err
	}
	fixed := w.account["source"] == "titanx"
	if fixed || w.record["desktop_transport"] == "usb" {
		b.usb = &usbDesktop{serial: str(w.board, "serial"), connection: str(w.board, "connection_id"), boot: str(w.record, "previous_boot_id")}
		if initial {
			b.usb.boot = str(w.record, "boot_id")
		} else if has(w.record, "initial_user_run_id") && w.origin != nil {
			b.usb.boot = w.origin.boot
		}
	}
	action := "claim"
	if w.external != nil {
		b.proof = w.external
		action = "renew"
	}
	w.safe = false
	if err = b.lease(ctx, action); err != nil {
		w.safe = rejected(err)
		return err
	}
	w.safe = true
	w.record["lease"] = publicProof(b.proof)
	if initial {
		return w.createInitialUser(ctx)
	}
	requiresDebian := w.record["project"] == "Debian" || obj(w.record, "team_case")["required_system"] == "debian"
	if !w.teamSequence() {
		for _, c := range cases {
			requiresDebian = requiresDebian || c["required_system"] == "debian"
		}
	}
	if requiresDebian {
		f := w.fixture("environment")
		output, err := f.command(ctx, stationcases.ReadCaseEnvironment, "verify-desktop-system")
		if err != nil {
			w.safe = !f.unknown
			w.record["desktop_cleanup_confirmed"] = true // No desktop has been opened.
			return err
		}
		req := stationcases.CaseEnvironment{Debian: true, GNOME: true}
		if w.record["project"] == "Debian" {
			if err := req.BindDebianModel(str(w.board, "model")); err != nil {
				w.record["desktop_cleanup_confirmed"] = true
				return problem(409, err.Error())
			}
		} else if w.record["chip"] == "K1" {
			req.Chip, req.Release = "K1", true
		}
		evidence, err := req.Check(output)
		if err != nil {
			w.record["desktop_cleanup_confirmed"] = true
			return problem(409, err.Error())
		}
		f.record["observed"] = evidence
	}
	var release *fixtureBoard
	if w.record["stage"] == "setup" || w.record["stage"] == "post-setup" {
		release = w.fixture("release_identity")
		if err = release.releaseIdentity(ctx, "before"); err != nil {
			w.safe = !release.unknown
			return err
		}
	}
	if fixed && !has(w.record, "initial_user_run_id") {
		if err := w.prepareTestUser(ctx); err != nil {
			return err
		}
	}
	var identity desktopIdentity
	session := ""
	if w.account != nil {
		f := w.fixture("login")
		f.record["executor"] = "GNOME"
		l := &loginRun{ctx: ctx, user: str(w.account, "username"), password: str(w.account, "password"), backend: f, chats: w.store, desktop: b.newDesktop(str(w.board, "serial"), "interact", "", false, nil)}
		l.singleDesktop = w.record["stage"] == "login-desktop" || w.record["stage"] == "team-login-desktop"
		l.origin = w.origin
		l.initialUser = fixed || has(w.record, "initial_user_run_id")
		w.login = l
		for _, c := range cases {
			if c["session"] == "login" {
				if e := w.loginCase(ctx, c); e != nil {
					return e
				}
			}
		}
		if len(visual) == 0 {
			if l.origin != nil && l.session != "" {
				f.record["desktop_handoff"] = Object{"boot_id": l.boot, "session": l.session}
			}
			return w.handoff()
		}
		if e := l.current("no"); e != nil {
			return e
		}
		identity, session = l.desktopIdentity, l.desktop.SessionID
		f.record["desktop_handoff"] = Object{"boot_id": l.boot, "session": l.session}
		if l.priorSession != "" {
			f.record["resumed"] = true
		}
		delete(w.record, "current_case")
		if e := w.checkpoint(); e != nil {
			return e
		}
	}
	w.record["model"] = Object{"name": model.Name, "engine": stationagent.Engine}
	fixtures := map[string]bool{}
	for _, c := range visual {
		if name := str(c, "fixture"); name != "" && w.requirement(c) == "" {
			fixtures[name] = true
		}
	}
	var paths, issues map[string]string
	if len(fixtures) > 0 {
		f := w.fixture("media")
		if len(visual) == 1 && visual[0]["desktop_probe"] != nil {
			f.record["desktop_probe"] = visual[0]["desktop_probe"]
		}
		f.record["state"] = "preparing"
		if err = w.checkpoint(); err != nil {
			return err
		}
		paths, issues, err = w.service.prepare(ctx, f, str(w.record, "media_test_user"), fixtures, identity)
		if err != nil {
			if f.unknown {
				w.safe = false
				f.record["state"] = "unconfirmed"
				return err
			}
			issues = map[string]string{}
			for name := range fixtures {
				issues[name] = SafeError(err).Message
			}
		}
		f.record["state"], f.record["errors"] = "prepared", issues
	}
	for _, c := range visual {
		w.record["current_case"] = c["id"]
		if e := w.checkpoint(); e != nil {
			return e
		}
		name := str(c, "fixture")
		missing := w.requirement(c)
		if missing == "" {
			missing = issues[name]
		}
		if missing != "" {
			w.record["results"] = append(rows(w.record["results"]), Object{"id": c["id"], "verdict": "INCONCLUSIVE", "answer": missing})
			// A missing fixture (e.g. no camera card) skips only this case
			// in the local suite, even when we created its user on demand.
			if w.teamSequence() || w.origin != nil && w.record["stage"] != "post-setup" {
				return w.stopVisualGroup()
			}
			continue
		}
		// Add run-specific context only to the model input. Archived steps
		// and the reviewed definition remain directly comparable.
		app := str(w.record, "preferred_app")
		if app == "" {
			app = str(w.record, "preferred_browser")
		}
		if name != "" || app != "" {
			c = maps.Clone(c)
		}
		if name != "" {
			c["steps"] = strings.ReplaceAll(str(c, "steps"), "{sample}", paths[name])
		}
		if app != "" && c["session"] == "desktop" {
			c["steps"] = fmt.Sprintf("本轮目标应用名称为 %q，仅在用例未点名应用且类型匹配时使用。不得改变用例的步骤或预期结果。目标应用不可用时报告 INCONCLUSIVE，不要安装或更改系统默认应用。\n%s", app, str(c, "steps"))
		}
		if err = b.lease(ctx, "renew"); err != nil {
			return err
		}
		if w.login != nil {
			if err = w.login.current("no"); err != nil {
				return err
			}
		} else if w.teamSequence() && session == "" {
			// Share only the authenticated desktop. runCase starts a fresh
			// turn with no previous frame, pending input or model history.
			w.teamDesktop = b.newDesktop(str(w.board, "serial"), str(c, "desktop"), "", false, nil)
			if err = w.teamDesktop.OpenReserved(ctx, c["session"] == "setup", false); err != nil {
				return err
			}
			session = w.teamDesktop.SessionID
			w.record["desktop_connection"] = w.teamDesktop.Connection
			if err = w.checkpoint(); err != nil {
				return err
			}
		}
		w.safe = false
		var result Object
		var e error
		if c["desktop_probe"] != nil {
			result, e = w.runDesktopCheck(ctx, model, c, session)
		} else {
			result, e = w.runCase(ctx, b, w.store, model, c, session)
		}
		if result != nil {
			w.record["results"] = append(rows(w.record["results"]), result)
			if session == "" {
				// Each standalone case owns and closes its own desktop.
				// One uncertain close must survive later successful results.
				w.record["desktop_cleanup_confirmed"] = w.record["desktop_cleanup_confirmed"] != false && result["desktop_cleanup_confirmed"] == true
				if connection := obj(result, "desktop_connection"); connection != nil {
					w.record["desktop_connection"] = connection
				}
			}
		}
		if e != nil {
			return e
		}
		w.safe = result["input_unconfirmed"] != true && (session != "" || result["desktop_cleanup_confirmed"] == true)
		if !w.safe {
			return problem(409, "原桌面操作待核对，已停止后续用例")
		}
		if err = b.Check(ctx); err != nil {
			return err
		}
		if result["model_error"] != nil {
			return problem(503, "模型服务失败，已停止后续用例")
		}
		if w.teamSequence() || w.origin != nil {
			if result["verdict"] != "PASS" {
				if release != nil {
					// Complete the local suite's final system readback and logout.
					break
				}
				return w.stopVisualGroup()
			}
			delete(w.record, "current_case")
		}
	}
	if release != nil && release.record["before"] != nil {
		if err = release.releaseIdentity(ctx, "after"); err != nil {
			w.safe = !release.unknown
			return err
		}
	}
	return w.handoff()
}

// A failed assertion ends the group here. Keep the verdict, never hand
// off to another case, and close only our disposable user's session.
// Unknown inputs and transport errors return earlier without logging out.
func (w *execution) stopVisualGroup() error {
	if w.account["source"] != "titanx" {
		return nil
	}
	w.record["initial_user_desktop_exit"] = Object{"state": "unconfirmed", "empty_confirmed": false}
	return w.finishInitialGroup()
}

func (w *execution) loginCase(ctx context.Context, c Object) error {
	l := w.login
	id := str(c, "id")
	w.record["current_case"] = id
	turn, e := w.beginTurn(ctx, w.store, c, w.backend.Actor)
	if e != nil {
		return e
	}
	l.turn = turn
	event := func(phase string, success bool) error {
		return w.store.Event(ctx, turn, Object{"tool": "gnome_login", "step": "login", "phase": phase, "ok": success})
	}
	if e = event("tool-start", false); e != nil {
		return e
	}
	frame, answer, err := l.execute(str(c, "login_action"))
	result := Object{"id": id, "turn_id": turn, "verdict": "INCONCLUSIVE"}
	if l.desktop.Connection != nil {
		result["desktop_connection"] = l.desktop.Connection
		w.record["desktop_connection"] = l.desktop.Connection
	}
	if err == nil {
		_, _, err = w.saveScreen(id, frame, 0)
	}
	if err == nil {
		err = l.observe(frame, answer)
	}
	if err == nil && l.before != nil {
		err = w.saveObservations(id, result, []Object{l.before})
	}
	if err != nil {
		result["answer"] = SafeError(err).Message
	} else {
		result["screenshot"], result["answer"], result["verdict"] = frame["frame"], answer, "PASS"
	}
	w.record["results"] = append(rows(w.record["results"]), result)
	if e = event("tool-end", err == nil); e != nil {
		return e
	}
	if e = w.store.Finish(ctx, turn, result, 200); e != nil {
		return e
	}
	if e = w.checkpoint(); e != nil {
		return e
	}
	return err
}
