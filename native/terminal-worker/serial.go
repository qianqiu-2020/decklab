package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	xterm "github.com/gitpod-io/xterm-go"
)

// Match only the first ROM hex digit. Extending the value in another read
// must not make the same ROM marker look like a second boot.
var bootBanner = regexp.MustCompile(`(?i)\x00sys:[ \t]*0x[0-9a-f]|(?:^|[\r\n])(?:U-Boot(?: SPL)? [0-9]{4}\.[0-9]{2}|(?:<\d+>)?(?:(?:\[[^\r\n]{1,40}\][ \t]*)?Linux version [0-9]|\[[ \t]*[0-9]+\.[0-9]{6}\] ))`)

func (s *session) registerSerialGeometry() {
	s.term.DeckLabBeforeScroll(func() {
		if s.restoring || s.Linux || s.Phase != "firmware" || !s.term.IsAltBufferActive() {
			return
		}
		// A final newline at the bottom can scroll away the GRUB title
		// before the loader clears the screen. Save just that last menu.
		line := s.term.Buffer().Lines.Get(0)
		if line != nil && grubTitle.MatchString(line.TranslateToString(true, 0, min(line.Len, s.term.Cols()))) {
			s.rememberGrubMenu("")
		}
	})
	enterFirmware := func() {
		if s.Phase != "firmware" || !s.term.IsAltBufferActive() {
			s.term.DeckLabActivateFirmwareScreen()
			s.Phase = "firmware"
			s.revision++
		}
	}
	s.term.RegisterCsiHandler(xterm.FunctionIdentifier{Prefix: '>', Final: 'z'}, func(p *xterm.Params) bool {
		s.resize(geometry{Cols: s.term.Cols(), Rows: int(p.Params[0])})
		return true
	})
	s.term.RegisterCsiHandler(xterm.FunctionIdentifier{Final: 'J'}, func(p *xterm.Params) bool {
		if !s.restoring && p.Params[0] == 2 && !s.Linux && s.Phase != "shell" {
			rows := 24
			if s.Phase == "firmware" {
				// GRUB erases its menu before printing the loader messages.
				// A second erase must not replace that frame with a blank one.
				s.rememberGrubMenu("")
				rows = s.term.Rows()
			}
			enterFirmware()
			s.resize(geometry{Cols: 80, Rows: rows})
		}
		return false
	})
	for _, key := range []byte{'H', 'f'} {
		s.term.RegisterCsiHandler(xterm.FunctionIdentifier{Final: key}, func(p *xterm.Params) bool {
			if !s.restoring && (s.Phase == "firmware" || s.Phase == "text" && !s.Linux) {
				row := max(1, int(p.Params[0]))
				if row <= 200 {
					enterFirmware()
					s.resize(geometry{Cols: 80, Rows: max(s.term.Rows(), row)})
				}
			}
			return false
		})
	}
}

// The existing JSON adapter stores the probe buffer as a Latin-1 string so
// non-UTF-8 boot bytes survive handoff through either worker.
func latin1(input []byte) string {
	if bytes.IndexFunc(input, func(value rune) bool { return value > 127 }) < 0 {
		return string(input)
	}
	var output strings.Builder
	for _, data := range input {
		output.WriteRune(rune(data))
	}
	return output.String()
}

func fromLatin1(input string) []byte {
	output := make([]byte, 0, len(input))
	for _, data := range input {
		output = append(output, byte(data))
	}
	return output
}

func bootStage(banner []byte) string {
	switch {
	case banner[0] == 0:
		return "rom"
	case len(banner) >= 10 && bytes.EqualFold(banner[:10], []byte("u-boot spl")):
		return "spl"
	case banner[0] == 'U' || banner[0] == 'u':
		return "uboot"
	default:
		return "linux"
	}
}

// Carry normal-buffer text separately from any retained GRUB screen.
func (s *session) bootHistory() []byte {
	buf := s.term.NormalBuffer()
	var history bytes.Buffer
	for i := 0; i <= buf.YBase+buf.Y; i++ {
		line := buf.Lines.Get(i)
		if line == nil {
			continue
		}
		if i > 0 && !line.IsWrapped {
			history.WriteString("\r\n")
		}
		end := line.GetTrimmedLength()
		if i == buf.YBase+buf.Y {
			// A partial banner can end in a space, even after handoff
			// through a serializer that represented the space as a move.
			end = max(end, buf.X)
		}
		history.WriteString(line.TranslateToString(false, 0, min(end, line.Len)))
	}
	if s.term.IsAltBufferActive() && history.Len() > 0 && !bytes.HasSuffix(history.Bytes(), []byte("\n")) {
		history.WriteString("\r\n")
	}
	return history.Bytes()
}

func (s *session) resetSerial(history []byte, menu string) {
	s.internal, s.pending, s.Phase = nil, nil, "text"
	s.GrubMenu = ""
	s.Progress = newProgress()
	target := geometry{Cols: 80, Rows: 24}
	if s.TextGeometry != nil {
		target = *s.TextGeometry
	}
	s.replace(target)
	s.revision++
	if len(history) > 0 {
		s.push(history, false)
	}
	if menu != "" {
		// Scroll the frame above the live viewport. The first kernel line
		// starts on a clean grid even on quiet boots with very few lines.
		n := target.Rows - 1
		s.push([]byte(menu+"\x1b[0m"+strings.Repeat("\n", n)+fmt.Sprintf("\x1b[%dA", n)), false)
	}
}

func (s *session) serialInput(input []byte, live bool) []byte {
	previous := fromLatin1(s.Scan)
	joined := append(previous, input...)
	legacy := s.BootStage == "" && !s.Linux
	cursor, scanStart := len(previous), 0
	var output []byte
	for _, match := range bootBanner.FindAllIndex(joined, -1) {
		start := match[0]
		if joined[start] == '\r' || joined[start] == '\n' {
			start++
		}
		stage := bootStage(joined[start:match[1]])
		if match[1] <= len(previous) {
			// Old handoffs only have linux and the short scan window.
			if legacy && stage != "linux" {
				s.BootStage = stage
			}
			continue
		}
		if stage == "linux" && s.Linux {
			continue
		}
		// A single read can contain a menu, the first kernel log and a
		// shell resize. Dispatch each part under its own parser state.
		if cursor < start {
			output = append(output, s.feed(joined[cursor:start], live)...)
			cursor = start
		}
		// Firmware can request geometry via CSI 8 t without starting a shell.
		loader := !s.Linux && (s.BootStage == "rom" || s.BootStage == "spl" || s.BootStage == "uboot")
		fresh := s.internal != nil || s.Phase == "shell" && !loader || stage == "rom" ||
			stage != "linux" && (s.Linux || s.BootStage == "uboot" || stage == "spl" && s.BootStage == "spl")
		if fresh {
			s.resetSerial(nil, "")
			s.replies = []string{}
			output, cursor, scanStart = nil, start, start
		} else if stage == "linux" || s.Phase == "firmware" {
			// A split prefix on the normal screen is already in history.
			// Replay it only if it was drawn on the discarded menu.
			var menu string
			if s.term.IsAltBufferActive() {
				if stage == "linux" && s.Phase == "firmware" {
					menu = s.grubHistory(string(joined[start:cursor]))
				}
				cursor = start
			}
			s.resetSerial(s.bootHistory(), menu)
		}
		s.BootStage, s.Linux = stage, stage == "linux"
	}
	s.Scan = latin1(joined[max(scanStart, len(joined)-128):])
	data := s.feed(joined[cursor:], live)
	if output == nil {
		return data
	}
	return append(output, data...)
}

type progress struct {
	Pending      string   `json:"pending"`
	Candidate    []string `json:"candidate"`
	SourceRows   int      `json:"sourceRows"`
	KnownRows    int      `json:"knownRows"`
	TargetRows   int      `json:"targetRows"`
	Opaque       bool     `json:"opaque"`
	OpaqueEscape bool     `json:"opaqueEscape"`
}

func newProgress() *progress { return &progress{Candidate: []string{}} }

var progressMargin = regexp.MustCompile("^\\x1b\\[0;([0-9]{1,3})r$")
var progressGeometry = regexp.MustCompile("^\\x1b\\[8;([0-9]{1,3});[0-9]{1,3}t$")
var progressCSI = regexp.MustCompile("^\\x1b\\[[0-?]*[ -/]*[@-~]")
var unfinishedCSI = regexp.MustCompile("^\\x1b\\[[0-?]*[ -/]*$")

func (p *progress) snapshot() *progress {
	copy := *p
	copy.Candidate = append([]string{}, p.Candidate...)
	return &copy
}

func (p *progress) rewrite(input []byte, rows int) []byte {
	pending := string(fromLatin1(p.Pending)) + string(input)
	if p.SourceRows == 0 && p.KnownRows == 0 {
		p.KnownRows = rows
	}
	var output strings.Builder
	flush := func() {
		for _, token := range p.Candidate {
			output.WriteString(token)
		}
		p.Candidate = p.Candidate[:0]
	}
	control := func(token string) {
		switch len(p.Candidate) {
		case 1:
			if progressMargin.MatchString(token) {
				p.Candidate = append(p.Candidate, token)
				return
			}
		case 2:
			if token == "\x1b8" {
				p.Candidate = append(p.Candidate, token)
				return
			}
		case 3:
			if token == "\x1b[1A" {
				match := progressMargin.FindStringSubmatch(p.Candidate[1])
				if len(match) == 2 {
					bottom, _ := strconv.Atoi(match[1])
					if bottom >= 2 && bottom <= 199 {
						ending := bottom == p.SourceRows || p.SourceRows == 0 && bottom == p.KnownRows
						if ending {
							p.SourceRows = 0
						} else {
							p.SourceRows, p.KnownRows = bottom+1, bottom+1
							fmt.Fprintf(&output, "\x1b[>%dz", p.SourceRows)
						}
						flush()
						output.WriteString(token)
						return
					}
				}
			}
		}
		flush()
		if token == "\x1b7" {
			p.Candidate = append(p.Candidate, token)
			return
		}
		if match := progressGeometry.FindStringSubmatch(token); len(match) == 2 {
			p.KnownRows, _ = strconv.Atoi(match[1])
		}
		if token == "\x1b[r" || token == "\x1bc" {
			p.SourceRows = 0
			if token == "\x1bc" {
				p.KnownRows = 0
			}
		}
		output.WriteString(token)
	}
	for pending != "" {
		if p.Opaque {
			ch := pending[0]
			pending = pending[1:]
			output.WriteByte(ch)
			if ch == 7 || p.OpaqueEscape && ch == '\\' {
				p.Opaque = false
			}
			p.OpaqueEscape = ch == 27
			continue
		}
		escape := strings.IndexByte(pending, 27)
		if escape != 0 {
			flush()
			if escape < 0 {
				escape = len(pending)
			}
			output.WriteString(pending[:escape])
			pending = pending[escape:]
			continue
		}
		if len(pending) == 1 {
			break
		}
		if opaqueStart(pending[1]) {
			flush()
			output.WriteString(pending[:2])
			pending, p.Opaque, p.OpaqueEscape = pending[2:], true, false
			continue
		}
		token := progressCSI.FindString(pending)
		if pending[1] == '[' && token == "" {
			if len(pending) < 128 && unfinishedCSI.MatchString(pending) {
				break
			}
			flush()
			output.WriteByte(pending[0])
			pending = pending[1:]
			continue
		}
		if token == "" {
			token = pending[:2]
		}
		pending = pending[len(token):]
		control(token)
	}
	p.Pending = latin1([]byte(pending))
	return []byte(output.String())
}
