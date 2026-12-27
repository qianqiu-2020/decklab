package stationboard

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationuart"
)

func readManifest(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 16385))
}

// PortKey coalesces COM aliases and multiple names for one character device.
func PortKey(port string) string {
	if com.MatchString(port) {
		return strings.ToUpper(port)
	}
	if runtime.GOOS == "darwin" {
		if real, err := filepath.EvalSymlinks(port); err == nil {
			port = real
		}
		// The two device nodes have different rdev numbers but share a UART.
		if suffix, ok := strings.CutPrefix(port, "/dev/tty."); ok {
			port = "/dev/cu." + suffix
		}
	}
	if key := characterKey(port); key != "" {
		return key
	}
	if real, err := filepath.EvalSymlinks(port); err == nil {
		return real
	}
	return filepath.Clean(port)
}
func (c *Control) Bus() string {
	if c.Port != "" {
		return PortKey(c.Port)
	}
	return "external:" + c.Driver.ID + ":" + c.Controller
}

func Validate(doc object) error { _, err := Compile(doc); return err }

func Compile(doc object) (*Book, error) {
	b := &Book{Routes: map[string]map[string]*Control{}, Targets: map[string]*Control{}}
	boards := stationconfig.ObjectAt(doc, "boards")
	if _, ok := doc["boards"]; ok && boards == nil {
		return nil, invalid
	}
	type endpoint struct {
		origin, id string
		index      int
	}
	seen := map[endpoint]bool{}
	resources, processors := map[string]bool{}, map[string]bool{}
	for serial, v := range boards {
		row, ok := v.(object)
		if !ok || serial == "" || len(serial) > 100 {
			return nil, invalid
		}
		routes := map[string]*Control{}
		b.Routes[serial] = routes
		m := stationconfig.ObjectAt(row, "control")
		esp := m["provider"] == "esphome-board"
		if _, set := row["control"]; set && !esp {
			c, names, e := parseControl(m, serial)
			if e != nil {
				return nil, e
			}
			if t := c.BMC; t != nil {
				key := endpoint{origin: strings.ToLower(t.Origin), index: t.ModuleIndex}
				observe := t.ExpectedSerial != ""
				if prev, found := seen[key]; found && (prev || observe) {
					return nil, errors.New("duplicate observation-only BMC module mapping")
				}
				seen[key] = observe
				b.Targets[serial] = c
				if observe && len(row) > 1 {
					return nil, invalid
				}
			}
			if t := c.Redfish; t != nil {
				key := endpoint{origin: strings.ToLower(t.Origin), id: t.SystemID}
				asset := strings.ToLower(t.ProcessorSerialNumber)
				if seen[key] || resources[c.Resource] || asset != "" && processors[asset] {
					return nil, errors.New("duplicate Redfish system or processor mapping")
				}
				seen[key], resources[c.Resource], processors[asset] = true, true, true
				b.Targets[serial] = c
			}
			if c.Port != "" {
				b.Ports = append(b.Ports, c.Port)
			}
			for _, a := range names {
				route := *c
				route.Energized = stationconfig.ObjectAt(m, "actions")[a] == true
				routes[a] = &route
			}
		}
		for a, v := range row {
			if a == "control" {
				continue
			}
			cmd, _ := v.(object)
			if !slices.Contains(actions, a) && a != "flash" || routes[a] != nil || esp && esphomeboard.Supports(a, integer(m, "slot", -1, 0, 3)) || !only(cmd, "argv", "timeout", "allow_agent", "exclusive_serial") || !boolean(cmd, "allow_agent") || !boolean(cmd, "exclusive_serial") {
				return nil, invalid
			}
			args, seconds := argv(cmd["argv"], true), integer(cmd, "timeout", 60, 1, 3600)
			if args == nil || seconds < 1 {
				return nil, invalid
			}
			routes[a] = &Control{Provider: "command", Argv: args, Timeout: time.Duration(seconds) * time.Second, AllowAgent: cmd["allow_agent"] == true, Exclusive: cmd["exclusive_serial"] == true}
		}
	}
	for _, entry := range stationconfig.ObjectAt(doc, "home_assistant") {
		cfg, _ := entry.(object)
		for _, v := range stationconfig.ObjectAt(cfg, "slots") {
			slot, _ := v.(object)
			serial := str(slot, "serial")
			if c := b.Targets[serial]; c != nil && c.BMC != nil && c.BMC.ExpectedSerial != "" && slot["suspended_on"] == nil {
				return nil, invalid
			}
			for action := range stationconfig.ObjectAt(slot, "entities") {
				if b.Routes[serial][action] != nil {
					return nil, errors.New("duplicate board control action")
				}
			}
		}
	}
	return b, b.CheckBuses()
}

// CheckBuses is repeated immediately before opening a dedicated control port.
// A symlink may have changed since the settings were accepted.
func (b *Book) CheckBuses() error {
	type binding struct {
		bus        string
		unit, slot int
	}
	slots := map[binding]bool{}
	frames := map[string]stationuart.CaptureRequest{}
	providers := map[string]string{}
	for _, routes := range b.Routes {
		for _, c := range routes {
			if c.Driver == nil && c.Provider != "serial-relay" {
				continue
			}
			key := c.Bus()
			slot := binding{key, c.Unit, c.Slot}
			if slots[slot] || providers[key] != "" && providers[key] != c.Provider {
				return errors.New("duplicate controller port or slot")
			}
			slots[slot] = true
			providers[key] = c.Provider
			frame := c.Framing
			frame.Path = ""
			if prev, found := frames[key]; found && frame != prev {
				return errors.New("inconsistent relay serial framing")
			}
			frames[key] = frame
			break
		}
	}
	return nil
}
