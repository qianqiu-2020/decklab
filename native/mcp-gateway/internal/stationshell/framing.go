// Package stationshell constructs and parses nonce-delimited console commands.
// The transport owns authorization, the single reader and the write lock.
package stationshell

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var unquoted = regexp.MustCompile(`^[a-zA-Z0-9_@%+=:,./-]+$`)
var ansi = regexp.MustCompile(`\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)

func Quote(s string) string {
	if unquoted.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}
func Command(command, nonce string) string {
	return "sh -c " + Quote(command) + ` </dev/null; printf '\n%s%s:%s\n' '__DECKLAB_SERIAL_RC_' '` + nonce + `__' "$?"`
}

func frameParts(script, nonce string) (string, string) {
	begin := `printf '\n%s%s\n' '__SD_B_' '` + nonce + `__'; ` + script
	end := `printf '\n%s%s\n' '__SD_E_' '` + nonce + "__'"
	return begin, end
}

// HealthLine is deliberately a single line. A terminal that echoes
// input has to finish echoing the whole probe before Enter.
func HealthLine(nonce string) string {
	begin, end := frameParts(":", nonce)
	return begin + "; " + end
}

// ProbePayload is data until the sender verifies the copy held by the
// remote shell. A missing quote or newline must not expose pieces of a
// probe as standalone shell commands. POSIX printf %b needs no extra tool.
func ProbePayload(script, nonce string) string {
	begin, end := frameParts(script, nonce)
	raw := begin + "\n" + end
	var out strings.Builder
	for i := 0; i < len(raw); i++ {
		b := raw[i]
		if b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || strings.IndexByte("_=/.-:", b) >= 0 {
			out.WriteByte(b)
			continue
		}
		// POSIX printf %b accepts \0 followed by one to three octal
		// digits. Keep all three if the next literal could be consumed.
		// Short escapes reduce the number of guarded UART bursts without
		// increasing their size or exposing shell syntax on a damaged line.
		switch b {
		case '\n':
			out.WriteString(`\n`)
			continue
		case '\r':
			out.WriteString(`\r`)
			continue
		case '\t':
			out.WriteString(`\t`)
			continue
		case '\\':
			out.WriteString(`\\`)
			continue
		}
		out.WriteString(`\0`)
		if b >= 64 || i+1 < len(raw) && raw[i+1] >= '0' && raw[i+1] <= '7' {
			out.WriteByte('0' + b>>6)
		}
		out.WriteByte('0' + (b>>3)&7)
		out.WriteByte('0' + b&7)
	}
	return out.String()
}

const RunProbe = `eval "$(printf '%b' "$__decklab_command")"; unset __decklab_command`

// RunTransfer consumes only the encoded, acknowledged input frame. Its
// scratch variable must not collide with the command it precedes.
const RunTransfer = `eval "$(printf '%b' "$__decklab_transfer")"; unset __decklab_transfer`

func Frame(script, nonce, newline string, transfer bool) string {
	begin, end := frameParts(script, nonce)
	long := transfer
	for l := range strings.SplitSeq(begin, "\n") {
		long = long || len(l) > 512
	}
	if !long {
		return strings.Join([]string{"{", begin, end, "}", ""}, newline)
	}
	// Keep each physical line under the BusyBox editor limit. Do not split a
	// code point or let transfer contents appear on a line of their own.
	name := "__decklab_command"
	if transfer {
		name = "__decklab_transfer"
	}
	lines := []string{name + "=''"}
	if transfer {
		lines = append(lines, `__decklab_transfer_nl=$(printf '\nx'); __decklab_transfer_nl=${__decklab_transfer_nl%x}`)
	}
	prefix := name + "=${" + name + "}"
	part := func(s string) string {
		if !transfer {
			return Quote(s)
		}
		parts := strings.Split(s, "\n")
		for i, v := range parts {
			parts[i] = Quote(v)
		}
		return strings.Join(parts, "${__decklab_transfer_nl}")
	}
	for raw := begin + "\n" + end; len(raw) > 0; {
		n := min(400, len(raw))
		for {
			for n < len(raw) && !utf8.RuneStart(raw[n]) {
				n--
			}
			line := prefix + part(raw[:n])
			if len(line) <= 512 {
				lines = append(lines, line)
				break
			}
			n /= 2
		}
		raw = raw[n:]
	}
	clear := name
	if transfer {
		clear += " __decklab_transfer_nl"
	}
	lines = append(lines, `eval "$`+name+`"; unset `+clear)
	return strings.Join(lines, newline) + newline
}
func Clean(b []byte) string {
	s := ansi.ReplaceAllString(string(b), "")
	s = strings.Map(func(ch rune) rune {
		if ch == 127 || ch < 32 && ch != '\r' && ch != '\n' {
			return -1
		}
		return ch
	}, s)
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}
func Response(raw []byte, nonce string) (string, bool) {
	s := Clean(raw)
	_, s, ok := strings.Cut(s, "__SD_B_"+nonce+"__\n")
	if !ok {
		return "", false
	}
	result, _, ok := strings.Cut(s, "__SD_E_"+nonce+"__\n")
	return result, ok
}
func Exit(output, nonce string) (string, int, bool) {
	data, after, ok := strings.Cut(output, "\n__DECKLAB_SERIAL_RC_"+nonce+"__:")
	rc, _, complete := strings.Cut(after, "\n")
	if !ok || !complete || len(rc) < 1 || len(rc) > 3 {
		return "", 0, false
	}
	for _, c := range rc {
		if c < '0' || c > '9' {
			return "", 0, false
		}
	}
	n, e := strconv.Atoi(rc)
	return data, n, e == nil && n <= 255
}

func InputPath(nonce string) string { return "/tmp/.decklab-stdin-" + nonce }

// CommandWithInput opens the verified input and unlinks it before invoking
// the child. A missing cleanup acknowledgement is never treated as an exit.
func CommandWithInput(command, nonce string) string {
	file := Quote(InputPath(nonce))
	return "{ rm -f " + file + " && sh -c " + Quote(command) + "; } <" + file + `; __dl_input_rc=$?; if [ ! -e ` + file + " ] && [ ! -L " + file + ` ]; then printf '\n%s%s:%s\n' '__DECKLAB_SERIAL_RC_' '` + nonce + `__' "$__dl_input_rc"; fi; unset __dl_input_rc`
}
