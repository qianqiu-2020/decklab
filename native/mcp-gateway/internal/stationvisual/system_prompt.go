//go:build decklab_registry_slice

package stationvisual

import (
	"context"
	_ "embed"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
)

// Restrict the existing private login path to GNOME Shell's own password
// field. Never inspect arbitrary field contents or send a prompt to the model
// for identification. Both probes run on the target, not on the workstation.
//
//go:embed system_prompt.py
var systemPromptFocus string

const promptHelper = `set -eu
helpers=$(pgrep -f '^/usr/lib/polkit-1/polkit-agent-helper-1 ')
set -- $helpers
test "$#" = 1
h=/proc/$1
test "$(readlink "$h/exe")" = /usr/lib/polkit-1/polkit-agent-helper-1
test "$(tr '\000' '\n' < "$h/cmdline" | sed -n '2p')" = "$user"
p=$(awk '/^PPid:/ {print $2}' "$h/status")
test "$(readlink /proc/$p/exe)" = /usr/bin/gnome-shell
test "$(stat -c%u /proc/$p)" = "$uid"
printf '%s %s ' "$p" "$1"
awk '{print $22}' "$h/stat"`

func (l *loginRun) promptOwner() (string, error) {
	return l.backend.command(l.ctx, l.guard(l.user)+promptHelper, "gnome-system-prompt")
}

func promptField(pid string) string {
	return "timeout 4s /usr/bin/python3 -I -c " + stationshell.Quote(systemPromptFocus) + " " + stationshell.Quote(pid) + " 2>/dev/null"
}

// One submission per ordinary case step. A report of a sign-in screen
// merely requests a check. Only the freshly provisioned account is eligible.
func (l loginRun) confirmPrompt(ctx context.Context, turn, session string) error {
	l.ctx, l.turn = ctx, turn
	unverified := problem(409, "未确认当前测试桌面上的系统认证提示")
	if !l.initialUser || l.origin == nil || l.user != TestUser || l.password != TestUser || l.boot != l.origin.boot || l.uid != l.origin.uid ||
		l.desktop.SessionID != session || l.desktop.Connection["transport"] != "usb" || l.desktop.Connection["boot_id"] != l.boot {
		return unverified
	}
	if e := l.current("no"); e != nil {
		return e
	}
	owner, err := l.promptOwner()
	fields := strings.Fields(owner)
	if err != nil || len(fields) != 3 {
		return unverified
	}
	verify := func(expected string) error {
		// Shell may publish the dialog before it moves keyboard focus. Wait
		// for focus only. Never click a field or retry an input.
		return l.wait(2, "系统密码框未就绪", func() (bool, error) {
			state, e := l.userShell(promptField(fields[0]), "gnome-system-password-focus")
			state = strings.TrimSpace(state)
			if e != nil || state != "" && state != expected {
				return false, unverified
			}
			current, e := l.promptOwner()
			if e != nil || current != owner || l.desktop.SessionID != session || l.desktop.Connection["boot_id"] != l.boot || l.desktop.Connection["transport"] != "usb" {
				return false, unverified
			}
			return state == expected, nil
		})
	}
	if e := l.submitPassword(l.password, verify); e != nil {
		return e
	}
	// The helper exits during submission. Checking its executable after
	// enumerating it races /proc teardown. Only wait for absence here.
	state, e := l.backend.command(ctx, l.guard(l.user)+`for i in 1 2 3 4 5 6 7 8 9 10; do
  sleep .35
  if pgrep -f '^/usr/lib/polkit-1/polkit-agent-helper-1 ' >/dev/null; then continue; else
    test "$?" = 1
    echo closed
    exit
  fi
done`, "gnome-system-prompt-closed")
	if e != nil || strings.TrimSpace(state) != "closed" {
		return unverified
	}
	return l.current("no")
}
