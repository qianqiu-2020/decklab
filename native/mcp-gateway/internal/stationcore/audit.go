//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationtask"
	"regexp"
	"strings"
)

// A separate accumulator for each writer prevents command fragments from
// different tabs or grants being concatenated. Only complete lines reach the
// registry, which applies the shared command privacy filter before storage.
type inputLine struct {
	value     []rune
	sensitive bool
}
type commandLines map[[2]string]*inputLine

var sensitivePrompt = regexp.MustCompile(`(?i)(?:password|passphrase|密码)[^\n\r:：]{0,80}[:：]\s*$`)
var sensitiveAssignment = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|token|secret|api[_-]?key)\s*=`)

func (h *commandLines) lines(actor, client, tail, data string) []string {
	if *h == nil {
		*h = make(commandLines)
	}
	k := [2]string{actor, client}
	line := (*h)[k]
	if line == nil {
		line = &inputLine{}
	}
	if sensitivePrompt.MatchString(escape.ReplaceAllString(tail, "")) {
		line.sensitive = true
		line.value = nil
	}
	var commands []string
	for _, c := range escape.ReplaceAllString(data, "") {
		switch c {
		case '\r', '\n', '\x03':
			if c != '\x03' && !line.sensitive && len(line.value) > 0 && line.value[0] != ' ' {
				command := strings.TrimSpace(string(line.value))
				if !sensitiveAssignment.MatchString(command) && stationtask.AllowCommand(command) {
					commands = append(commands, command)
				}
			}
			*line = inputLine{}
		case '\x08', '\x7f':
			if len(line.value) > 0 {
				line.value = line.value[:len(line.value)-1]
			}
		default:
			if !line.sensitive && (c == '\t' || c >= 32) {
				if len(line.value) >= 2048 {
					line.sensitive = true
					line.value = nil
				} else {
					line.value = append(line.value, c)
				}
			}
		}
	}
	if len(line.value) == 0 && !line.sensitive {
		delete(*h, k)
	} else {
		(*h)[k] = line
	}
	return commands
}

func (s *Station) prepareInput(ctx context.Context, serial, actor, sid string) (func([]string) (bool, error), error) {
	if serial == "" {
		return nil, nil
	}
	prepared, e := s.registry.Audit(ctx, stationtask.AuditRequest{Action: "prepare", Serial: serial})
	if e != nil {
		return nil, e
	}
	return func(commands []string) (bool, error) {
		// Even if the HTTP client goes away a completed write must be recorded.
		_, e := s.registry.Audit(context.WithoutCancel(ctx), stationtask.AuditRequest{Action: "record", Serial: serial, Actor: actor, SID: sid, AuditKey: prepared.AuditKey, Commands: commands})
		return e == nil && len(commands) > 0, e
	}, nil
}
func (s *Station) commands(r request, v view) (object, error) {
	if v.serial() == "" {
		return object{"commands": []object{}}, nil
	}
	result, e := s.registry.Audit(r.ctx, stationtask.AuditRequest{Action: "commands", Serial: v.serial(), Limit: 20})
	if e != nil {
		return nil, e
	}
	return object{"commands": result.Commands}, nil
}
