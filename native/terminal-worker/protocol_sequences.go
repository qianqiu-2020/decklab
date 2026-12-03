package main

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"

	xterm "github.com/gitpod-io/xterm-go"
)

func (s *session) registerHandlers() {
	s.term.RegisterCsiHandler(xterm.FunctionIdentifier{Final: 't'}, func(p *xterm.Params) bool {
		switch {
		case p.Params[0] == 18:
			if s.live {
				s.reply(fmt.Sprintf("\x1b[8;%d;%dt", s.term.Rows(), s.term.Cols()))
			}
			return true
		case p.Params[0] == 8 && p.Length == 3:
			s.resize(geometry{Cols: int(p.Params[2]), Rows: int(p.Params[1])})
			s.Phase = "shell"
			return true
		default:
			return false
		}
	})
	s.term.RegisterDcsHandler(xterm.FunctionIdentifier{Intermediates: "+", Final: 'q'},
		xterm.NewDcsStringHandler(func(data string, _ *xterm.Params) bool {
			if s.live {
				for _, key := range strings.Split(data, ";") {
					if len(key) < 2 || len(key) > 128 {
						continue
					}
					decoded, err := hex.DecodeString(key)
					if err != nil {
						continue
					}
					answer := "0+r"
					switch string(decoded) {
					case "TN":
						answer = "1+r" + key + "=787465726d2d323536636f6c6f72"
					case "Co":
						answer = "1+r" + key + "=323536"
					}
					s.reply("\x1bP" + answer + "\x1b\\")
				}
			}
			return true
		}))
	for _, color := range []struct {
		id  int
		rgb string
	}{{10, "dcdc/e5e5/f0f0"}, {11, "0f0f/1515/1d1d"}, {12, "8282/c5c5/ffff"}} {
		s.term.RegisterOscHandler(color.id, xterm.NewOscStringHandler(func(data string) bool {
			if data != "?" {
				return false
			}
			if s.live {
				s.reply(fmt.Sprintf("\x1b]%d;rgb:%s\x1b\\", color.id, color.rgb))
			}
			return true
		}))
	}
	if s.kind == "serial" {
		s.registerSerialGeometry()
	}
}

func resettableModes(modes xterm.DecPrivateModes, insert bool) string {
	var text strings.Builder
	for _, mode := range []struct {
		enabled bool
		id      int
	}{{modes.ApplicationCursorKeys, 1}, {modes.ApplicationKeypad, 66}, {modes.BracketedPasteMode, 2004},
		{modes.ReverseWraparound, 45}, {modes.SendFocus, 1004}, {modes.Wraparound, 7}} {
		fmt.Fprintf(&text, "\x1b[?%d%s", mode.id, modeSuffix(mode.enabled))
	}
	text.WriteString("\x1b[4" + modeSuffix(insert))
	return text.String()
}

func modeSuffix(enabled bool) string {
	if enabled {
		return "h"
	}
	return "l"
}

// Track the prefix that a VT snapshot cannot replay on its own. Bytes before
// the last unfinished sequence or UTF-8 prefix belong to the serialized grid.
func carryAfter(previous, input []byte) []byte {
	combined := input
	if len(previous) != 0 {
		combined = append(bytes.Clone(previous), input...)
	}
	const (
		ground = iota
		escape
		csi
		opaque
	)
	state, start, utf8Left, escaped := ground, len(combined), 0, false
	for index, data := range combined {
		if utf8Left > 0 {
			if data&0xc0 == 0x80 {
				utf8Left--
				if utf8Left == 0 {
					start = len(combined)
				}
				continue
			}
			utf8Left = 0
		}
		if data == 0x18 || data == 0x1a {
			state, start, escaped = ground, len(combined), false
			continue
		}
		if state == opaque {
			switch {
			case data == 7 || escaped && data == '\\':
				state, start, escaped = ground, len(combined), false
			case escaped && data != 27:
				start, escaped = index-1, false
				switch {
				case data == '[':
					state = csi
				case opaqueStart(data):
					state = opaque
				case data >= 0x30 && data <= 0x7e:
					state, start = ground, len(combined)
				default:
					state = escape
				}
			default:
				escaped = data == 27
			}
			continue
		}
		if data == 27 {
			state, start = escape, index
			continue
		}
		if state == escape {
			switch {
			case data == '[':
				state = csi
			case opaqueStart(data):
				state, escaped = opaque, false
			case data >= 0x30 && data <= 0x7e:
				state, start = ground, len(combined)
			}
			continue
		}
		if state == csi {
			if data >= 0x40 && data <= 0x7e {
				state, start = ground, len(combined)
			}
			continue
		}
		if data >= 0xc2 && data <= 0xf4 {
			switch {
			case data < 0xe0:
				utf8Left = 1
			case data < 0xf0:
				utf8Left = 2
			default:
				utf8Left = 3
			}
			start = index
		}
	}
	if start == len(combined) {
		return nil
	}
	return bytes.Clone(combined[start:])
}

func opaqueStart(value byte) bool {
	return strings.IndexByte("]P^_X", value) >= 0
}
