package stationboard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/serialdriver"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationuart"
)

var serialDevice = regexp.MustCompile("^/dev/(tty[A-Za-z._-][A-Za-z0-9._+-]*|cu\\.[A-Za-z0-9_][A-Za-z0-9_.+-]*|serial/by-(id|path)/[A-Za-z0-9_][A-Za-z0-9_.:+-]*|pts/(0|[1-9][0-9]*))$")

// DriverPortIdentity binds a driver action to the currently present adapter.
// Legacy relay requests keep their existing PortIdentity contract.
func DriverPortIdentity(port string) ([3]uint64, bool) {
	return stationuart.PortIdentity(port)
}

func validDriverDevice(port string) bool {
	if !serialDevice.MatchString(port) {
		return false
	}
	if runtime.GOOS == "darwin" && (strings.HasPrefix(port, "/dev/cu.") || strings.HasPrefix(port, "/dev/tty.")) {
		return stationuart.MacCallout(strings.ToLower(port))
	}
	return true
}

// Allow disconnected adapters. For an attached port, check both the name
// and the actual node without opening it. CheckBuses repeats this at dispatch.
func serialDriverPort(port string) bool {
	if com.MatchString(port) {
		// A Windows configuration can be edited offline on Unix. Never
		// interpret a relative file or link named COMn as a device there.
		if runtime.GOOS != "windows" {
			if _, err := os.Lstat(port); !errors.Is(err, os.ErrNotExist) {
				return false
			}
		}
		return len(port) <= 11 // COM and at most eight digits, as in stationuart.
	}
	if len(port) > 512 || len(filepath.Base(port)) > 255 || !validDriverDevice(port) {
		return false
	}
	if runtime.GOOS == "windows" {
		// Keep Unix bindings editable as disconnected ports. A by-path
		// name can contain colons, which Windows would parse as streams.
		// Dispatch still requires a live COM mapping.
		return true
	}
	info, err := os.Stat(port)
	if err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	target, err := filepath.EvalSymlinks(port)
	return err == nil && validDriverDevice(target)
}

// CheckSerialDrivers gives the settings editor the same wiring checks and
// field diagnostics as the collector. Disconnected ports can be compared
// by name. For live aliases, use the same bus identity as dispatch.
func CheckSerialDrivers(doc object, excluded ...string) error {
	rows, present := doc["serial_drivers"]
	if list, ok := rows.([]any); !present || ok && len(list) == 0 {
		return nil
	}
	book, err := Compile(doc)
	if err != nil || len(excluded) == 0 || len(book.Ports) == 0 {
		return err
	}
	ports := make(map[string]bool, len(book.Ports))
	for _, bus := range book.buses {
		// Older relays and external helpers retain their runtime guard.
		if bus.control.Profile != nil {
			ports[PortKey(bus.control.Port)] = true
		}
	}
	for _, port := range excluded {
		if ports[PortKey(port)] {
			return fmt.Errorf("串口驱动与排除串口 %s 冲突，请更换控制口或从排除列表移除该端口", port)
		}
	}
	return nil
}

func (b *Book) addSerialDrivers(doc object) error {
	raw, present := doc["serial_drivers"]
	if !present {
		return nil
	}
	items, ok := raw.([]any)
	if !ok {
		return errors.New("serial_drivers 应为串口驱动接线列表")
	}
	type driverKey struct{ serial, id string }
	seen := map[driverKey]bool{}
	for i, value := range items {
		row, _ := value.(object)
		serial, c, err := parseSerialDriver(row)
		if err != nil {
			return fmt.Errorf("第 %d 条串口驱动接线，%w", i+1, err)
		}
		if c == nil { // A disabled draft does not reserve a port or an action.
			continue
		}
		id := driverKey{serial, c.Profile.ID}
		if seen[id] {
			return fmt.Errorf("第 %d 条串口驱动接线与本板已有的驱动 id 重复", i+1)
		}
		seen[id] = true
		if t := b.Targets[serial]; t != nil && t.BMC != nil && t.BMC.ExpectedSerial != "" {
			return fmt.Errorf("第 %d 条串口驱动接线不能控制仅供观察的板卡", i+1)
		}
		legacy := stationconfig.ObjectAt(doc, "boards", serial, "control")
		routes := b.Routes[serial]
		if routes == nil {
			routes = map[string]*Control{}
			b.Routes[serial] = routes
		}
		bus := busBinding{control: c, profile: stationconfig.Digest(row["profile"])}
		for _, action := range c.Profile.Actions {
			if routes[action.ID] != nil || legacy["provider"] == "esphome-board" && esphomeboard.Supports(action.ID, integer(legacy, "slot", -1, 0, 3)) {
				return fmt.Errorf("第 %d 条串口驱动接线与本板已有的动作 %s 重复", i+1, action.ID)
			}
			// Distinct numeric addresses can still generate identical commands
			// if a template omits a field or concatenates variable-length fields.
			x, err := c.Profile.Prepare(action.ID, c.Slot, c.Unit)
			if err != nil {
				return fmt.Errorf("第 %d 条串口驱动接线，%w", i+1, err)
			}
			bus.frames = append(bus.frames, string(x.Send))
			routes[action.ID] = c
		}
		b.buses = append(b.buses, bus)
		b.Ports = append(b.Ports, c.Port)
	}
	return nil
}

func parseSerialDriver(row object) (string, *Control, error) {
	if !only(row, "serial", "port", "slot", "unit", "enabled", "allow_agent", "profile") {
		return "", nil, errors.New("应为接线对象且不含未知字段或空值")
	}
	enabled, ok := row["enabled"].(bool)
	allow, valid := row["allow_agent"].(bool)
	if !ok || !valid {
		return "", nil, errors.New("enabled 和 allow_agent 须为布尔值")
	}
	serial, ok := row["serial"].(string)
	if !ok || (enabled || serial != "") && (!stationuart.UsableSerial(serial) || strings.TrimSpace(serial) != serial) {
		return "", nil, errors.New("请选择有效的板号")
	}
	port, ok := row["port"].(string)
	if runtime.GOOS == "darwin" {
		// The capture layer requires the callout path even when the user
		// supplied the corresponding dial-in name. Keep the saved row intact.
		port = macCalloutPath(port)
	}
	if !ok || (enabled || port != "") && !serialDriverPort(port) {
		return "", nil, errors.New("请指定独立的控制串口，如 COM5 或 /dev/ttyUSB1")
	}
	slot, unit := integer(row, "slot", -1, 0, 255), integer(row, "unit", -1, 0, 255)
	if slot < 0 || unit < 0 {
		return "", nil, errors.New("槽位 slot 和设备地址 unit 均须为 0 至 255 的整数")
	}
	profile, err := serialdriver.Parse(stationconfig.ObjectAt(row, "profile"))
	if err != nil || !enabled {
		return "", nil, err
	}
	return serial, &Control{
		Provider: "serial-driver", Profile: profile, Port: port, Unit: unit, Slot: slot, AllowAgent: allow,
		ProfileRevision: stationconfig.Digest(row),
		Timeout:         time.Duration(profile.TimeoutMS) * time.Millisecond,
		Framing:         stationuart.CaptureRequest{Path: port, Baud: profile.Baud, DataBits: 8, Parity: "N", StopBits: 1, Flow: "none"},
	}, nil
}
