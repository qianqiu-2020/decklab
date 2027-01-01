//go:build decklab_registry_slice

package stationagent

import (
	"slices"
	"strings"
)

// Track only progress towards the public test phrase. Never persist
// character keys, clipboard content or text from the editor.
type documentInput struct {
	kind, path      string
	letters, clicks int
	selected        bool
}

func (d *DesktopTurn) CheckDocumentInput(probe, path string) {
	if probe == "codium" || probe == "keyboard" {
		d.document = &documentInput{kind: probe, path: path}
	}
}
func (d *DesktopTurn) DocumentInputConfirmed(probe string) bool {
	if probe != "codium" && probe != "keyboard" {
		return true
	}
	p := d.document
	return p != nil && p.kind == probe && !d.InputUnconfirmed && (probe == "codium" && p.selected || probe == "keyboard" && p.clicks >= 3)
}
func (p *documentInput) permits(op Object) bool {
	if p == nil {
		return true
	}
	switch op["action"] {
	case "text":
		text := str(op["text"])
		// Text entry is for launching the app or naming the file. Even a
		// single character could otherwise bypass the required input method.
		if text != "" && text == p.path {
			return true
		}
		query := strings.ToLower(text)
		if p.kind == "codium" {
			return query == "codium" || query == "vscodium"
		}
		return slices.Contains([]string{"settings", "设置", "accessibility", "辅助功能", "text editor", "gnome text editor", "文本编辑器"}, query)
	case "key":
		keys := names(op["keys"])
		control := slices.Contains(keys, "Control_L")
		if control && slices.Contains(keys, "v") || slices.Contains(keys, "Insert") && slices.Contains(keys, "Shift_L") {
			return false
		}
		if p.kind == "keyboard" && !control && slices.ContainsFunc(keys, func(k string) bool { return k == "a" || k == "b" || k == "c" }) {
			return false
		}
	}
	return true
}
func (p *documentInput) observe(op Object) {
	if p == nil {
		return
	}
	if op["action"] == "click" {
		p.clicks++
	}
	if p.kind != "codium" || p.selected {
		return
	}
	keys := names(op["keys"])
	const phrase = "nihao"
	if p.letters == len(phrase) && (op["action"] == "click" || len(keys) == 1 && (keys[0] == "space" || keys[0] == "1")) {
		p.selected = true
		return
	}
	if len(keys) == 1 && p.letters < len(phrase) && keys[0] == phrase[p.letters:p.letters+1] {
		p.letters++
	} else {
		p.letters = 0
	}
}
