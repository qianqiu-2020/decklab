package stationboard

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
)

func fixtureDriver(serial, port, id, action string, slot, unit int) object {
	return stationconfig.Clone(object{
		"serial": serial, "port": port, "slot": slot, "unit": unit, "enabled": true, "allow_agent": false,
		"profile": object{
			"schema": 1, "id": id, "name": "示例", "version": "1", "baud": 115200, "timeout_ms": 1500,
			"actions": []any{object{"id": action, "label": "开", "format": "text", "send": "ON {unit} {slot}\r\n", "expect": "OK {slot}\r\n"}},
		},
	})
}

func TestSerialDriverBindings(t *testing.T) {
	first := fixtureDriver("BOARD", "COM22", "main", "power-on", 255, 0)
	first["allow_agent"] = true
	profile := first["profile"].(object)
	profile["actions"] = append(profile["actions"].([]any), object{"id": "voltage", "label": "电压", "format": "text", "send": "V {unit} {slot}\r\n", "expect": "V {value}\r\n", "unit": "V"})
	second := stationconfig.Clone(first)
	second["serial"], second["slot"], second["port"] = "NEXT", 0, "com22"
	extra := fixtureDriver("BOARD", "COM23", "buttons", "hold", 0, 255)
	disabled := stationconfig.Clone(extra)
	disabled["enabled"], disabled["port"] = false, "COM24"
	doc := object{"serial_drivers": []any{first, second, extra, disabled}}
	book, err := Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	routes := book.Routes["BOARD"]
	c := routes["power-on"]
	if len(book.Routes) != 2 || len(routes) != 3 || c == nil || c != routes["voltage"] || c.Provider != "serial-driver" ||
		c.Profile.ID != "main" || c.ProfileRevision != stationconfig.Digest(first) || len(c.ProfileRevision) != 64 ||
		c.Driver != nil || !c.AllowAgent || c.Framing.Path != c.Port || c.Framing.Baud != 115200 ||
		c.Framing.Parity != "N" || c.Framing.DataBits != 8 || c.Framing.StopBits != 1 || c.Framing.Flow != "none" || c.Timeout != 1500*time.Millisecond {
		t.Fatal("profile, serial framing or distinct routes changed")
	}
	if cmd, err := c.Profile.Prepare("power-on", c.Slot, c.Unit); err != nil || string(cmd.Send) != "ON 0 255\r\n" {
		t.Fatal("device and slot must be used exactly as configured")
	}
	if routes["hold"].AllowAgent || routes["hold"].Unit != 255 || !slices.Contains(book.Ports, "COM23") || slices.Contains(book.Ports, "COM24") {
		t.Fatal("an independent binding inherited another decision")
	}
	disabled["serial"], disabled["port"] = "", ""
	draft, err := Compile(object{"serial_drivers": []any{disabled}})
	if err != nil || len(draft.Ports) != 0 || len(draft.Routes) != 0 || len(draft.buses) != 0 {
		t.Fatal("draft reserved hardware")
	}
}

func TestSerialDriverValidation(t *testing.T) {
	original := fixtureDriver("BOARD", "COM22", "power", "reset", 1, 1)
	for _, entry := range []any{nil, true, object{}, "COM22", []any{nil}, []any{object{}}} {
		if CheckSerialDrivers(object{"serial_drivers": entry}) == nil {
			t.Fatal("invalid serial_drivers list accepted")
		}
	}
	for field := range original {
		row := maps.Clone(original)
		delete(row, field)
		if CheckSerialDrivers(object{"serial_drivers": []any{row}}) == nil {
			t.Fatalf("missing %s accepted", field)
		}
	}
	path := filepath.Join(t.TempDir(), "ttyUSB0")
	if err := os.WriteFile(path, []byte("untouched"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []object{
		{"port": path}, {"port": "/dev/null"}, {"port": "/dev/serial/by-id/../null"}, {"port": "/dev/pts/ptmx"},
		{"port": "COM0"}, {"port": "COM123456789"}, {"port": "COM1 "}, {"port": ""}, {"port": "ttyUSB0"},
		{"port": "COM1\x00"}, {"serial": ""}, {"serial": " unknown "}, {"serial": "unknown"}, {"serial": "BOARD "},
		{"port": 0, "enabled": false}, {"serial": false, "enabled": false}, {"slot": 256}, {"unit": -1},
		{"slot": 1.0}, {"unit": json.Number("0.1")}, {"slot": "1"}, {"unit": true}, {"enabled": 1},
		{"allow_agent": "yes"}, {"command": "abc"}, {"profile": object{}, "enabled": false},
	} {
		row := maps.Clone(original)
		maps.Copy(row, edit)
		if CheckSerialDrivers(object{"serial_drivers": []any{row}}) == nil {
			t.Errorf("accepted invalid field %v", edit)
		}
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "untouched" {
		t.Fatal("validation touched a regular file")
	}
	for _, name := range []string{"COM1", "com30", "/dev/ttyUSB1077", "/dev/ttyACM1077", "/dev/cu.usbserial-fixture", "/dev/serial/by-id/usb-test_if00-port0", "/dev/serial/by-path/pci-0000:00-usb-0:1.0-port0", "/dev/pts/139024"} {
		if !serialDriverPort(name) {
			t.Errorf("valid disconnected port rejected: %s", name)
		}
		if runtime.GOOS == "windows" && strings.HasPrefix(name, "/dev/") {
			if _, live := DriverPortIdentity(name); live {
				t.Errorf("offline Unix port was treated as a live COM port: %s", name)
			}
		}
	}
}

func TestSerialDriverCollisionChecks(t *testing.T) {
	main := fixtureDriver("BOARD", "COM21", "first", "reset", 2, 1)
	for _, other := range []object{
		fixtureDriver("BOARD", "COM22", "first", "read-voltage", 1, 1),
		fixtureDriver("BOARD", "COM22", "second", "reset", 2, 1),
		fixtureDriver("NEXT", "com21", "first", "reset", 2, 1),
		fixtureDriver("NEXT", "com21", "another", "measure", 3, 1),
		fixtureDriver("NEXT", "com21", "first", "measure", 3, 1),
	} {
		if err := CheckSerialDrivers(object{"serial_drivers": []any{main, other}}); err == nil {
			t.Fatal("duplicate driver, route, slot or incompatible protocol accepted")
		}
	}
	other := fixtureDriver("NEXT", "COM22", "first", "reset", 2, 1)
	book, err := Compile(object{"serial_drivers": []any{main, other}})
	if err != nil {
		t.Fatal(err)
	}
	book.Routes["NEXT"]["reset"].Port = "com21"
	if book.CheckBuses() == nil {
		t.Fatal("conflict after re-enumeration was not rechecked")
	}
	for _, send := range []string{"ON {slot}\r\n", "ON {unit}{slot}\r\n", "ON\r\n"} {
		a := fixtureDriver("BOARD", "COM21", "controller", "reset", 12, 1)
		b := fixtureDriver("NEXT", "com21", "controller", "reset", 12, 11)
		if strings.Contains(send, "{unit}") {
			b["slot"] = 2 // The addresses 1/12 and 11/2 both expand to "112".
		}
		for _, row := range []object{a, b} {
			row["profile"].(object)["actions"].([]any)[0].(object)["send"] = send
		}
		if err := CheckSerialDrivers(object{"serial_drivers": []any{a, b}}); err == nil || !strings.Contains(err.Error(), "指令相同") {
			t.Fatalf("ambiguous wire command accepted or wrong error: %v", err)
		}
	}
}

func TestSerialDriverRechecksUnixPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("COM ports on Windows use dedicated device handles")
	}
	t.Chdir(t.TempDir())
	row := fixtureDriver("BOARD", "COM37", "main", "reset", 0, 0)
	doc := object{"serial_drivers": []any{row}}
	book, err := Compile(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile("COM37", []byte("test fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if CheckSerialDrivers(doc) == nil || book.CheckBuses() == nil {
		t.Fatal("a relative file was treated as an attached COM device")
	}
}

func TestSerialDriverLegacyControls(t *testing.T) {
	driver := fixtureDriver("BOARD", "COM21", "relays", "reset", 1, 1)
	program := filepath.Join(t.TempDir(), "do-not-run")
	for _, legacy := range []object{
		{"control": object{"provider": "esphome-board", "slot": 1}},
		{"control": object{"provider": "serial-relay", "port": "COM22", "slot": 1, "actions": object{"reset": true}}},
		{"reset": object{"argv": []any{program}}},
		{"control": object{"provider": "bmc", "url": "https://example.test", "board": "node", "module_index": 0, "usb_port": "1-1", "observe_only": true, "credentials_file": program}},
	} {
		doc := object{"boards": object{"BOARD": legacy}}
		if err := Validate(doc); err != nil {
			t.Fatalf("old config rejected: %v", err)
		}
		doc["serial_drivers"] = []any{driver}
		if CheckSerialDrivers(doc) == nil {
			t.Fatal("legacy control collision accepted")
		}
	}
	relay := object{"provider": "serial-relay", "slot": 1, "port": "com21", "actions": object{"power-off": true}}
	doc := object{"boards": object{"BOARD": object{"control": relay}}, "serial_drivers": []any{driver}}
	if CheckSerialDrivers(doc) == nil {
		t.Fatal("protocols allowed on same physical port")
	}
	relay["port"] = "COM22"
	slot := object{"serial": "BOARD", "entities": object{"reset": "button.reset"}}
	doc["home_assistant"] = object{"https://example.test": object{"slots": object{"test/0": slot}}}
	if CheckSerialDrivers(doc) == nil {
		t.Fatal("duplicate Home Assistant action accepted")
	}
	slot["entities"] = object{"wake": "button.wake"}
	if book, err := Compile(doc); err != nil || book.Routes["BOARD"]["power-off"] == nil || book.Routes["BOARD"]["reset"] == nil {
		t.Fatalf("unrelated control routes should coexist: %v", err)
	}
	if runtime.GOOS == "darwin" {
		driver["port"], relay["port"] = "/dev/cu.fixture", "/dev/tty.fixture"
		if CheckSerialDrivers(doc) == nil {
			t.Fatal("Mac serial aliases allowed incompatible protocols")
		}
	}
}
