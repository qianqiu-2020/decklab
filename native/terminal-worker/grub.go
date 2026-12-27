package main

import (
	"regexp"
	"strings"
	"unicode"

	xterm "github.com/gitpod-io/xterm-go"
)

const maxGrubMenu = 64 << 10

var (
	grubTitle = regexp.MustCompile(`^\s*GNU GRUB(?:\s|$)`)
	grubEntry = regexp.MustCompile(`^\s*[|│┃]?\s*\*\s*[^\s*]`)
	grubSGR   = regexp.MustCompile("\x1b\\[[0-9;]+m")
)

// Take one picture of the rendered menu, not the stream that drew it. A
// GRUB editor or command line can have the same title but no selected row.
func (s *session) rememberGrubMenu(prefix string) bool {
	if !s.term.IsAltBufferActive() || s.internal != nil {
		return false
	}
	buf := s.term.Buffer()
	title, selected, last := false, false, -1
	for row := 0; row < s.term.Rows(); row++ {
		if row == 4 && !title {
			return false
		}
		line := buf.Lines.Get(row)
		if line == nil {
			continue
		}
		text := line.TranslateToString(true, 0, min(line.Len, s.term.Cols()))
		if row == buf.Y && prefix != "" && strings.HasPrefix(text, prefix) {
			break // The split kernel banner will be replayed in full.
		}
		if strings.TrimSpace(text) != "" {
			last = row
		}
		title = title || grubTitle.MatchString(text)
		selected = selected || grubEntry.MatchString(text)
	}
	if !title || !selected {
		return false
	}
	var frame strings.Builder
	cell := xterm.NewCellData()
	var style xterm.AttributeData
	for row := 0; row <= last; row++ {
		line := buf.Lines.Get(row)
		if line != nil {
			// GRUB fills the frame with colored blanks, including the
			// margins of the title and the instructions below the menu.
			// The backing line may still be wider than the firmware grid.
			end := min(line.Len, s.term.Cols(), line.GetNoBgTrimmedLength())
			for col := 0; col < end; col++ {
				line.LoadCell(col, cell)
				if cell.GetWidth() == 0 {
					continue
				}
				if cell.Fg != style.Fg || cell.Bg != style.Bg {
					style = cell.AttributeData
					frame.WriteString(attributes(style))
				}
				ch := cell.GetChars()
				if ch == "" || cell.IsInvisible() != 0 {
					ch = " "
				}
				if strings.IndexFunc(ch, unicode.IsControl) >= 0 {
					return false
				}
				frame.WriteString(ch)
			}
		}
		if style.Fg != 0 || style.Bg != 0 {
			frame.WriteString("\x1b[0m")
			style = xterm.AttributeData{}
		}
		frame.WriteString("\r\n")
		if frame.Len() > maxGrubMenu {
			return false
		}
	}
	s.GrubMenu = frame.String()
	return true
}

func (s *session) grubHistory(prefix string) string {
	if s.rememberGrubMenu(prefix) || s.GrubMenu == "" {
		return s.GrubMenu
	}
	// The last erase leaves the loader output on the firmware screen too.
	// Do not copy unrelated full-screen prompts, editors or a split banner.
	var history strings.Builder
	history.WriteString(s.GrubMenu)
	// A loader may scroll the title off the top instead of erasing the
	// menu. Its last row then appears in both the saved and live frames.
	saved := make(map[string]bool)
	for row := range strings.SplitSeq(grubSGR.ReplaceAllString(s.GrubMenu, ""), "\r\n") {
		// Empty background cells are spaces only in the colored frame.
		saved[strings.TrimRight(row, " ")] = true
	}
	buf := s.term.Buffer()
	for row := 0; row <= buf.Y; row++ {
		line := buf.Lines.Get(row)
		if line == nil {
			continue
		}
		text := line.TranslateToString(true, 0, min(line.Len, s.term.Cols()))
		plain := strings.TrimSpace(text)
		if (strings.HasPrefix(plain, "Booting ") || strings.HasPrefix(plain, "Loading ")) &&
			strings.IndexFunc(text, unicode.IsControl) < 0 && !saved[strings.TrimRight(text, " ")] {
			history.WriteString(text)
			history.WriteString("\r\n")
		}
	}
	return history.String()
}

// Only allow plain text, line breaks and generated SGR attributes from a
// restored frame. Never replay firmware commands or terminal queries.
func validGrubMenu(menu string) bool {
	return len(menu) <= maxGrubMenu && strings.HasSuffix(menu, "\r\n") &&
		strings.IndexFunc(grubSGR.ReplaceAllString(menu, ""), func(r rune) bool {
			return r != '\r' && r != '\n' && unicode.IsControl(r)
		}) < 0
}
