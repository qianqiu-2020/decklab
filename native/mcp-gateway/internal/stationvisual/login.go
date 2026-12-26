//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"maps"
	"regexp"
	"strconv"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationagent"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/visualframe"
)

// Credentials never go through the model, a board shell or a saved chat.
// The local login state machine uses the private, verified RDP session only.
const loginState = `set -eu
export LC_ALL=C
grep -qx 'ID=debian' /etc/os-release
test -x /usr/bin/gnome-shell
cat /proc/sys/kernel/random/boot_id
getent passwd %s | cut -d: -f3
busctl --system --json=short call org.freedesktop.Accounts /org/freedesktop/Accounts org.freedesktop.Accounts ListCachedUsers
`

// GNOME can retire its remote greeter after listing it but before show-session.
// Buffer the entire observation. Re-read only if the membership changed, in
// the original read-only task. A stable failure is not an empty desktop.
const loginSessions = `set -f
session_ids() {
 rows=$(loginctl list-sessions --no-legend --no-pager) || return 1
 printf '%s\n' "$rows" | awk 'NF {print $1}'
}
session_states() {
 for session in $1; do
  case "$session" in -*|*[!a-zA-Z0-9_-]*) return 1;; esac
  state=$(loginctl show-session "$session" -p Id -p Name -p User -p Remote -p Class -p Type -p Active -p LockedHint 2>/dev/null) || return 1
  printf '%s\n' "$state" | grep -Fxq "Id=$session" || return 1
  printf '%s\n\n' "$state"
 done
}
before=$(session_ids)
for attempt in 1 2 3; do
 complete=yes
 snapshot=$(session_states "$before") || complete=no
 after=$(session_ids)
 if test "$before" = "$after"; then
  test "$complete" = yes || { echo "Incomplete login session snapshot" >&2; exit 1; }
  printf '%s\n' "$snapshot"
  exit 0
 fi
 before=$after
done
echo "Login sessions kept changing" >&2
exit 1
`
const gnomeReady = `systemctl --user is-active --quiet graphical-session.target || exit 0; busctl --user --timeout=2s call org.gnome.SessionManager /org/gnome/SessionManager org.gnome.SessionManager IsSessionRunning 2>/dev/null || true`
const gdmLog = "journalctl -b --no-pager -q -o json _COMM=gdm-session-wor"
const pamFailure = `pam_unix\(gdm-password:auth\): authentication failure`

type loginRun struct {
	ctx            context.Context
	user, password string
	desktop        *stationagent.DesktopTurn
	backend        *fixtureBoard
	singleDesktop  bool
	initialUser    bool
	closeErr       error
	priorSession   string
	origin         *loginOrigin
	uid            string
	desktopIdentity
	before Object
	chats  Chats
	turn   string
}

type sessions []map[string]string

func parseState(text string) (string, string, sessions, error) {
	lines := strings.SplitN(strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n")), "\n", 4)
	invalid := problem(409, "板上启动编号或测试账号不符合条件")
	if len(lines) < 3 || !bootPattern.MatchString(lines[0]) {
		return "", "", nil, invalid
	}
	userID, e := strconv.ParseUint(lines[1], 10, 32)
	if e != nil || userID < 1000 {
		return "", "", nil, invalid
	}
	var accounts struct {
		Data [][]string `json:"data"`
	}
	if json.Unmarshal([]byte(lines[2]), &accounts) != nil || len(accounts.Data) != 1 || len(accounts.Data[0]) != 1 || accounts.Data[0][0] != "/org/freedesktop/Accounts/User"+lines[1] {
		return "", "", nil, problem(409, "GNOME 登录页必须只列出已配置的专用测试账号")
	}
	var states sessions
	if len(lines) == 4 {
		for _, block := range strings.Split(strings.TrimSpace(lines[3]), "\n\n") {
			state := map[string]string{}
			for _, line := range strings.Split(block, "\n") {
				key, value, ok := strings.Cut(line, "=")
				if _, duplicate := state[key]; !ok || key == "" || duplicate {
					return "", "", nil, invalid
				}
				state[key] = value
			}
			if !sessionPattern.MatchString(state["Id"]) {
				return "", "", nil, invalid
			}
			states = append(states, state)
		}
	}
	return lines[0], lines[1], states, nil
}

func (l *loginRun) state() (sessions, error) {
	output, e := l.backend.command(l.ctx, fmt.Sprintf(loginState, stationshell.Quote(l.user))+loginSessions, "gnome-session-state")
	if e != nil {
		return nil, e
	}
	boot, uid, states, e := parseState(output)
	if e != nil {
		return nil, e
	}
	if l.boot != "" && l.boot != boot {
		return nil, problem(409, "板卡启动编号已改变，已停止登录用例")
	}
	if l.origin != nil {
		if err := l.checkOrigin(boot, uid, states); err != nil {
			return nil, err
		}
	}
	l.boot = boot
	return states, nil
}
func graphicalUser(v map[string]string) bool {
	return (v["Type"] == "wayland" || v["Type"] == "x11") &&
		(v["Class"] == "user" || strings.HasPrefix(v["Class"], "user-"))
}

func (s sessions) graphical() bool {
	for _, v := range s {
		if graphicalUser(v) {
			return true
		}
	}
	return false
}

// A disconnected GNOME remote desktop can remain locked on the board.
// Only a single-case sign-in may resume that exact test session through
// GDM. A release login check still requires a completely new session.
func (s sessions) loginTarget(user string, singleDesktop bool) (string, error) {
	id := ""
	for _, v := range s {
		if !graphicalUser(v) {
			continue
		}
		if !singleDesktop || id != "" || v["Class"] != "user" || v["Remote"] != "yes" || v["Type"] != "wayland" ||
			v["Name"] != user || v["Active"] != "yes" || v["LockedHint"] != "yes" || v["Id"] == "" {
			return "", problem(409, "板上已有图形用户会话，请先退出专用账号的桌面")
		}
		id = v["Id"]
	}
	return id, nil
}

func (l *loginRun) verifyLoginTarget(states sessions) error {
	id, err := states.loginTarget(l.user, l.singleDesktop)
	if err != nil {
		return err
	}
	if id != l.priorSession {
		return problem(409, "专用账号的图形会话已变化，已停止登录")
	}
	return nil
}
func (s sessions) greeter() bool {
	for _, v := range s {
		if v["Class"] == "greeter" && v["Type"] == "wayland" && v["Active"] == "yes" && v["Remote"] == "yes" {
			return true
		}
	}
	return false
}
func (l *loginRun) active(locked string) (string, error) {
	states, e := l.state()
	if e != nil {
		return "", e
	}
	session := ""
	for _, v := range states {
		if l.singleDesktop && graphicalUser(v) && (v["Name"] != l.user || v["Class"] != "user" ||
			v["Remote"] != "yes" || v["Type"] != "wayland" || l.session != "" && l.session != v["Id"]) {
			return "", problem(409, "检测到其他图形会话，已停止桌面用例")
		}
		if v["Class"] == "user" && v["Type"] == "wayland" && v["Active"] == "yes" && v["Remote"] == "yes" && v["Name"] == l.user && v["LockedHint"] == locked && (l.session == "" || l.session == v["Id"]) {
			if session != "" {
				return "", nil
			}
			session = v["Id"]
		}
	}
	return session, nil
}
func (l *loginRun) wait(seconds int, message string, check func() (bool, error)) error {
	deadline := time.Now().Add(time.Duration(seconds) * time.Second)
	for {
		ok, e := check()
		if ok || e != nil {
			return e
		}
		if !time.Now().Before(deadline) {
			return problem(409, message)
		}
		if e = pause(l.ctx, 500*time.Millisecond); e != nil {
			return e
		}
	}
}
func (l *loginRun) waitScreen(before Object, message string, threshold float64) (Object, error) {
	return l.waitFrame(before, message, threshold, nil)
}

func (l *loginRun) waitFrame(before Object, message string, threshold float64, accept func(image.Image) (bool, error)) (Object, error) {
	data, e := pixels(before)
	if e != nil {
		return nil, e
	}
	original, e := decoded(data)
	if e != nil {
		return nil, e
	}
	last := str(before, "image")
	var frame Object
	e = l.wait(20, message, func() (bool, error) {
		next, e := l.desktop.Capture(l.ctx)
		if e != nil {
			return false, e
		}
		// A second capture of a stable dialog may have the same pixels
		// after its accessibility state catches up.
		if accept == nil && str(next, "image") == last {
			return false, nil
		}
		last = str(next, "image")
		data, e := pixels(next)
		if e != nil {
			return false, e
		}
		current, e := decoded(data)
		if e != nil {
			return false, e
		}
		changed, e := visualframe.PromptChanged(original, current, threshold)
		if e != nil {
			return false, problem(409, "无法校验登录截图的格式或尺寸")
		}
		if changed && accept != nil {
			changed, e = accept(current)
			if e != nil {
				return false, e
			}
		}
		if changed {
			frame = next
		}
		return changed, nil
	})
	return frame, e
}
func (l *loginRun) observe(capture Object, decision string) error {
	frame := obj(capture, "frame")
	saved, e := l.chats.SaveFrame(l.ctx, l.turn, frame, str(capture, "image"))
	if e != nil || !saved {
		return e
	}
	return l.chats.Event(l.ctx, l.turn, Object{"tool": "capture_desktop", "step": "frame-" + str(frame, "id"), "phase": "tool-end", "ok": true, "frame": frame, "replay_frame": frame["id"], "decision": decision})
}
func (l *loginRun) inputReceipt(label string, receipt Object, decision string) error {
	event := maps.Clone(receipt)
	if event == nil {
		return problem(409, "本轮桌面输入未确认，请核对原任务")
	}
	event["tool"], event["step"], event["phase"], event["decision"] = label, receipt["request_id"], "tool-end", decision
	event["ok"] = receipt["outcome"] == "acknowledged" && receipt["state"] == "completed"
	if e := l.chats.Event(l.ctx, l.turn, event); e != nil {
		return e
	}
	if event["ok"] != true {
		return problem(409, "本轮桌面输入未确认，请核对原任务")
	}
	return nil
}
func (l *loginRun) key(capture Object, decision string, retain bool, keys ...string) error {
	if retain {
		if e := l.observe(capture, decision); e != nil {
			return e
		}
	}
	receipt, e := l.desktop.Input(l.ctx, "press_desktop_key", Object{"frame_id": obj(capture, "frame")["id"], "keys": keys})
	if e != nil {
		return e
	}
	return l.inputReceipt("press_desktop_key", receipt, decision)
}

func (l *loginRun) authenticate(password string) error {
	return l.submitPassword(password, nil)
}

func (l *loginRun) submitPassword(password string, verify func(string) error) error {
	// In a business turn the replay's input slots correspond one-to-one
	// to case actions and their before-images. Keep both private receipts
	// visible as executor events, without inventing extra case actions.
	record := func(label string, receipt Object, decision string) error {
		if verify != nil {
			receipt = maps.Clone(receipt)
			delete(receipt, "input")
			delete(receipt, "shortcut")
		}
		return l.inputReceipt(label, receipt, decision)
	}
	before, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return e
	}
	if e = l.observe(before, "核对输入口令前的 GNOME 提示。"); e != nil {
		return e
	}
	if verify != nil {
		if e = verify("empty"); e != nil {
			return e
		}
	}
	receipt, e := l.desktop.LoginSecret(l.ctx, password)
	if e != nil {
		return e
	}
	if e = record("login_secret", receipt, "在专用账号的口令提示中输入口令。"); e != nil {
		return e
	}
	// Do not save or publish the frame between entering and submitting a secret.
	private, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return e
	}
	if verify != nil {
		if e = verify("filled"); e != nil {
			return e
		}
		receipt, e = l.desktop.Input(l.ctx, "press_desktop_key", Object{"frame_id": obj(private, "frame")["id"], "keys": []string{"Return"}})
		if e != nil {
			return e
		}
		return record("login_submit", receipt, "提交系统密码提示，继续核对原用例。")
	}
	return l.key(private, "提交口令，等待 GNOME 验证。", false, "Return")
}

func (l *loginRun) prompt() (Object, error) {
	states, e := l.state()
	if e != nil {
		return nil, e
	}
	l.priorSession, e = states.loginTarget(l.user, l.singleDesktop)
	if e != nil {
		return nil, e
	}
	if l.origin != nil && l.priorSession != l.origin.session {
		return nil, problem(409, "图形会话与本计划的交接记录不符，已停止登录")
	}
	if usb := l.backend.backend.usb; usb != nil {
		// Bind the very first desktop frame to the boot checked above.
		usb.boot = l.boot
	}
	if e = l.desktop.OpenReserved(l.ctx, false, true); e != nil {
		return nil, e
	}
	e = l.wait(20, "板上未出现已核验的 GNOME 系统登录页", func() (bool, error) {
		s, err := l.state()
		if err != nil {
			return false, err
		}
		return s.greeter(), l.verifyLoginTarget(s)
	})
	if e != nil {
		return nil, e
	}
	picker, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return nil, e
	}
	if e = l.key(picker, "选择专用测试账号。", true, "Return"); e != nil {
		return nil, e
	}
	prompt, e := l.waitScreen(picker, "桌面未显示可核对的登录口令提示", .01)
	if e != nil {
		return nil, e
	}
	states, e = l.state()
	if e != nil {
		return nil, e
	}
	if !states.greeter() {
		return nil, problem(409, "系统登录页已退出")
	}
	if e = l.verifyLoginTarget(states); e != nil {
		return nil, e
	}
	return prompt, nil
}

func (l *loginRun) userShell(command, label string) (string, error) {
	return l.backend.command(l.ctx, l.userCommand(command), label)
}

func (l *loginRun) userCommand(command string) string {
	return l.guard(l.user) + `test "$(loginctl show-session "$sid" -p Remote --value)" = yes; runuser -u "$user" -- env XDG_RUNTIME_DIR="/run/user/$uid" DBUS_SESSION_BUS_ADDRESS="unix:path=/run/user/$uid/bus" ` + command
}
func (l *loginRun) signIn() (Object, error) {
	prompt, e := l.prompt()
	if e != nil {
		return nil, e
	}
	l.before = prompt
	if e = l.authenticate(l.password); e != nil {
		return nil, e
	}
	l.session = l.priorSession
	e = l.wait(20, "未确认专用账号的 GNOME 桌面已登录，请核对原会话", func() (bool, error) {
		s, err := l.active("no")
		if err != nil || s == "" {
			return false, err
		}
		l.session = s
		return true, nil
	})
	if e != nil {
		return nil, e
	}
	e = l.wait(20, "GNOME 用户桌面尚未就绪", func() (bool, error) {
		v, e := l.userShell("sh -c "+stationshell.Quote(gnomeReady), "gnome-desktop-ready")
		return strings.TrimSpace(v) == "b true", e
	})
	if e != nil {
		return nil, e
	}
	return l.waitScreen(prompt, "远程桌面画面尚未就绪", .01)
}
func (l *loginRun) reject() (Object, error) {
	prompt, e := l.prompt()
	if e != nil {
		return nil, e
	}
	l.before = prompt
	text, e := l.backend.command(l.ctx, gdmLog+" -n 1 --output-fields=SYSLOG_IDENTIFIER", "gnome-journal-cursor")
	if e != nil {
		return nil, e
	}
	var row Object
	if json.Unmarshal([]byte(text), &row) != nil || str(row, "__CURSOR") == "" || !fits(str(row, "__CURSOR"), 256) || strings.ContainsRune(str(row, "__CURSOR"), 0) {
		return nil, problem(409, "无法核对本轮 GDM 日志起点")
	}
	wrong := uid()
	if wrong == l.password {
		wrong += "_"
	}
	if e = l.authenticate(wrong); e != nil {
		return nil, e
	}
	script := gdmLog + " --no-tail --output-fields=MESSAGE --after-cursor=" + stationshell.Quote(str(row, "__CURSOR")) + " --grep=" + stationshell.Quote(pamFailure) + ` || test "$?" -eq 1`
	account := regexp.MustCompile(`(?:^|\s)user=` + regexp.QuoteMeta(l.user) + `(?:\s|$)`)
	pam := regexp.MustCompile(pamFailure)
	e = l.wait(20, "本轮 GDM 没有返回可核对的口令拒绝事件", func() (bool, error) {
		s, e := l.state()
		if e != nil {
			return false, e
		}
		if s.graphical() {
			return false, problem(409, "输入错误口令后出现图形用户会话")
		}
		if !s.greeter() {
			return false, nil
		}
		stdout, e := l.backend.command(l.ctx, script, "gnome-password-rejected")
		if e != nil {
			return false, e
		}
		for _, line := range strings.Split(stdout, "\n") {
			var item Object
			if json.Unmarshal([]byte(line), &item) == nil && str(item, "__CURSOR") != "" && pam.MatchString(str(item, "MESSAGE")) && account.MatchString(str(item, "MESSAGE")) {
				return true, nil
			}
		}
		return false, nil
	})
	if e != nil {
		return nil, e
	}
	frame, e := l.waitScreen(prompt, "GDM 拒绝了口令，登录画面尚未显示提示", .002)
	if e != nil {
		return nil, e
	}
	return frame, l.close()
}

func (l *loginRun) current(locked string) error {
	s, e := l.active(locked)
	if e != nil {
		return e
	}
	if s == "" || s != l.session || l.desktop.SessionID == "" {
		return problem(409, "原 GNOME 会话已退出、锁定或改变，已停止后续桌面用例")
	}
	return nil
}
func (l *loginRun) unlock() (Object, error) {
	frame, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return nil, e
	}
	if e = l.key(frame, "锁定当前 GNOME 会话。", true, "Super_L", "l"); e != nil {
		return nil, e
	}
	e = l.wait(20, "GNOME 会话未进入锁屏", func() (bool, error) { s, e := l.active("yes"); return s != "", e })
	if e != nil {
		return nil, e
	}
	lock, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return nil, e
	}
	if e = l.key(lock, "打开解锁口令提示。", true, "Escape"); e != nil {
		return nil, e
	}
	prompt, e := l.waitScreen(lock, "桌面未显示可核对的解锁提示", .01)
	if e != nil {
		return nil, e
	}
	l.before = prompt
	if e = l.current("yes"); e != nil {
		return nil, e
	}
	if e = l.authenticate(l.password); e != nil {
		return nil, e
	}
	e = l.wait(20, "原 GNOME 会话没有恢复为未锁定", func() (bool, error) { s, e := l.active("no"); return s != "", e })
	if e != nil {
		return nil, e
	}
	return l.waitScreen(prompt, "解锁后的画面尚未就绪", .01)
}
func (l *loginRun) relogin() (Object, error) {
	before, e := l.desktop.Capture(l.ctx)
	if e != nil {
		return nil, e
	}
	old := l.session
	if _, e = l.userShell("gnome-session-quit --logout", "gnome-logout"); e != nil {
		return nil, e
	}
	var buttons logoutButtons
	confirm, e := l.waitLogoutButton(before, &buttons, false)
	if e != nil {
		return nil, e
	}
	if e = l.current("no"); e != nil {
		return nil, e
	}
	if e = l.key(confirm, "把焦点移到注销确认按钮。", true, "Tab"); e != nil {
		return nil, e
	}
	focused, e := l.waitLogoutButton(confirm, &buttons, true)
	if e != nil {
		return nil, e
	}
	if e = l.current("no"); e != nil {
		return nil, e
	}
	if e = l.key(focused, "确认注销，返回系统登录页。", true, "Return"); e != nil {
		return nil, e
	}
	// The last input on this connection has its receipt. The next login
	// still requires an independent empty check and a new session ID.
	if l.initialUser {
		if e = l.close(); e != nil {
			return nil, e
		}
	}
	e = l.wait(75, "原 GNOME 会话尚未退出", func() (bool, error) { s, e := l.state(); return !s.graphical(), e })
	if e != nil {
		return nil, e
	}
	if e = l.close(); e != nil {
		return nil, e
	}
	next, e := l.signIn()
	if e != nil {
		return nil, e
	}
	l.before = before
	if l.session == old {
		return nil, problem(409, "重新登录没有建立不同的 GNOME 会话")
	}
	return next, nil
}
func (l *loginRun) execute(action string) (Object, string, error) {
	l.before = nil
	var frame Object
	var answer string
	var e error
	switch action {
	case "reject-password":
		frame, e = l.reject()
		answer = "GDM 拒绝了本轮错误口令，且未创建图形用户会话。"
	case "sign-in":
		frame, e = l.signIn()
		answer = "GNOME 建立了专用账号的活动 Wayland 会话，并显示了用户桌面。"
		if l.priorSession != "" {
			answer = "通过 GNOME 系统登录恢复了专用账号原来的远程桌面。"
		}
	case "lock-unlock", "logout-login":
		if l.session == "" {
			_, e = l.signIn()
		} else {
			e = l.current("no")
		}
		if e != nil {
			return nil, "", e
		}
		if action == "lock-unlock" {
			frame, e = l.unlock()
			answer = "原 GNOME 会话锁定后，用专用口令恢复了同一桌面。"
		} else {
			frame, e = l.relogin()
			answer = "原 GNOME 会话退出，系统回到登录页并建立了新的用户会话。"
		}
	default:
		return nil, "", problem(409, "不支持此 GNOME 登录动作")
	}
	return frame, answer, e
}
func (l *loginRun) close() error {
	// Deferred cleanup must preserve the first unconfirmed close. A second
	// attempt cannot establish the outcome of the original request.
	if l.closeErr != nil {
		return l.closeErr
	}
	if l.desktop.SessionID != "" {
		if !closeDesktop(l.ctx, l.desktop) {
			l.closeErr = l.backend.uncertain("本轮系统登录桌面未确认关闭")
			return l.closeErr
		}
		l.desktop.SessionID = ""
	}
	return nil
}
