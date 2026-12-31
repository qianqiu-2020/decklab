// Package stationlink hosts local channel adapters. Only the collector reads
// their configuration and starts processes. Callers choose a listed action,
// never an executable, endpoint, or command line.
package stationlink

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/stationusb"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

// Spec is a validated local binding. Keep argv and the driver timeout private.
type Spec struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Type        string   `json:"type"`
	Protocol    string   `json:"protocol"`
	Resource    string   `json:"resource"`
	Mode        string   `json:"mode"`
	BoardPolicy string   `json:"board_policy"`
	Binding     string   `json:"binding"`
	Serial      string   `json:"serial,omitempty"`
	Display     string   `json:"display"`
	Conflicts   []string `json:"conflicts"`
	AllowAgent  bool     `json:"allow_agent"`
	Actions     []Action `json:"actions"`
	Revision    string   `json:"revision"`
	PortMode    bool     `json:"-"` // Set only by the collector for a manual port binding.
	argv        []string
	program     os.FileInfo
	timeout     time.Duration
}

type Identity struct {
	Resource   string `json:"resource"`
	Generation string `json:"generation"`
	Serial     string `json:"serial,omitempty"`
	USBPath    string `json:"usb_path,omitempty"`
}

type Action struct {
	ID     string           `json:"id"`
	Label  string           `json:"label"`
	Params map[string]Param `json:"params"`
}

// Param only permits bounded integers, booleans and enumerated strings.
type Param struct {
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Min      *int64   `json:"min,omitempty"`
	Max      *int64   `json:"max,omitempty"`
	Enum     []string `json:"enum,omitempty"`
}

var (
	ErrConfig    = errors.New("invalid channel driver configuration")
	ErrParams    = errors.New("unknown channel action or invalid parameters")
	name         = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")
	resource     = regexp.MustCompile("^[a-z0-9][a-z0-9_.:-]{0,95}$")
	opaque       = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")
	requestKey   = regexp.MustCompile("^[A-Za-z0-9_-]{8,100}$")
	builtins     = []string{"serial", "adb", "ssh", "flash", "control", "desktop"}
	privateField = regexp.MustCompile(`(^|[-_])(command|argv|shell|stdout|stderr|raw|token|password|secret|cookie|credentials?|authorization|api[-_]?key|private[-_]?key)([-_]|$)`)
)

// Load reads only the path supplied by the local administrator. Reading or
// listing the configuration never launches a driver or probes hardware.
func Load(path string) ([]Spec, error) {
	if path == "" {
		return nil, nil
	}
	if !filepath.IsAbs(path) || runtime.GOOS == "windows" && strings.HasPrefix(filepath.Clean(path), `\\`) ||
		runtime.GOOS != "windows" && !stationowner.OwnsSettings(path) {
		return nil, ErrConfig
	}
	raw, err := stationowner.ReadPrivate(path, 512<<10)
	if err != nil {
		return nil, ErrConfig
	}
	value, err := strictjson.Decode(raw)
	doc, _ := value.(object)
	rows, ok := doc["channels"].([]any)
	if err != nil || len(doc) != 2 || doc["version"] != json.Number("1") || !ok || len(rows) > 128 {
		return nil, ErrConfig
	}
	ids := make(map[string]string)
	resources := make(map[string]Spec)
	aliases := make(map[string][]string)
	conflicts := make(map[string]map[string]bool)
	specs := make([]Spec, 0, len(rows))
	for i, row := range rows {
		m, _ := row.(object)
		s, valid := parseSpec(m)
		if !valid || ids[s.ID] != "" || slices.Contains(builtins, s.ID) {
			return nil, fmt.Errorf("%w (channel %d)", ErrConfig, i+1)
		}
		if prev, found := resources[s.Resource]; found && (prev.Mode != s.Mode || prev.BoardPolicy != s.BoardPolicy ||
			prev.Binding != s.Binding || prev.Serial != s.Serial) {
			return nil, fmt.Errorf("%w (inconsistent resource policy at channel %d)", ErrConfig, i+1)
		}
		ids[s.ID], resources[s.Resource] = s.Resource, s
		aliases[s.Resource] = append(aliases[s.Resource], s.ID)
		conflicts[s.Resource] = map[string]bool{}
		specs = append(specs, s)
	}
	// Resolve edges at the resource level. A conflict listed on just one
	// protocol must apply to all aliases, in both directions.
	for _, s := range specs {
		for _, id := range s.Conflicts {
			if slices.Contains(builtins, id) {
				conflicts[s.Resource][id] = true
				continue
			}
			other := ids[id]
			if other == "" || other == s.Resource {
				return nil, fmt.Errorf("%w (invalid channel conflict)", ErrConfig)
			}
			for _, target := range aliases[other] {
				conflicts[s.Resource][target] = true
			}
			for _, source := range aliases[s.Resource] {
				conflicts[other][source] = true
			}
		}
	}
	for i := range specs {
		s := &specs[i]
		s.Conflicts = slices.Sorted(maps.Keys(conflicts[s.Resource]))
		if s.Conflicts == nil {
			s.Conflicts = []string{}
		}
		s.Revision = stationconfig.Digest(object{"source": s.Revision, "conflicts": s.Conflicts})
	}
	return specs, nil
}

func only(m object, keys ...string) bool {
	for key, v := range m {
		if v == nil || !slices.Contains(keys, key) {
			return false
		}
	}
	return m != nil
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

func public(s string, size int) bool {
	return s != "" && len(s) <= 4*size && utf8.ValidString(s) && utf8.RuneCountInString(s) <= size &&
		strings.TrimSpace(s) == s && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) &&
		!stationshell.SensitiveLogLine(s)
}

func validSerial(s string) bool {
	return !strings.HasPrefix(s, "@port:") && stationuart.UsableSerial(s) && public(s, 100)
}

func parseSpec(m object) (Spec, bool) {
	s := Spec{
		ID: text(m["id"]), Label: text(m["label"]), Type: text(m["type"]), Protocol: text(m["protocol"]),
		Resource: text(m["resource"]), Mode: text(m["mode"]), BoardPolicy: text(m["board_policy"]),
		Binding: text(m["binding"]), Serial: text(m["serial"]), Display: text(m["display"]),
		Conflicts: []string{}, AllowAgent: m["allow_agent"] == true, timeout: 3 * time.Second,
	}
	if !only(m, "id", "label", "type", "protocol", "resource", "mode", "board_policy", "binding", "serial", "display",
		"conflicts", "allow_agent", "actions", "argv", "timeout_ms") ||
		!name.MatchString(s.ID) || !public(s.Label, 64) || !name.MatchString(s.Type) || !name.MatchString(s.Protocol) ||
		!resource.MatchString(s.Resource) || !public(s.Resource, 96) || slices.Contains(builtins, s.Resource) || stationusb.ValidPath(s.Resource) ||
		s.Mode != "exclusive" && s.Mode != "shared" || s.BoardPolicy != "respect" && s.BoardPolicy != "independent" ||
		s.Display != "device" && s.Display != "station" {
		return Spec{}, false
	}
	if _, ok := m["allow_agent"].(bool); !ok && m["allow_agent"] != nil {
		return Spec{}, false
	}
	switch s.Binding {
	case "manual":
		if _, ok := m["serial"].(string); !ok && m["serial"] != nil || s.Serial != "" && !validSerial(s.Serial) {
			return Spec{}, false
		}
	case "standalone", "auto":
		if m["serial"] != nil || s.Binding == "standalone" && (s.Display != "station" || s.BoardPolicy != "independent") {
			return Spec{}, false
		}
	default:
		return Spec{}, false
	}
	if v := m["timeout_ms"]; v != nil {
		n, ok := integer(v)
		if !ok || n < 100 || n > 60_000 {
			return Spec{}, false
		}
		s.timeout = time.Duration(n) * time.Millisecond
	}
	raw, ok := m["argv"].([]any)
	if !ok || len(raw) < 1 || len(raw) > 64 {
		return Spec{}, false
	}
	for _, v := range raw {
		a, ok := v.(string)
		if !ok || len(a) > 4096 || strings.ContainsAny(a, "\x00\r\n") {
			return Spec{}, false
		}
		s.argv = append(s.argv, a)
	}
	if s.program = trustedProgram(s.argv[0]); s.program == nil {
		return Spec{}, false
	}
	if v := m["conflicts"]; v != nil {
		conflicts, ok := v.([]any)
		if !ok || len(conflicts) > 134 {
			return Spec{}, false
		}
		for _, v := range conflicts {
			id := text(v)
			if !name.MatchString(id) || slices.Contains(s.Conflicts, id) {
				return Spec{}, false
			}
			s.Conflicts = append(s.Conflicts, id)
		}
	}
	rows, ok := m["actions"].([]any)
	if !ok || len(rows) == 0 || len(rows) > 64 {
		return Spec{}, false
	}
	seen := map[string]bool{}
	for _, row := range rows {
		a, valid := parseAction(row)
		if !valid || seen[a.ID] {
			return Spec{}, false
		}
		s.Actions = append(s.Actions, a)
		seen[a.ID] = true
	}
	s.Revision = stationconfig.Digest(m)
	return s, true
}

func trustedProgram(path string) os.FileInfo {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || runtime.GOOS == "windows" &&
		(!strings.EqualFold(filepath.Ext(path), ".exe") || strings.HasPrefix(path, `\\`)) {
		return nil
	}
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || runtime.GOOS != "windows" &&
		(fi.Mode().Perm()&0022 != 0 || fi.Mode().Perm()&0111 == 0 || fi.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0) {
		return nil
	}
	return fi
}

func parseAction(v any) (Action, bool) {
	m, _ := v.(object)
	a := Action{ID: text(m["id"]), Label: text(m["label"]), Params: map[string]Param{}}
	if !only(m, "id", "label", "params") || !name.MatchString(a.ID) || !public(a.Label, 64) {
		return Action{}, false
	}
	params, ok := m["params"].(object)
	if !ok && m["params"] != nil || len(params) > 16 {
		return Action{}, false
	}
	for k, v := range params {
		p, valid := parseParam(v)
		if !name.MatchString(k) || !public(k, 48) || privateField.MatchString(k) || !valid {
			return Action{}, false
		}
		a.Params[k] = p
	}
	return a, true
}

func parseParam(v any) (Param, bool) {
	m, _ := v.(object)
	p := Param{Type: text(m["type"]), Required: m["required"] == true}
	if _, ok := m["required"].(bool); !ok && m["required"] != nil {
		return Param{}, false
	}
	switch p.Type {
	case "integer":
		minimum, lo := integer(m["min"])
		maximum, hi := integer(m["max"])
		if !only(m, "type", "required", "min", "max") || !lo || !hi || minimum > maximum {
			return Param{}, false
		}
		p.Min, p.Max = &minimum, &maximum
	case "boolean":
		if !only(m, "type", "required") {
			return Param{}, false
		}
	case "string":
		values, ok := m["enum"].([]any)
		if !only(m, "type", "required", "enum") || !ok || len(values) == 0 || len(values) > 32 {
			return Param{}, false
		}
		for _, v := range values {
			s := text(v)
			if !opaque.MatchString(s) || !public(s, 128) || slices.Contains(p.Enum, s) {
				return Param{}, false
			}
			p.Enum = append(p.Enum, s)
		}
	default:
		return Param{}, false
	}
	return p, true
}

const maxInteger = 1<<53 - 1

func integer(v any) (int64, bool) {
	var n int64
	switch x := v.(type) {
	case json.Number:
		var err error
		if n, err = x.Int64(); err != nil {
			return 0, false
		}
	case int:
		n = int64(x)
	case int64:
		n = x
	case float64:
		if math.Trunc(x) != x || x < -maxInteger || x > maxInteger {
			return 0, false
		}
		n = int64(x)
	default:
		return 0, false
	}
	return n, n >= -maxInteger && n <= maxInteger
}

func (p Param) accepts(v any) bool {
	switch p.Type {
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		n, ok := integer(v)
		return ok && p.Min != nil && p.Max != nil && n >= *p.Min && n <= *p.Max
	case "string":
		return slices.Contains(p.Enum, text(v))
	}
	return false
}

func (s Spec) Validate(action string, params map[string]any) error {
	for _, a := range s.Actions {
		if a.ID != action {
			continue
		}
		for k, v := range params {
			if !a.Params[k].accepts(v) {
				return ErrParams
			}
		}
		for k, p := range a.Params {
			if p.Required && params[k] == nil {
				return ErrParams
			}
		}
		return nil
	}
	return ErrParams
}
