//go:build decklab_registry_slice

package stationagent

import "testing"

func TestDocumentMethod(t *testing.T) {
	const path = "/tmp/decklab-check-abcdefgh/check.txt"
	typed := func(text string) Object { return Object{"action": "text", "text": text} }
	key := func(keys ...string) Object { return Object{"action": "key", "keys": keys} }
	var d DesktopTurn
	if !d.document.permits(typed("abc")) || d.DocumentInputConfirmed("keyboard") {
		t.Fatal("plain turn")
	}
	for _, probe := range []string{"codium", "keyboard"} {
		d.CheckDocumentInput(probe, path)
		p := d.document
		for _, invalid := range []Object{typed("你好"), typed("好"), typed("nihao"), typed("a"), typed("bc"), typed("abc"),
			typed(path + "abc"), key("Control_L", "v"), key("Shift_L", "Insert")} {
			if p.permits(invalid) {
				t.Error("accepted alternate document input", probe)
			}
		}
		if !p.permits(typed(path)) || !p.permits(key("Control_L", "Shift_L", "s")) {
			t.Fatal("saving blocked")
		}
		if probe == "keyboard" {
			if p.permits(key("b")) || !p.permits(typed("Text Editor")) {
				t.Fatal("wrong keyboard route")
			}
			for range 3 {
				p.observe(Object{"action": "click"})
			}
		} else {
			if !p.permits(typed("VSCodium")) {
				t.Fatal("application search")
			}
			for _, letter := range []string{"n", "i", "h", "a", "o"} {
				p.observe(key(letter))
			}
			if d.DocumentInputConfirmed(probe) {
				t.Fatal("no candidate selection")
			}
			p.observe(key("space"))
		}
		if !d.DocumentInputConfirmed(probe) {
			t.Fatal("missing acknowledgements", probe)
		}
		d.InputUnconfirmed = true
		if d.DocumentInputConfirmed(probe) {
			t.Fatal("uncertain input")
		}
		d.InputUnconfirmed = false
	}
}
