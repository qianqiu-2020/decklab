package main

import (
	"bytes"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	xterm "github.com/gitpod-io/xterm-go"
)

var bootBanner = regexp.MustCompile("(?i)\\x00sys:\\s*0x[0-9a-f]+|(?:^|[\\r\\n])U-Boot(?: SPL)? [0-9]{4}\\.[0-9]{2}|(?:^|[\\r\\n])(?:\\[[^\\r\\n]{1,40}\\]\\s*)?Linux version [0-9]|(?:^|[\\r\\n])\\[\\s*[0-9]+\\.[0-9]{6}\\] ")
var kernelBanner = regexp.MustCompile("Linux version|\\[\\s*[0-9]+\\.[0-9]{6}\\]")

func (s *session) registerSerialGeometry() {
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

func (s *session) serialInput(input []byte) []byte {
	previous := fromLatin1(s.Scan)
	joined := append(previous, input...)
	cut, linux := -1, s.Linux
	for _, match := range bootBanner.FindAllIndex(joined, -1) {
		if match[1] <= len(previous) {
			continue
		}
		if kernelBanner.Match(joined[match[0]:match[1]]) {
			if linux {
				continue
			}
			linux = true
		} else {
			linux = false
		}
		cut = match[0]
	}
	if cut >= 0 {
		s.internal, s.pending, s.Phase, s.Linux = nil, nil, "text", linux
		target := geometry{Cols: 80, Rows: 24}
		if s.TextGeometry != nil {
			target = *s.TextGeometry
		}
		s.replace(target)
		s.revision++
		input = joined[cut:]
		s.Progress = newProgress()
	}
	s.Scan = latin1(joined[max(0, len(joined)-128):])
	return s.Progress.rewrite(input, s.term.Rows())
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
