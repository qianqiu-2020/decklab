//go:build decklab_registry_slice

package stationvisual

import (
	"maps"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationshell"
)

// The first step must start without a graphical user. A later step can
// resume only the exact session created and locked in this chain.
type loginOrigin struct {
	boot, uid, session, retired string
	setup                       string
}

var planID = regexp.MustCompile(`^[0-9a-f]{24}$`)

func sameLink(run Object, link *stationcases.LoginSequence) bool {
	if link == nil {
		return !has(run, "plan_task_id")
	}
	return str(run, "initial_user_run_id") == link.InitialUserRunID && run["plan_task_id"] == link.Plan && integer(run["plan_step"]) == link.Step &&
		str(run, "previous_run_id") == link.Previous && str(run, "session_handoff") == link.Handoff
}

// A local run has no platform verdict. Check both archived results in
// order, and never accept a missing team verdict as a local success.
func passedLoginStep(prev Object) bool {
	if prev["stage"] != "login-desktop" {
		return prev["team_verdict"] == "PASS"
	}
	c, r := rows(prev["cases"]), rows(prev["results"])
	return !has(prev, "team_case") && !has(prev, "team_verdict") && len(c) == 2 && len(r) == 2 &&
		c[0]["session"] == "login" && c[0]["login_action"] == "sign-in" && c[0]["custom"] != true &&
		str(c[0], "id") != "" && c[0]["id"] == r[0]["id"] && r[0]["verdict"] == "PASS" &&
		c[1]["session"] == "desktop" && str(c[1], "id") != "" && c[1]["id"] == prev["case_id"] &&
		c[1]["id"] == r[1]["id"] && r[1]["verdict"] == "PASS" && r[1]["input_unconfirmed"] != true
}

// Called with the service lock. Read the private receipt, never a caller's
// account/session assertion or a summary reconstructed from the plan.
func (s *Service) loginOrigin(caller Caller, target Object, stage, revision, action string) (*loginOrigin, error) {
	q := caller.Sequence
	if q == nil {
		return nil, nil
	}
	invalid := problem(409, "未核实同一计划上一步的专用会话、账号和归还结果，已停止登录")
	if b := q.Release; b != nil {
		if !q.ValidRelease() || b.Stage() != stage || stationcases.K1LoginRule(b.Profile).Action != action {
			return nil, invalid
		}
	}
	automatic := revision == testRevision(str(target, "serial"))
	if caller.FromAgent || !stationcases.LoginStage(stage) || !planID.MatchString(q.Plan) || q.Step < 1 || q.Step > stationcases.MaxPlanSteps ||
		!automatic && q.Release == nil && q.Handoff == "" && q.Previous == "" && q.InitialUserRunID == "" || q.Handoff != "" && (q.Step == stationcases.MaxPlanSteps ||
		q.Handoff != stationcases.LoginHandoff(action, "team-login") && q.Handoff != stationcases.LoginHandoff(action, "team-login-desktop")) {
		return nil, invalid
	}
	first := &loginOrigin{}
	if q.InitialUserRunID != "" {
		var err error
		first, err = s.initialOriginLocked(target, q.InitialUserRunID, revision)
		if err != nil || q.Release != nil && q.Release.Boot != "" && q.Release.Boot != first.boot {
			return nil, invalid
		}
	}
	if q.Previous == "" {
		return first, nil
	}
	prev, e := s.readLocked(q.Previous, caller.Principal, str(target, "serial"))
	if e != nil || q.Step < 2 || prev["principal"] != caller.Principal || !maps.Equal(obj(prev, "board"), target) ||
		str(prev, "initial_user_run_id") != q.InitialUserRunID || prev["plan_task_id"] != q.Plan || integer(prev["plan_step"]) != q.Step-1 || !stationcases.LoginStage(str(prev, "stage")) ||
		prev["account_binding"] != digest([]byte(q.Previous+revision)) || prev["state"] != "completed" ||
		!passedLoginStep(prev) || prev["error"] != nil || prev["session_handoff_confirmed"] != true ||
		prev["desktop_cleanup_confirmed"] != true || prev["lease_released"] != true {
		return nil, invalid
	}
	if b := q.Release; b != nil {
		rule := stationcases.K1LoginRule(b.Profile)
		if prev["stage"] != stage || prev["release_check"] != rule.Previous || prev["device_code"] != b.Device ||
			prev["session_handoff"] != stationcases.K1LoginRule(rule.Previous).Handoff || prev["chip"] != "K1" || prev["project"] != "K3" ||
			prev["desktop_transport"] != "usb" || obj(prev, "login")["boot_id"] != b.Boot ||
			!stationcases.VerifiedLoginResults(prev, str(prev, "case_id"), rule.Previous, b.Boot) {
			return nil, invalid
		}
	} else if has(prev, "release_check") {
		return nil, invalid
	}
	login := obj(prev, "login")
	o := &loginOrigin{boot: str(login, "boot_id"), uid: str(prev, "handoff_uid")}
	// Continue the setup we actually used, even when the plan did not
	// specify an initial_user_run_id. Never search for a replacement in
	// the middle of a group.
	if q.InitialUserRunID == "" && automatic {
		o.setup = str(obj(prev, "test_setup"), "run_id")
		if !runPattern.MatchString(o.setup) || !stationcases.MatchingVisualRelease(str(target, "serial"), obj(prev, "lease"), obj(prev, "released_lease")) {
			return nil, invalid
		}
	}
	if q.InitialUserRunID != "" && (o.boot != first.boot || o.uid != first.uid || prev["desktop_transport"] != "usb" ||
		!stationcases.MatchingVisualRelease(str(target, "serial"), obj(prev, "lease"), obj(prev, "released_lease"))) {
		return nil, invalid
	}
	if !bootPattern.MatchString(o.boot) || o.uid == "" || login["executor"] != "GNOME" || login["desktop_cleanup_confirmed"] != true {
		return nil, invalid
	}
	desktop := obj(login, "desktop_handoff")
	switch prev["session_handoff"] {
	case "verify-empty":
		if prev["stage"] != "team-login" || desktop != nil {
			return nil, invalid
		}
	case "lock", "logout":
		if prev["session_handoff"] != stationcases.LoginHandoff("sign-in", stage) ||
			desktop["boot_id"] != o.boot || !sessionPattern.MatchString(str(desktop, "session")) {
			return nil, invalid
		}
		if prev["session_handoff"] == "lock" {
			o.session = str(desktop, "session")
		} else {
			o.retired = str(desktop, "session")
		}
	default:
		return nil, invalid
	}
	return o, nil
}

// Refuse incomplete session lists during a handoff. A vanished session
// during enumeration must not be interpreted as proof of an empty desktop.
func (l *loginRun) checkOrigin(boot, uid string, states sessions) error {
	invalid := problem(409, "无法确认专用账号、登录会话或启动身份，已停止交接")
	if (l.origin.boot != "" && (l.origin.boot != boot || l.origin.uid != uid)) || l.uid != "" && l.uid != uid {
		return invalid
	}
	l.uid = uid
	seen := map[string]bool{}
	count := 0
	for _, v := range states {
		if seen[v["Id"]] || v["Class"] == "" || v["Type"] == "" || v["Name"] == "" || v["User"] == "" {
			return invalid
		}
		seen[v["Id"]] = true
		if !graphicalUser(v) {
			continue
		}
		count++
		if count > 1 || v["Id"] == l.origin.retired || v["Name"] != l.user || v["User"] != uid || v["Remote"] != "yes" ||
			v["Type"] != "wayland" || v["Class"] != "user" || strings.HasPrefix(v["Id"], "-") ||
			(v["Active"] != "yes" && v["Active"] != "no") || (v["LockedHint"] != "yes" && v["LockedHint"] != "no") {
			return invalid
		}
	}
	return nil
}

// GNOME can report a running session before XSettings can respond to
// QueryEndSession. Probe its existing user bus without activating a service.
// The animation preference and unrelated pending portal jobs do not tell
// us whether logout is inhibited. Ask the session manager directly.
const logoutReady = `set -eu
systemctl --user is-active --quiet graphical-session.target || exit 0
jobs=$(systemctl --user list-jobs --no-legend --no-pager)
case "$jobs" in *org.gnome.SettingsDaemon.XSettings.service*) exit 0;; esac
bus() { busctl --user --auto-start=no --timeout=2s "$@"; }
xs=org.gnome.SettingsDaemon.XSettings
owner=$(bus call org.freedesktop.DBus /org/freedesktop/DBus org.freedesktop.DBus NameHasOwner s "$xs")
case "$owner" in
 "b true") bus get-property "$xs" /org/gtk/Settings org.gtk.Settings EnableAnimations >/dev/null 2>&1 || exit 0;;
 "b false") ;;
 *) exit 1;;
esac
session() { bus call org.gnome.SessionManager /org/gnome/SessionManager org.gnome.SessionManager "$@"; }
case "$(session IsInhibited u 1)" in
 "b false") session IsSessionRunning;;
 "b true") echo inhibited;;
 *) exit 1;;
esac`

func (l *loginRun) waitLogoutReady() error {
	return l.wait(15, "GNOME 桌面尚未就绪，未发起注销，请核对原会话", func() (bool, error) {
		v, err := l.userShell("sh -c "+stationshell.Quote(logoutReady), "gnome-handoff-ready")
		if err != nil {
			return false, err
		}
		switch strings.TrimSpace(v) {
		case "b true":
			return true, nil
		case "", "b false":
			return false, nil
		case "inhibited":
			return false, problem(409, "有应用正在阻止注销，请在原桌面核对")
		default:
			return false, problem(409, "无法确认 GNOME 桌面状态，未发起注销")
		}
	})
}

// Issue one bounded command through the existing lease and task journal.
// Check identity again inside that command. Never force logout or address
// a whole user, seat or machine.
func (l *loginRun) transition(action string) error {
	if action == "verify-empty" {
		states, err := l.state()
		if err != nil {
			return err
		}
		if l.session != "" || states.graphical() {
			return problem(409, "口令拒绝后仍有图形会话，已停止交接")
		}
		return nil
	}
	if e := l.current("no"); e != nil {
		return e
	}
	if action == "logout" && l.initialUser {
		if err := l.waitLogoutReady(); err != nil {
			return err
		}
		if err := l.current("no"); err != nil {
			return err
		}
	}
	guard := l.guard(l.user) + "test \"$uid\" = " + stationshell.Quote(l.uid) + `
test "$(loginctl show-session "$sid" -p User --value)" = "$uid"
test "$(loginctl show-session "$sid" -p Remote --value)" = yes
test "$(loginctl show-session "$sid" -p Class --value)" = user
test "$(loginctl show-session "$sid" -p Type --value)" = wayland
`
	cmd := `loginctl lock-session "$sid"`
	if action == "logout" {
		// GNOME logout is scoped to a user bus. Recheck that no other
		// graphical desktop shares that bus before requesting normal exit.
		cmd = `all=$(loginctl list-sessions --no-legend --no-pager)
for other in $(printf '%s\n' "$all" | awk '{print $1}'); do
 test "$other" != "$sid" || continue
 owner=$(loginctl show-session "$other" -p User --value)
 test "$owner" = "$uid" || continue
 kind=$(loginctl show-session "$other" -p Type --value)
 case "$kind" in x11|wayland|"") exit 1;; esac
done
runuser -u "$user" -- env XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" gnome-session-quit --logout --no-prompt`
	} else if action != "lock" {
		return problem(409, "无效的桌面交接操作")
	}
	if _, err := l.backend.command(l.ctx, guard+cmd, "gnome-handoff-"+action); err != nil {
		return err
	}
	// A USB handover helper can remain in the retiring GNOME session
	// while this RDP connection is open. Release only our connection after
	// the logout command, keeping the lease for the independent checks.
	if action == "logout" && l.initialUser {
		if err := l.close(); err != nil {
			return err
		}
	}
	err := l.wait(30, "未确认原会话已锁定或退出", func() (bool, error) {
		if action == "lock" {
			id, e := l.active("yes")
			return id == l.session, e
		}
		states, e := l.state()
		return !states.graphical(), e
	})
	if err != nil {
		return l.backend.uncertain("桌面交接已下发，未确认原会话状态，请核对原任务")
	}
	return nil
}

func (w *execution) handoff() error {
	action := str(w.record, "session_handoff")
	if action == "" {
		if has(w.record, "initial_user_run_id") || w.account["source"] == "titanx" {
			return w.finishInitialGroup()
		}
		return nil
	}
	l := w.login
	if l == nil || l.origin == nil || !w.safe || l.backend.unknown || l.desktop.InputUnconfirmed {
		return problem(409, "登录或桌面操作尚未确认，不能交接会话")
	}
	if e := l.transition(action); e != nil {
		return e
	}
	w.record["handoff_uid"] = l.uid
	w.record["session_handoff_confirmed"] = true
	return w.checkpoint()
}
