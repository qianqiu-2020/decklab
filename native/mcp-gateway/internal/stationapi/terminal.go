package stationapi

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const commandOutputLimit = 1 << 20

var (
	ansi     = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]|\x1b\\][^\x07\x1b]*(?:\x07|\x1b\\\\)")
	prompt   = regexp.MustCompile(`[#$]\s*$`)
	sshID    = regexp.MustCompile(`^ssh[0-9a-f]+$`)
	unquoted = regexp.MustCompile(`^[a-zA-Z0-9_@%+=:,./-]+$`)
)

func RandomID(bytes int) string {
	b := make([]byte, bytes)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func number64(m Object, k string) (int64, bool) {
	n, ok := m[k].(json.Number)
	i, err := n.Int64()
	return i, ok && err == nil
}

func (s *Session) Packet(ctx context.Context, a Attachment, sid string, off int64, extra Object) (Object, []byte, error) {
	q := Object{}
	for k, v := range extra {
		q[k] = v
	}
	q["sid"], q["off"] = sid, off
	r, err := s.Get(ctx, a, "/api/session", q)
	if err != nil {
		return nil, nil, err
	}
	if r["key"] != a.Key || r["sid"] != sid {
		return nil, nil, errors.New("Response belongs to a different device or session")
	}
	data, ok := r["data_b64"].(string)
	b, err := base64.StdEncoding.DecodeString(data)
	end, valid := number64(r, "off")
	if !ok || err != nil || strings.ContainsAny(data, "\r\n") || !valid || end < int64(len(b)) || end < off {
		return nil, nil, errors.New("Invalid stream response: invalid data or regressed offset; service may have restarted")
	}
	if !has(extra, "window") || !has(r, "head_off") {
		r["gap"] = off > 0 && end-int64(len(b)) > off
	}
	return r, b, nil
}

func (s *Session) ReadTail(ctx context.Context, a Attachment, sid string, off, tail int64) (Object, error) {
	r, b, err := s.Packet(ctx, a, sid, off, nil)
	if err != nil {
		return nil, err
	}
	dropped := int64(0)
	if tail > 0 && int64(len(b)) > tail {
		dropped = int64(len(b)) - tail
		b = b[dropped:]
	}
	end, _ := number64(r, "off")
	r["data"], r["data_b64"] = displayText(b), base64.StdEncoding.EncodeToString(b)
	r["truncated_bytes"], r["start_off"] = dropped, end-int64(len(b))
	return r, nil
}

func shellQuote(value string) string {
	if unquoted.MatchString(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// The interactive terminal echoes commands. Split the markers in the input
// and isolate the command in a child shell so even exit leaves a receipt.
func frameCommand(command, nonce string) (string, error) {
	if strings.TrimSpace(command) == "" || len(command) > 2048 || !utf8.ValidString(command) {
		return "", errors.New("Command must contain 1–2048 UTF-8 bytes")
	}
	for _, r := range command {
		if r == 127 || (r < 32 && r != '\n' && r != '\t') {
			return "", errors.New("Command contains terminal control characters; use send for raw input")
		}
	}
	line := `printf '\n%s%s\n' '__SD_AGENT_B_' ` + nonce + `__; sh -c ` + shellQuote(command) + ` </dev/null; printf '\n%s%s:%s\n' '__SD_AGENT_E_' ` + nonce + `__ "$?"`
	split := false
	for part := range strings.SplitSeq(line, "\n") {
		if len(part) > 512 {
			split = true
			break
		}
	}
	if !split {
		return line + "\r", nil
	}
	// BusyBox's interactive editor truncates long input. Use only POSIX
	// builtins, avoid cutting UTF-8, and leave the persistent shell unchanged.
	const name = "__decklab_agent_command"
	const prefix = name + "=${" + name + "}"
	chunks := []string{"(", name + "=''"}
	for len(line) > 0 {
		n := min(len(line), 400)
		for {
			for n < len(line) && !utf8.RuneStart(line[n]) {
				n--
			}
			p := prefix + shellQuote(line[:n])
			if len(p) <= 512 {
				chunks = append(chunks, p)
				line = line[n:]
				break
			}
			n /= 2
		}
	}
	return strings.Join(append(chunks, "eval \"$"+name+"\"", ")"), "\n") + "\r", nil
}

func parseFrame(raw []byte, nonce string) (string, int) {
	text := "\n" + strings.ReplaceAll(ansi.ReplaceAllString(displayText(raw), ""), "\r\n", "\n")
	_, body, ok := strings.Cut(text, "\n__SD_AGENT_B_"+nonce+"__\n")
	if !ok {
		return "", -1
	}
	marker := "\n__SD_AGENT_E_" + nonce + "__:"
	for start := 0; start < len(body); {
		i := strings.Index(body[start:], marker)
		if i < 0 {
			break
		}
		i += start
		start = i + len(marker)
		raw, _, found := strings.Cut(body[start:], "\n")
		if !found || len(raw) < 1 || len(raw) > 3 || strings.Trim(raw, "0123456789") != "" {
			continue
		}
		code, _ := strconv.Atoi(raw)
		return body[:i], code
	}
	return body, -1
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}

func (s *Session) Execute(ctx context.Context, a Attachment, command string, timeout time.Duration, credentials Object) (Object, error) {
	nonce := RandomID(12)
	line, err := frameCommand(command, nonce)
	if err != nil {
		return nil, err
	}
	r := Object{"ok": false, "key": a.Key, "completed": false, "exit_code": nil, "output": "", "sent": false, "session_closed": false, "may_still_be_running": false}
	login := Object{"title": command}
	for _, k := range []string{"ssh_user", "ssh_password"} {
		if v, ok := credentials[k].(string); ok {
			login[k] = v
		}
	}
	opened, err := s.Post(ctx, a, "/api/ssh-connect", login)
	if err != nil {
		r["error"] = err.Error()
		return r, nil
	}
	a.Key = textOr(opened, "device_key", a.Key)
	a.Serial = textOr(opened, "serial", a.Serial)
	r["key"] = a.Key
	sid := str(opened, "sid")
	if !sshID.MatchString(sid) {
		r["error"] = "Service did not return a valid SSH session ID"
		return r, nil
	}
	r["sid"], r["session_persistent"] = sid, opened["persistent"] == true
	wait, cancel := context.WithTimeout(ctx, timeout)
	err = s.runShell(wait, a, sid, line, nonce, r)
	if wait.Err() != nil && err != nil {
		if ctx.Err() != nil {
			err = errors.New("Interrupted")
		} else {
			err = errors.New("Timed out waiting for SSH login or command completion")
		}
	}
	cancel()
	if err != nil {
		r["error"] = err.Error()
	}
	r["may_still_be_running"] = r["sent"] == true && r["completed"] != true
	// Recording and cleanup remain possible after an interrupted wait. Both
	// requests still have the HTTP timeout. Never replay session input.
	cleanup := context.WithoutCancel(ctx)
	if _, err = s.Post(cleanup, a, "/api/session-result", Object{"sid": sid, "completed": r["completed"], "exit_code": r["exit_code"]}); err != nil {
		r["recording_error"], r["ok"] = err.Error(), false
	}
	if r["session_persistent"] != true {
		if _, err = s.Post(cleanup, a, "/api/session-close", Object{"sid": sid}); err != nil {
			r["cleanup_error"], r["ok"] = err.Error(), false
		} else {
			r["session_closed"] = true
		}
	}
	return r, nil
}

func (s *Session) runShell(ctx context.Context, a Attachment, sid, line, nonce string, r Object) error {
	var off int64
	var captured []byte
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		packet, b, err := s.Packet(ctx, a, sid, off, nil)
		if err != nil {
			return err
		}
		if packet["gap"] == true {
			return errors.New("Output was lost from the service scrollback buffer")
		}
		off, _ = number64(packet, "off")
		captured = append(captured, b...)
		tooLong := len(captured) > commandOutputLimit
		if tooLong {
			captured = captured[len(captured)-commandOutputLimit:]
		}
		if r["sent"] == true {
			output, code := parseFrame(captured, nonce)
			r["output"] = output
			if !tooLong && code >= 0 {
				r["ok"], r["completed"], r["exit_code"] = code == 0, true, code
				return nil
			}
		} else {
			r["output"] = displayText(captured)
			tail := ansi.ReplaceAll(captured, nil)
			if !tooLong && packet["alive"] == true && prompt.Match(tail[max(len(tail)-512, 0):]) {
				captured = nil
				r["sent"], r["output"] = true, ""
				if _, err = s.Post(ctx, a, "/api/session-send", Object{"sid": sid, "data": line}); err != nil {
					return err
				}
			}
		}
		if tooLong {
			return fmt.Errorf("Command exceeded the %d MiB output limit", commandOutputLimit>>20)
		}
		if packet["alive"] != true {
			return errors.New("SSH session ended before command completion")
		}
		if len(b) == 0 && !sleepContext(ctx, 50*time.Millisecond) {
			return ctx.Err()
		}
	}
}
