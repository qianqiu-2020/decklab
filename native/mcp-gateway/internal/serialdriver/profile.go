// Package serialdriver validates declarative v1 drivers for dedicated 8N1
// serial links. Commands are data, never shell scripts or format strings.
package serialdriver

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Profile struct {
	ID, Name, Version string
	Baud, TimeoutMS   int
	Actions           []Action
}

// Unit is the display unit for a measurement. It is independent of the
// numeric device address substituted for {unit} in a frame.
type Action struct {
	ID, Label, Unit      string
	format, send, expect string
}

var (
	identifier = regexp.MustCompile("^[a-z][a-z0-9-]{0,47}$")
	version    = regexp.MustCompile("^[a-zA-Z0-9][a-zA-Z0-9.+_-]{0,31}$")
)

func ValidID(id string) bool { return identifier.MatchString(id) }

func ValidActionID(id string) bool {
	return ValidID(id) && id != "flash" && id != "driver"
}

// ValidActionLabel also limits the public action name retained in receipts.
func ValidActionLabel(label string) bool { return printable(label, 64) }

// ValidCustomActionID excludes controls already routed as standard actions.
func ValidCustomActionID(id string) bool {
	switch id {
	case "power-on", "power-off", "reset", "enter-download", "wake":
		return false
	}
	return ValidActionID(id)
}

func printable(s string, maxRunes int) bool {
	if s == "" || len(s) > utf8.UTFMax*maxRunes || strings.TrimSpace(s) != s || utf8.RuneCountInString(s) > maxRunes {
		return false
	}
	for _, r := range s {
		if r == utf8.RuneError || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func only(m map[string]any, fields ...string) bool {
	for k, v := range m {
		if v == nil || !slices.Contains(fields, k) {
			return false
		}
	}
	return true
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func integer(v any) int {
	n, ok := v.(json.Number)
	if !ok {
		return -1
	}
	i, err := strconv.Atoi(n.String())
	if err != nil || strconv.Itoa(i) != n.String() {
		return -1
	}
	return i
}

// Validate uses the same checks and diagnostics as Parse without retaining
// the profile. Diagnostics name the field, never untrusted values or frames.
func Validate(profile map[string]any) error {
	_, err := Parse(profile)
	return err
}

// Parse accepts the strict JSON representation decoded with UseNumber.
func Parse(profile map[string]any) (*Profile, error) {
	if !only(profile, "schema", "id", "name", "version", "baud", "timeout_ms", "actions") {
		return nil, errors.New("串口驱动含未知字段或空值")
	}
	if integer(profile["schema"]) != 1 {
		return nil, errors.New("串口驱动 schema 应为整数 1")
	}
	p := &Profile{
		ID: text(profile["id"]), Name: text(profile["name"]), Version: text(profile["version"]),
		Baud: integer(profile["baud"]), TimeoutMS: integer(profile["timeout_ms"]),
	}
	if !ValidID(p.ID) {
		return nil, errors.New("驱动 id 须以小写字母开头，只含小写字母、数字和短横线，最多 48 个字符")
	}
	if !printable(p.Name, 64) {
		return nil, errors.New("驱动 name 应为 1 至 64 个可见字符，首尾无空格")
	}
	if !version.MatchString(p.Version) {
		return nil, errors.New("驱动 version 须以英文字母或数字开头，只含字母、数字和 ._+-，最多 32 个字符")
	}
	switch p.Baud {
	case 1200, 2400, 4800, 9600, 19200, 38400, 57600, 115200, 230400, 460800, 921600:
	default:
		return nil, errors.New("不支持此 baud，请选择常用串口波特率，如 9600 或 115200")
	}
	if p.TimeoutMS < 200 || p.TimeoutMS > 10000 {
		return nil, errors.New("timeout_ms 应为 200 至 10000 的整数")
	}
	items, ok := profile["actions"].([]any)
	if !ok || len(items) < 1 || len(items) > 32 {
		return nil, errors.New("actions 应包含 1 至 32 个动作")
	}
	seen := make(map[string]bool)
	for i, item := range items {
		m, _ := item.(map[string]any)
		a, err := parseAction(m)
		if err != nil {
			return nil, fmt.Errorf("第 %d 个动作，%w", i+1, err)
		}
		if seen[a.ID] {
			return nil, fmt.Errorf("第 %d 个动作的 id 重复", i+1)
		}
		seen[a.ID] = true
		p.Actions = append(p.Actions, a)
	}
	return p, nil
}

func parseAction(m map[string]any) (Action, error) {
	var a Action
	if m == nil || !only(m, "id", "label", "format", "send", "expect", "unit") {
		return a, errors.New("应为动作对象且不含未知字段或空值")
	}
	a = Action{
		ID: text(m["id"]), Label: text(m["label"]), Unit: text(m["unit"]),
		format: text(m["format"]), send: text(m["send"]), expect: text(m["expect"]),
	}
	if !ValidActionID(a.ID) {
		return a, errors.New("动作 id 应遵循驱动 id 规则，不能使用 flash 或 driver")
	}
	if !ValidActionLabel(a.Label) {
		return a, errors.New("label 应为 1 至 64 个可见字符，首尾无空格")
	}
	if a.format != "text" && a.format != "hex" {
		return a, errors.New("format 仅支持 text 或 hex")
	}
	// Check the longest possible decimal slot and address at import time.
	if _, err := expand(a.format, a.send, 255, 255, false); err != nil {
		return a, fmt.Errorf("send %w", err)
	}
	frame, err := expand(a.format, a.expect, 255, 255, true)
	if err != nil {
		return a, fmt.Errorf("expect %w", err)
	}
	if frame.suffix != nil {
		if !ValidCustomActionID(a.ID) {
			return a, errors.New("标准板控动作不能读取 {value}")
		}
		if !printable(a.Unit, 16) {
			return a, errors.New("读取 {value} 时需要 1 至 16 个可见字符的单位 unit")
		}
	} else if _, supplied := m["unit"]; supplied {
		return a, errors.New("只有读取 {value} 时才可提供单位 unit")
	}
	return a, nil
}
