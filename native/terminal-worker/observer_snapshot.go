package main

import (
	"fmt"
	"slices"
	"strings"

	gitpod "github.com/gitpod-io/xterm-go"
)

// Keep the VT view readable by DeckLab's existing browser xterm, including
// geometry and control state that the upstream serializer does not emit.
func observerSnapshot(terminal *gitpod.Terminal) []byte {
	serializer := gitpod.NewSerializeAddon(terminal)
	raw := string(serializer.Serialize(&gitpod.SerializeOptions{ExcludeModes: true}))
	if prefix, suffix, alternate := strings.Cut(raw, "\x1b[?1049h\x1b[H"); alternate {
		normal := terminal.NormalBuffer()
		raw = prefix + bufferState(terminal, normal, normal.SavedState.CurAttrData) + "\x1b[?1049h\x1b[H" + suffix
	}
	current := terminal.CurAttrData()
	active := terminal.Buffer()
	raw += bufferState(terminal, active, current)

	modes := terminal.DecPrivateModes()
	for _, setting := range []struct {
		enabled bool
		code    int
	}{
		{modes.ApplicationCursorKeys, 1}, {modes.ApplicationKeypad, 66}, {modes.BracketedPasteMode, 2004},
		{modes.ReverseWraparound, 45}, {modes.SendFocus, 1004},
	} {
		if setting.enabled {
			raw += fmt.Sprintf("\x1b[?%dh", setting.code)
		}
	}
	if terminal.Modes().InsertMode {
		raw += "\x1b[4h"
	}
	if !modes.Wraparound {
		raw += "\x1b[?7l"
	}
	mouse := map[string]int{"X10": 9, "VT200": 1000, "DRAG": 1002, "ANY": 1003}[modes.MouseTrackingMode]
	if mouse != 0 {
		raw += fmt.Sprintf("\x1b[?%dh", mouse)
	}
	if modes.MouseEncoding == "SGR" {
		raw += "\x1b[?1006h"
	} else if modes.MouseEncoding == "SGR_PIXELS" {
		raw += "\x1b[?1016h"
	}
	charsets, level := terminal.DeckLabCharsets()
	for index, designation := range "()*+" {
		code := byte('B')
		if index < len(charsets) {
			code = charset(charsets[index])
		}
		raw += fmt.Sprintf("\x1b%c%c", designation, code)
	}
	shifts := []string{"\x0f", "\x0e", "\x1bn", "\x1bo"}
	if level >= 0 && level < len(shifts) {
		raw += shifts[level]
	}
	if modes.Origin {
		raw += "\x1b[?6h" + position(terminal, active, active.X, active.Y-active.ScrollTop, current, true)
	}
	style := 1
	if modes.CursorStyle != nil {
		switch *modes.CursorStyle {
		case gitpod.CursorStyleUnderline:
			style = 3
		case gitpod.CursorStyleBar:
			style = 5
		}
	}
	blink := modes.CursorBlinkOverride
	if blink == nil {
		blink = modes.CursorBlink
	}
	if blink == nil || !*blink {
		style++
	}
	raw += fmt.Sprintf("\x1b[%d q", style)
	if terminal.IsCursorHidden() {
		raw += "\x1b[?25l"
	} else {
		raw += "\x1b[?25h"
	}
	return []byte(raw)
}

func charset(value gitpod.Charset) byte {
	if value['q'] == '─' {
		return '0'
	}
	return 'B'
}

func bufferState(terminal *gitpod.Terminal, buffer *gitpod.Buffer, current gitpod.AttributeData) string {
	var output strings.Builder
	fmt.Fprintf(&output, "\x1b[?6l\x1b[%d;%dr\x1b[3g", buffer.ScrollTop+1, buffer.ScrollBottom+1)
	tabs := make([]int, 0, len(buffer.Tabs))
	for column, enabled := range buffer.Tabs {
		if enabled && column < terminal.Cols() {
			tabs = append(tabs, column)
		}
	}
	slices.Sort(tabs)
	for _, column := range tabs {
		fmt.Fprintf(&output, "\x1b[1;%dH\x1bH", column+1)
	}
	saved := buffer.SavedState
	savedRow := max(0, min(terminal.Rows()-1, saved.Y-buffer.YBase))
	output.WriteString(attributes(saved.CurAttrData))
	fmt.Fprintf(&output, "\x1b(%c\x0f", charset(saved.Charset))
	output.WriteString(position(terminal, buffer, saved.X, savedRow, saved.CurAttrData, false))
	output.WriteString("\x1b7" + attributes(current))
	output.WriteString(position(terminal, buffer, buffer.X, buffer.Y, current, false))
	return output.String()
}

func position(terminal *gitpod.Terminal, buffer *gitpod.Buffer, column, row int, current gitpod.AttributeData, origin bool) string {
	row = max(row, 0)
	screenColumn := max(0, min(column, terminal.Cols()-1))
	result := fmt.Sprintf("\x1b[%d;%dH", row+1, screenColumn+1)
	if column < terminal.Cols() || !terminal.DecPrivateModes().Wraparound {
		return result
	}
	absoluteRow := buffer.YBase + row
	if origin {
		absoluteRow += buffer.ScrollTop
	}
	line := buffer.Lines.Get(absoluteRow)
	if line == nil {
		return result
	}
	cell := line.LoadCell(screenColumn, gitpod.NewCellData())
	if cell.GetWidth() == 0 && screenColumn > 0 {
		screenColumn--
		cell = line.LoadCell(screenColumn, cell)
	}
	if cell.GetChars() == "" {
		return result
	}
	return fmt.Sprintf("\x1b[%d;%dH", row+1, screenColumn+1) + attributes(cell.AttributeData) +
		cell.GetChars() + attributes(current)
}

func attributes(style gitpod.AttributeData) string {
	var output strings.Builder
	output.WriteString("\x1b[0")
	for _, code := range []struct {
		active uint32
		value  int
	}{
		{style.IsBold(), 1}, {style.IsDim(), 2}, {style.IsItalic(), 3}, {style.IsUnderline(), 4},
		{style.IsBlink(), 5}, {style.IsInverse(), 7}, {style.IsInvisible(), 8},
		{style.IsStrikethrough(), 9}, {style.IsOverline(), 53},
	} {
		if code.active != 0 {
			fmt.Fprintf(&output, ";%d", code.value)
		}
	}
	for _, color := range []struct {
		code    int
		rgb     bool
		palette bool
		value   int
	}{
		{38, style.IsFgRGB(), style.IsFgPalette(), style.GetFgColor()},
		{48, style.IsBgRGB(), style.IsBgPalette(), style.GetBgColor()},
	} {
		if color.rgb {
			fmt.Fprintf(&output, ";%d;2;%d;%d;%d", color.code, color.value>>16&255, color.value>>8&255, color.value&255)
		} else if color.palette {
			fmt.Fprintf(&output, ";%d;5;%d", color.code, color.value)
		}
	}
	output.WriteByte('m')
	return output.String()
}
