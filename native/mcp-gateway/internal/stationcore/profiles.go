//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/strictjson"
)

// Profiles are immutable. Login data never appears in inventory, diagnostics
// or configuration errors, including errors from a malformed environment.
type credentials struct {
	user, password string
	override       bool
}
type profile struct {
	name           string
	line           Settings
	ending         string
	probe, command string
	automatic      bool
	console, ssh   credentials
	consoleSource  string
}
type Profiles struct {
	named       map[string]profile
	fallback    string
	board, port map[string]string
	logins      map[string]map[string]credentials
}

var (
	badProfile = errors.New("invalid console profile or login settings")
	osFamily   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
)

func validAccount(c credentials) bool {
	return c.user != "" && !strings.HasPrefix(c.user, "-") && !strings.ContainsAny(c.user, "@\x00") && !strings.ContainsFunc(c.user, unicode.IsSpace) && !strings.ContainsAny(c.password, "\x00\r\n")
}
func (p profile) valid() bool {
	valid := p.line.Baud >= 50 && p.line.Baud <= 4000000 && p.line.DataBits >= 5 && p.line.DataBits <= 8 && (p.line.StopBits == 1 || p.line.StopBits == 2) &&
		(p.line.Parity == "N" || p.line.Parity == "E" || p.line.Parity == "O") && (p.line.Flow == "none" || p.line.Flow == "rtscts" || p.line.Flow == "xonxoff")
	return valid && validAccount(p.console) && validAccount(p.ssh) && (p.probe == "linux" || !p.automatic) && validProbe(p.probe, p.command)
}
func validProbe(mode, cmd string) bool {
	if mode != "custom" {
		return (mode == "linux" || mode == "manual") && cmd == ""
	}
	return len(cmd) <= 16384 && strings.TrimSpace(cmd) != "" && !strings.ContainsFunc(cmd, func(r rune) bool { return r < 32 && r != '\n' && r != '\t' })
}
func defaultProfile(line Settings) profile {
	return profile{name: "default", line: line, probe: "linux", automatic: true, console: credentials{"root", "bianbu", false}, ssh: credentials{"root", "bianbu", false}}
}
func (p *profile) setEnding(s string) bool {
	end, ok := map[string]string{"auto": "", "cr": "\r", "lf": "\n", "crlf": "\r\n"}[s]
	p.ending = end
	return ok
}
func (p *profile) overlay(values object) error {
	if mode, _ := values["probe"].(string); mode == "manual" || mode == "custom" {
		p.automatic = false
	}
	for k, v := range values {
		s, ok := v.(string)
		switch k {
		case "serial":
			m, ok := v.(object)
			if !ok {
				return badProfile
			}
			for key, val := range m {
				switch key {
				case "baud", "data_bits", "stop_bits":
					n, ok := val.(json.Number)
					if !ok {
						return badProfile
					}
					number, e := strconv.Atoi(n.String())
					if e != nil {
						return badProfile
					}
					*map[string]*int{"baud": &p.line.Baud, "data_bits": &p.line.DataBits, "stop_bits": &p.line.StopBits}[key] = number
				case "parity", "flow_control":
					s, ok := val.(string)
					if !ok {
						return badProfile
					}
					if key == "parity" {
						p.line.Parity = s
					} else {
						p.line.Flow = s
					}
				default:
					return badProfile
				}
			}
		case "auto_configure_ssh":
			p.automatic, ok = v.(bool)
			if !ok {
				return badProfile
			}
		default:
			if !ok {
				return badProfile
			}
			switch k {
			case "newline":
				if !p.setEnding(s) {
					return badProfile
				}
			case "probe":
				p.probe = s
			case "probe_command":
				p.command = s
			case "console_user":
				p.console.user = s
				p.console.override = true
			case "console_password":
				p.console.password = s
				p.console.override = true
			case "ssh_user":
				p.ssh.user = s
				p.ssh.override = true
			case "ssh_password":
				p.ssh.password = s
				p.ssh.override = true
			default:
				return badProfile
			}
		}
	}
	if !p.valid() {
		return badProfile
	}
	return nil
}

func LoadProfiles() (*Profiles, error) {
	return loadProfiles(os.LookupEnv)
}
func loadProfiles(lookup func(string) (string, bool)) (*Profiles, error) {
	get := func(name, fallback string) string {
		if s, ok := lookup("DECKLAB_" + name); ok {
			return s
		}
		return fallback
	}
	n := func(name string, def int) int {
		v, _ := strconv.Atoi(strings.TrimSpace(get(name, strconv.Itoa(def))))
		return v
	}
	p := defaultProfile(Settings{n("BAUD", 115200), n("DATA_BITS", 8), n("STOP_BITS", 1), get("PARITY", "N"), get("FLOW_CONTROL", "none")})
	p.ssh.user, p.ssh.password = get("SSH_USER", p.ssh.user), get("SSH_PASSWORD", p.ssh.password)
	p.console.user, p.console.password = get("CONSOLE_USER", p.ssh.user), get("CONSOLE_PASSWORD", p.ssh.password)
	p.probe, p.command = get("PROBE", "linux"), get("PROBE_COMMAND", "")
	switch get("AUTO_CONFIGURE_SSH", strconv.FormatBool(p.probe == "linux")) {
	case "1", "true":
		p.automatic = true
	case "0", "false":
		p.automatic = false
	default:
		return nil, badProfile
	}
	if !p.setEnding(get("NEWLINE", "auto")) || !p.valid() {
		return nil, badProfile
	}
	raw := []byte("{}")
	if path := get("PROFILES", ""); path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, badProfile
		}
		defer f.Close()
		raw, err = io.ReadAll(io.LimitReader(f, 65537))
		if err != nil || len(raw) > 65536 || !utf8.Valid(raw) {
			return nil, badProfile
		}
	}
	return parseProfiles(p, raw)
}
func parseProfiles(base profile, raw []byte) (*Profiles, error) {
	doc, e := strictjson.Decode(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))
	m, ok := doc.(object)
	if e != nil || !ok {
		return nil, badProfile
	}
	b := &Profiles{map[string]profile{"default": base}, "default", map[string]string{}, map[string]string{}, map[string]map[string]credentials{}}
	for key, v := range m {
		if key == "default" {
			b.fallback, _ = v.(string)
			continue
		}
		items, ok := v.(object)
		if !ok {
			return nil, badProfile
		}
		switch key {
		case "profiles":
			for name, v := range items {
				p := base
				p.name = name
				values, ok := v.(object)
				if !ok || name == "" || utf8.RuneCountInString(name) > 64 || p.overlay(values) != nil {
					return nil, badProfile
				}
				b.named[name] = p
			}
		case "boards", "ports":
			targets := b.board
			if key == "ports" {
				targets = b.port
			}
			for id, v := range items {
				value, ok := v.(string)
				if id == "" || !ok {
					return nil, badProfile
				}
				targets[id] = value
			}
		case "login_defaults":
			for id, v := range items {
				fields, ok := v.(object)
				if !ok || !osFamily.MatchString(id) || len(fields) == 0 {
					return nil, badProfile
				}
				entries := map[string]credentials{}
				for _, kind := range []string{"console", "ssh"} {
					u, hasUser := fields[kind+"_user"]
					pw, hasPassword := fields[kind+"_password"]
					if !hasUser && !hasPassword {
						continue
					}
					user, ok := u.(string)
					password, good := pw.(string)
					c := credentials{user, password, true}
					if !ok || !good || !validAccount(c) {
						return nil, badProfile
					}
					entries[kind] = c
				}
				if len(entries)*2 != len(fields) {
					return nil, badProfile
				}
				b.logins[id] = entries
			}
		default:
			return nil, badProfile
		}
	}
	for _, targets := range []map[string]string{b.board, b.port, {"": b.fallback}} {
		for _, v := range targets {
			if _, ok := b.named[v]; !ok {
				return nil, badProfile
			}
		}
	}
	return b, nil
}
func (b *Profiles) resolve(serial, port string) profile {
	if b == nil {
		return defaultProfile(DefaultSettings())
	}
	name, source := b.board[serial], "board"
	if name == "" {
		name, source = b.port[port], "port"
	}
	if name == "" {
		return b.named[b.fallback]
	}
	p := b.named[name]
	if p.console.override {
		p.consoleSource = source
	}
	return p
}
func (b *Profiles) login(p profile, family string) profile {
	var defaults map[string]credentials
	if b != nil {
		defaults = b.logins[family]
	}
	if c, ok := defaults["ssh"]; ok && !p.ssh.override {
		p.ssh = c
	}
	// An explicitly bound board or port wins. Station-wide credentials
	// (including the fallback profile) only cover systems without a default.
	if p.consoleSource != "" {
		return p
	}
	if c, ok := defaults["console"]; ok {
		p.console, p.consoleSource = c, "os"
	} else {
		switch family {
		case "bianbu":
			p.console, p.consoleSource = credentials{user: "root", password: "bianbu"}, "builtin"
		case "debian":
			p.console, p.consoleSource = credentials{user: "root", password: "debian"}, "builtin"
		default:
			p.consoleSource = "station"
		}
	}
	return p
}

// LoadEnvironment only runs during process setup. Never print raw values in a
// configuration error, since nearby entries can contain board credentials.
func (o *Options) LoadEnvironment() error {
	return o.loadEnvironment(os.LookupEnv)
}
func (o *Options) loadEnvironment(lookup func(string) (string, bool)) error {
	if raw, ok := lookup("DECKLAB_SERIAL_EXCLUDE_PORTS"); ok {
		ports, err := stationsettings.SerialExclusions(raw)
		if err != nil {
			return err
		}
		o.ExcludedSerial = ports
	}
	o.ImageBrowse, _ = lookup("DECKLAB_IMAGE_INTERNAL_BROWSE")
	o.ImageDownload, _ = lookup("DECKLAB_IMAGE_INTERNAL_DOWNLOAD")
	o.K3USBSpeed, _ = lookup("DECKLAB_FLASH_K3_USB_SPEED")
	o.USB2Ports, _ = lookup("DECKLAB_FLASH_USB2_PORTS")
	acceleration, _ := lookup("DECKLAB_IMAGE_RAPIDGZIP")
	o.RapidGzip = acceleration == "1"
	var idle int
	for _, v := range []struct {
		name     string
		dest     *int
		min, max int
	}{
		{"DECKLAB_SCROLLBACK", &o.Scrollback, 4096, 16 << 20},
		{"DECKLAB_SSH_LIMIT", &o.TerminalLimit, 1, 128},
		{"DECKLAB_SSH_IDLE", &idle, 60, 86400},
	} {
		raw, ok := lookup(v.name)
		if !ok {
			continue
		}
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || n < uint64(v.min) || n > uint64(v.max) {
			return errors.New("invalid setting: " + v.name)
		}
		*v.dest = int(n)
	}
	if idle != 0 {
		o.TerminalIdle = time.Duration(idle) * time.Second
	}
	limits, err := stationartifact.Environment(lookup)
	if err != nil {
		return err
	}
	o.Artifacts = limits
	p, err := loadProfiles(lookup)
	if err == nil {
		o.Profiles = p
	}
	return err
}
