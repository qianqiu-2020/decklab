//go:build decklab_registry_slice

package stationvisual

import (
	_ "embed"
	"image"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/visualframe"
)

// This read-only probe runs as the logged-in test user, on the target.
// It returns only two focus bits and button rectangles.
//
//go:embed logout_focus.py
var logoutFocus string

type logoutButtons [2]image.Rectangle

func logoutProbe() string {
	return "timeout 5s /usr/bin/python3 -I -c " + stationshell.Quote(logoutFocus) + " 2>/dev/null"
}

func (l *loginRun) waitLogoutButton(before Object, buttons *logoutButtons, logout bool) (Object, error) {
	message, threshold := "未确认注销对话框已显示且焦点位于取消按钮", .01
	if logout {
		message, threshold = "未确认焦点已从取消切换到登出，已停止确认", .001
	}
	return l.waitFrame(before, message, threshold, func(img image.Image) (bool, error) {
		text, err := l.userShell(logoutProbe(), "gnome-logout-focus")
		if err != nil {
			return false, err
		}
		return buttons.ready(img, text, logout), nil
	})
}

func (buttons *logoutButtons) ready(img image.Image, text string, logout bool) bool {
	fields := strings.Fields(text)
	var n [10]int
	if img == nil || len(fields) != len(n) {
		return false
	}
	for i, v := range fields {
		value, err := strconv.ParseUint(v, 10, 16)
		if err != nil {
			return false
		}
		n[i] = int(value)
	}
	if n[0]+n[5] != 1 || (n[5] == 1) != logout {
		return false
	}
	cancel := image.Rect(n[1], n[2], n[1]+n[3], n[2]+n[4])
	confirm := image.Rect(n[6], n[7], n[6]+n[8], n[7]+n[9])
	if cancel.Min.Y != confirm.Min.Y || cancel.Max.Y != confirm.Max.Y ||
		cancel.Max.X > confirm.Min.X || !cancel.In(img.Bounds()) || !confirm.In(img.Bounds()) ||
		cancel.Dx() < 24 || confirm.Dx() < 24 || cancel.Dy() < 16 {
		return false
	}
	current := logoutButtons{cancel, confirm}
	if logout && current != *buttons {
		return false
	}
	if visualframe.ButtonOutlined(img, cancel) == logout || visualframe.ButtonOutlined(img, confirm) != logout {
		return false
	}
	*buttons = current
	return true
}
