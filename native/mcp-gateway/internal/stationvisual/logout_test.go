//go:build decklab_registry_slice

package stationvisual

import (
	"image"
	"image/color"
	"strings"
	"testing"
)

func TestLogoutProbeSize(t *testing.T) {
	l := loginRun{user: strings.Repeat("a", 32), desktopIdentity: desktopIdentity{boot: sequenceBoot, session: strings.Repeat("s", 40)}}
	if size := len(l.userCommand(logoutProbe())); size > 2048 {
		t.Fatal("probe exceeds the board task limit", size)
	}
}

func TestLogoutFocus(t *testing.T) {
	cancel, logout := logoutPicture(true, true), logoutPicture(false, true)
	var buttons logoutButtons
	if buttons.ready(logout, logoutFocused, true) || buttons.ready(cancel, logoutFocused, false) || !buttons.ready(cancel, cancelFocused, false) {
		t.Fatal("must observe Cancel first")
	}
	both := logoutPicture(true, true)
	partial := logoutPicture(false, true)
	for x := 110; x < 170; x++ {
		for _, y := range []int{63, 64, 81, 82} {
			both.SetGray(x, y, logout.GrayAt(x, y))
			if y > 70 {
				partial.SetGray(x, y, color.Gray{Y: 66})
			}
		}
	}
	timer := logoutPicture(true, true)
	timer.SetGray(76, 55, color.Gray{Y: 250})
	for _, tc := range []struct {
		name  string
		img   image.Image
		state string
	}{
		{"cancel", cancel, cancelFocused},
		{"late pixels", cancel, logoutFocused},
		{"late focus", logout, cancelFocused},
		{"timer", timer, logoutFocused},
		{"overview", logoutPicture(false, false), logoutFocused},
		{"two outlines", both, logoutFocused},
		{"partial border", partial, logoutFocused},
		{"unavailable", nil, logoutFocused},
		{"not shown", logout, ""},
		{"duplicate", logout, logoutFocused + logoutFocused},
		{"neither focused", logout, "0 42 63 60 20 0 110 63 60 20"},
		{"both focused", logout, "1 42 63 60 20 1 110 63 60 20"},
		{"moved", logout, "0 40 63 60 20 1 110 63 60 20"},
		{"overlap", logout, "0 51 63 60 20 1 110 63 60 20"},
		{"offscreen", logout, "0 42 63 60 20 1 110 63 600 20"},
		{"invalid", logout, "0 -9 63 60 20 1 110 63 60 20"},
		{"missing button", logout, "0 42 63 0 20 1 110 63 60 20"},
	} {
		if buttons.ready(tc.img, tc.state, true) {
			t.Error(tc.name)
		}
	}
	if !buttons.ready(logout, logoutFocused, true) {
		t.Fatal("both observations match the same visible dialog")
	}
}
