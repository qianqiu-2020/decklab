// Package stationboard compiles administrator-owned board bindings. Only the
// action name and board identity may come from a caller.
package stationboard

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/redfish"
	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/spacemitbmc"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/strictjson"
)

type object = map[string]any

var (
	invalid = errors.New("invalid board control configuration")
	name    = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.-]{0,79}$")
	com     = regexp.MustCompile("(?i)^COM[1-9][0-9]*$")
	actions = []string{"power-on", "power-off", "reset", "enter-download", "wake"}
)

type Driver struct {
	ID            string
	Argv, Actions []string
}

type Control struct {
	Provider, Credentials, Resource string
	AllowAgent, Exclusive           bool
	Timeout                         time.Duration
	BMC                             *spacemitbmc.Target
	Redfish                         *redfish.Target
	Driver                          *Driver
	Profile                         *serialdriver.Profile
	ProfileRevision                 string
	Controller, Port                string
	Slot, Unit                      int
	Framing                         stationuart.CaptureRequest
	Energized                       bool
	Argv                            []string
}

type Book struct {
	Routes  map[string]map[string]*Control
	Targets map[string]*Control
	Ports   []string
	buses   []busBinding
}

func only(m object, fields ...string) bool {
	for k, v := range m {
		if v == nil || !slices.Contains(fields, k) {
			return false
		}
	}
	return m != nil
}
func str(m object, k string) string   { v, _ := m[k].(string); return v }
func boolean(m object, k string) bool { _, ok := m[k].(bool); _, has := m[k]; return !has || ok }
func integer(m object, k string, def, lo, hi int) int {
	v, ok := m[k]
	if !ok {
		return def
	}
	var n int
	switch x := v.(type) {
	case json.Number:
		i, e := strconv.Atoi(x.String())
		if e != nil {
			return -1
		}
		n = i
	case int:
		n = x
	default:
		return -1
	}
	if n < lo || n > hi {
		return -1
	}
	return n
}
func list(v any, allowed []string) []string {
	raw, ok := v.([]any)
	if !ok || len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		s, ok := v.(string)
		if !ok || allowed != nil && (!slices.Contains(allowed, s) || slices.Contains(out, s)) {
			return nil
		}
		out = append(out, s)
	}
	return out
}
func absolute(path string) bool { return filepath.IsAbs(path) && !strings.ContainsRune(path, 0) }
func argv(v any, command bool) []string {
	a := list(v, nil)
	if len(a) == 0 || len(a) > 64 || !absolute(a[0]) {
		return nil
	}
	for i, arg := range a {
		if strings.ContainsRune(arg, 0) || utf8.RuneCountInString(arg) > 4096 || command && len(arg) > 4096 {
			return nil
		}
		if command {
			stripped := strings.NewReplacer("{{", "", "}}", "").Replace(arg)
			if i > 0 {
				stripped = strings.NewReplacer("{serial}", "", "{device}", "", "{port}", "").Replace(stripped)
			}
			if strings.ContainsAny(stripped, "{}") {
				return nil
			}
		}
	}
	return a
}
func (c *Control) Expand(serial, device, port string) ([]string, error) {
	values := strings.NewReplacer("{{", "{", "}}", "}", "{serial}", serial, "{device}", device, "{port}", port)
	out := make([]string, len(c.Argv))
	for i, arg := range c.Argv {
		plain := strings.NewReplacer("{{", "", "}}", "").Replace(arg)
		if device == "" && strings.Contains(plain, "{device}") || port == "" && strings.Contains(plain, "{port}") {
			return nil, errors.New("configured helper requires a current serial attachment")
		}
		out[i] = values.Replace(arg)
	}
	return out, nil
}

func ParseManifest(data []byte, target string) (*Driver, error) {
	if len(data) > 16384 || !utf8.Valid(data) {
		return nil, invalid
	}
	v, err := strictjson.Decode(bytes.TrimPrefix(data, []byte("\ufeff")))
	m, _ := v.(object)
	if err != nil || !only(m, "id", "protocol", "platforms", "argv", "actions") || m["protocol"] != json.Number("1") || !slices.Contains(list(m["platforms"], []string{"linux", "windows", "darwin"}), target) {
		return nil, invalid
	}
	d := &Driver{ID: str(m, "id"), Argv: argv(m["argv"], false), Actions: list(m["actions"], actions)}
	if !name.MatchString(d.ID) || d.Argv == nil || d.Actions == nil {
		return nil, invalid
	}
	return d, nil
}
func readDriver(path string) (*Driver, error) {
	if !absolute(path) || len(path) > 4096 {
		return nil, invalid
	}
	fi, e := os.Stat(path)
	if e != nil || !fi.Mode().IsRegular() || fi.Size() > 16384 {
		return nil, invalid
	}
	data, e := readManifest(path)
	if e != nil {
		return nil, invalid
	}
	return ParseManifest(data, runtime.GOOS)
}

// ExternalProgramIsDirectory checks an explicit settings edit. A program on
// a volume that is not mounted yet may still be imported.
func ExternalProgramIsDirectory(doc object) bool {
	for _, row := range stationconfig.ObjectAt(doc, "boards") {
		board, _ := row.(object)
		control := stationconfig.ObjectAt(board, "control")
		if str(control, "provider") != "external" {
			continue
		}
		driver, err := readDriver(str(control, "manifest"))
		if err != nil {
			continue // the normal hardware validation handles invalid manifests
		}
		if info, err := os.Stat(driver.Argv[0]); err == nil && info.IsDir() {
			return true
		}
	}
	return false
}

func validPort(port string) bool {
	return utf8.RuneCountInString(port) <= 512 && !strings.ContainsFunc(port, func(ch rune) bool { return ch < 32 }) && (strings.HasPrefix(port, "/") || com.MatchString(port))
}

func parseControl(m object, serial string) (*Control, []string, error) {
	c := &Control{Provider: str(m, "provider"), AllowAgent: m["allow_agent"] == true}
	if !boolean(m, "allow_agent") {
		return nil, nil, invalid
	}
	def, limit := 30, 3600
	var names []string
	switch c.Provider {
	case "redfish", "bmc":
		addr := str(m, "url")
		origin := strings.TrimSuffix(addr, "/")
		u, e := url.Parse(origin)
		if e != nil || len(addr) > 2048 || strings.ContainsFunc(addr, unicode.IsSpace) {
			return nil, nil, invalid
		}
		if p := u.Port(); p != "" {
			n, e := strconv.Atoi(p)
			if e != nil || n < 1 || n > 65535 {
				return nil, nil, invalid
			}
		}
		c.Credentials = str(m, "credentials_file")
		ca, ok := m["ca_file"].(string)
		if !absolute(c.Credentials) || !ok && m["ca_file"] != nil || ca != "" && !absolute(ca) {
			return nil, nil, invalid
		}
		names = list(m["actions"], actions[:4])
		if c.Provider == "bmc" {
			if !only(m, "provider", "url", "board", "module_index", "usb_port", "credentials_file", "actions", "timeout", "allow_agent", "ca_file", "observe_only") || !boolean(m, "observe_only") {
				return nil, nil, invalid
			}
			t := spacemitbmc.Target{Origin: origin, Board: str(m, "board"), ModuleIndex: integer(m, "module_index", -1, 0, 65535), USBPort: str(m, "usb_port"), CAFile: ca, TimeoutMS: 1000}
			if m["observe_only"] == true {
				a, ok := m["actions"].([]any)
				if c.AllowAgent || m["actions"] != nil && (!ok || len(a) > 0) || !stationuart.UsableSerial(serial) || strings.TrimSpace(serial) != serial {
					return nil, nil, invalid
				}
				t.ExpectedSerial = serial
			} else if names == nil {
				return nil, nil, invalid
			}
			// Reuse transport validators without opening the credential file.
			t.Username, t.Password = "x", "x"
			if !t.ValidObservation() {
				return nil, nil, invalid
			}
			t.Username, t.Password = "", ""
			c.BMC = &t
			c.Resource = digest("bmc:", stationconfig.ASCIIJSON([]any{strings.ToLower(origin), t.Board, t.ModuleIndex, t.USBPort}))
		} else {
			def, limit = 15, 60
			if !parseRedfish(c, m, origin, ca, names) {
				return nil, nil, invalid
			}
		}
	case "external":
		if !only(m, "provider", "manifest", "controller", "slot", "port", "actions", "timeout", "allow_agent") {
			return nil, nil, invalid
		}
		d, e := readDriver(str(m, "manifest"))
		if e != nil {
			return nil, nil, e
		}
		c.Driver, c.Controller, c.Slot = d, str(m, "controller"), integer(m, "slot", -1, 0, 65536)
		c.Port = str(m, "port")
		names = list(m["actions"], d.Actions)
		if names == nil || !name.MatchString(c.Controller) || c.Slot < 0 || m["port"] != nil && m["port"] != "" && !validPort(c.Port) {
			return nil, nil, invalid
		}
	case "serial-relay":
		def, limit = 5, 120
		if !only(m, "provider", "port", "unit", "slot", "serial", "actions", "timeout", "allow_agent") {
			return nil, nil, invalid
		}
		c.Port, c.Unit, c.Slot = str(m, "port"), integer(m, "unit", 1, 1, 247), integer(m, "slot", -1, 1, 65536)
		f := stationconfig.ObjectAt(m, "serial")
		if m["serial"] == nil {
			f = object{}
		}
		if !validPort(c.Port) || c.Unit < 1 || c.Slot < 1 || !only(f, "baud", "parity", "stop_bits") {
			return nil, nil, invalid
		}
		p := str(f, "parity")
		if f["parity"] == nil {
			p = "N"
		}
		c.Framing = stationuart.CaptureRequest{Path: c.Port, Baud: integer(f, "baud", 9600, 50, 4000000), Parity: p, StopBits: integer(f, "stop_bits", 1, 1, 2), DataBits: 8, Flow: "none"}
		if c.Framing.Baud < 0 || c.Framing.StopBits < 0 || p != "N" && p != "O" && p != "E" {
			return nil, nil, invalid
		}
		for k, v := range stationconfig.ObjectAt(m, "actions") {
			if _, ok := v.(bool); !ok || !slices.Contains(actions[:4], k) {
				return nil, nil, invalid
			}
			names = append(names, k)
		}
		if names == nil {
			return nil, nil, invalid
		}
	default:
		return nil, nil, invalid
	}
	seconds := integer(m, "timeout", def, 1, limit)
	if seconds < 1 {
		return nil, nil, invalid
	}
	c.Timeout = time.Duration(seconds) * time.Second
	if c.BMC != nil {
		c.BMC.TimeoutMS = seconds * 1000
	}
	if c.Redfish != nil {
		c.Redfish.Timeout = seconds
	}
	return c, names, nil
}
