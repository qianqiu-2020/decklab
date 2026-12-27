//go:build cgo

package main

import (
	"strconv"
	"strings"
)

// Browser physical key identifiers map to WinPR virtual keys. The installed
// bridge supplies scan codes, including the extended navigation keys.
var liveKeys = map[string]string{
	"Enter":          "VK_RETURN",
	"NumpadEnter":    "VK_RETURN",
	"Escape":         "VK_ESCAPE",
	"Tab":            "VK_TAB",
	"ControlLeft":    "VK_LCONTROL",
	"ControlRight":   "VK_RCONTROL",
	"AltLeft":        "VK_LMENU",
	"AltRight":       "VK_RMENU",
	"ShiftLeft":      "VK_LSHIFT",
	"ShiftRight":     "VK_RSHIFT",
	"MetaLeft":       "VK_LWIN",
	"MetaRight":      "VK_RWIN",
	"Backspace":      "VK_BACK",
	"Delete":         "VK_DELETE",
	"Insert":         "VK_INSERT",
	"ArrowLeft":      "VK_LEFT",
	"ArrowRight":     "VK_RIGHT",
	"ArrowUp":        "VK_UP",
	"ArrowDown":      "VK_DOWN",
	"Home":           "VK_HOME",
	"End":            "VK_END",
	"PageUp":         "VK_PRIOR",
	"PageDown":       "VK_NEXT",
	"Space":          "VK_SPACE",
	"CapsLock":       "VK_CAPITAL",
	"NumLock":        "VK_NUMLOCK",
	"ScrollLock":     "VK_SCROLL",
	"ContextMenu":    "VK_APPS",
	"Backquote":      "VK_OEM_3",
	"Minus":          "VK_OEM_MINUS",
	"Equal":          "VK_OEM_PLUS",
	"BracketLeft":    "VK_OEM_4",
	"BracketRight":   "VK_OEM_6",
	"Backslash":      "VK_OEM_5",
	"Semicolon":      "VK_OEM_1",
	"Quote":          "VK_OEM_7",
	"Comma":          "VK_OEM_COMMA",
	"Period":         "VK_OEM_PERIOD",
	"Slash":          "VK_OEM_2",
	"NumpadAdd":      "VK_ADD",
	"NumpadSubtract": "VK_SUBTRACT",
	"NumpadMultiply": "VK_MULTIPLY",
	"NumpadDivide":   "VK_DIVIDE",
	"NumpadDecimal":  "VK_DELETE",
}
var namedKeys = map[string]string{
	"Return":    "VK_RETURN",
	"Escape":    "VK_ESCAPE",
	"Tab":       "VK_TAB",
	"Control_L": "VK_LCONTROL",
	"Alt_L":     "VK_LMENU",
	"Shift_L":   "VK_LSHIFT",
	"Super_L":   "VK_LWIN",
	"BackSpace": "VK_BACK",
	"Delete":    "VK_DELETE",
	"Left":      "VK_LEFT",
	"Right":     "VK_RIGHT",
	"Up":        "VK_UP",
	"Down":      "VK_DOWN",
}

func (r *rdp) namedKey(name string) (key, error) {
	if len(name) < 1 || len(name) > 40 {
		return key{}, errInput
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_+.-", c)) {
			return key{}, errInput
		}
	}
	v := namedKeys[name]
	if v == "" {
		v = "VK_" + strings.ToUpper(name)
	}
	return r.scanCode(v)
}

func (r *rdp) liveKey(code string, keysym uint32) (key, error) {
	name := liveKeys[code]
	switch {
	case len(code) == 4 && strings.HasPrefix(code, "Key") && code[3] >= 'A' && code[3] <= 'Z':
		name = "VK_" + code[3:]
	case len(code) == 6 && strings.HasPrefix(code, "Digit") && code[5] >= '0' && code[5] <= '9':
		name = "VK_" + code[5:]
	case len(code) == 7 && strings.HasPrefix(code, "Numpad") && code[6] >= '0' && code[6] <= '9':
		name = "VK_NUMPAD" + code[6:]
	case strings.HasPrefix(code, "F"):
		if n, e := strconv.Atoi(code[1:]); e == nil && n >= 1 && n <= 24 {
			name = "VK_F" + strconv.Itoa(n)
		}
	}
	if name != "" {
		k, err := r.scanCode(name)
		if err != nil {
			return key{}, err
		}
		switch code {
		case "NumpadEnter", "NumpadDivide":
			k.value |= 0x100
		case "NumpadDecimal":
			k.value &= 0xff
		}
		return k, nil
	}
	// Untagged 0xffxx keysyms are X11 function keys. Tagged U+FFxx
	// characters include fullwidth punctuation and fit one RDP key event.
	if keysym>>24 == 1 {
		keysym &= 0xffffff
	} else if keysym >= 0xff00 {
		return key{}, errInput
	}
	if keysym == 0 || keysym > 0xffff || keysym >= 0xd800 && keysym <= 0xdfff {
		return key{}, errInput
	}
	return key{value: keysym, unicode: true}, nil
}
