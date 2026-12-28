//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
	"decklab/mcp-gateway/internal/strictjson"
	"golang.org/x/sys/unix"
)

func driverPreviewSample(t *testing.T, name string) object {
	t.Helper()
	p, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "examples", "serial-drivers", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return object{"profile_json": string(p), "unit": 1, "slot": 3}
}

func TestSerialDriverPreview(t *testing.T) {
	f := apiStation(t, false)
	const endpoint = "plugins/serial-preview"
	m := driverPreviewSample(t, "meter")
	if status, _, _ := previewSerialDriver(request{data: m}); status != 403 {
		t.Fatal("untrusted preview")
	}
	imported := object{"profile_json": m["profile_json"]}
	if data := f.call(t, endpoint, imported, 200); child(data, "profile")["id"] != "scpi-meter" || data["frames"] != nil {
		t.Fatal("import must check the profile without guessing an address", data)
	}
	for key, v := range (object{"slot": 0, "unit": 1, "action_id": "read-voltage", "reply_hex": "310a", "port": "COM5"}) {
		bad := maps.Clone(imported)
		bad[key] = v
		f.call(t, endpoint, bad, 400)
	}
	out := f.call(t, endpoint, m, 200)
	frame := out["frames"].([]any)[0].(object)
	if frame["id"] != "read-voltage" || frame["send_hex"] != hex.EncodeToString([]byte("MEAS:VOLT:DC?\n")) || out["matched"] != nil {
		t.Fatal(out)
	}
	m["action_id"], m["reply_hex"] = frame["id"], hex.EncodeToString([]byte("+3.30E-1\n"))
	out = f.call(t, endpoint, m, 200)
	if out["matched"] != true || child(out, "reading")["value"] != "+3.30E-1" || child(out, "reading")["unit"] != "V" {
		t.Fatal(out)
	}
	m["reply_hex"] = "330a330a"
	if out = f.call(t, endpoint, m, 200); out["matched"] != false || out["reading"] != nil {
		t.Fatal(out)
	}
	for k, v := range (object{"action_id": "not-defined", "reply_hex": "f", "serial": "BOARD-1", "port": f.v.port.Device, "profile_json": "{\"schema\":1," + strings.TrimPrefix(text(m, "profile_json"), "{"), "unit": 256, "slot": -1}) {
		bad := maps.Clone(m)
		bad[k] = v
		f.call(t, endpoint, bad, 400)
	}
	f.expect(t, "")
}

func driverWire(t *testing.T, port testPort, want string) {
	t.Helper()
	var data [260]byte
	n := 0
	for until := time.Now().Add(2 * time.Second); time.Now().Before(until); {
		m, err := unix.Read(port.fd, data[n:])
		if err == nil && m > 0 {
			n += m
			if n >= len(want) {
				break
			}
		}
		time.Sleep(time.Millisecond)
	}
	if string(data[:n]) != want {
		t.Fatalf("wire: %x, want %x", data[:n], want)
	}
}

func (f *apiFixture) installSerialFixture(t *testing.T, profile string) (testPort, object) {
	t.Helper()
	p := virtualPort(t, f.s.config.Directory, "driver-port")
	out := f.call(t, "plugins/serial-preview", driverPreviewSample(t, profile), 200)
	row := object{"profile": out["profile"], "serial": "BOARD-1", "port": p.port.Device, "slot": 3, "unit": 1, "enabled": true, "allow_agent": false}
	raw, err := json.Marshal(object{"serial_drivers": []any{row}})
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := strictjson.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	doc := parsed.(object)
	f.s.wiring.Store(&doc)
	if err := f.s.Scan(t.Context()); err != nil || f.s.ports["driver-port"] != nil {
		t.Fatal("dedicated port taken by collector", err)
	}
	return p, doc
}

func TestSerialDriverTask(t *testing.T) {
	// The built-in driver calls the wire address 3 its fourth physical relay.
	coil := modbusrtu.WriteCoil(1, 4, true)
	for _, tc := range []struct {
		name, profile, action, wire, reply string
		unknown                            bool
	}{
		{"measurement", "meter", "read-voltage", "MEAS:VOLT:DC?\n", "+1.23E+01\n", false},
		{"reset", "board", "reset", "RST 3\r\n", "OK RST 3\r\n", false},
		{"relay", "relay", "power-on", string(coil[:]), string(coil[:]), false},
		{"bad-reply", "board", "reset", "RST 3\r\n", "OK RST 2\r\n", true},
		{"extra", "meter", "read-voltage", "MEAS:VOLT:DC?\n", "1.2\nERROR\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := apiStation(t, false)
			p, doc := f.installSerialFixture(t, tc.profile)
			get := "hardware?serial=BOARD-1&connection_id=" + f.a.id
			hardware := f.call(t, get, nil, 200)
			profiles, ok := hardware["serial_drivers"].([]any)
			if !ok || len(profiles) != 1 {
				t.Fatal(hardware)
			}
			profile := profiles[0].(object)
			rev := text(profile, "revision")
			exposed, _ := json.Marshal(profiles)
			if len(rev) != 64 || strings.Contains(string(exposed), p.port.Device) || strings.Contains(string(exposed), "\"send\"") {
				t.Fatal("missing revision or leaked wiring")
			}
			if rows := f.s.serialProfiles(&doc, "BOARD-1", request{actor: "agent"}, true); len(rows) != 0 {
				t.Fatal("exposed disabled driver")
			}
			args := object{"request_id": randomID(), "serial": "BOARD-1", "connection_id": f.a.id, "kind": "hardware-" + tc.action, "wiring_revision": rev, "client_id": "panel"}
			if tc.profile == "meter" {
				args["kind"], args["driver_action"] = "hardware-driver", tc.action
				for _, key := range []string{"serial", "request_id", "connection_id", "driver_action", "wiring_revision"} {
					bad := maps.Clone(args)
					delete(bad, key)
					f.call(t, "task-start", bad, 400)
				}
				for k, v := range (object{"resolve_flash_target": false, "send": "raw", "port": p.port.Device, "driver_action": "reset", "driver_action_label": "spoof"}) {
					bad := maps.Clone(args)
					bad[k] = v
					f.call(t, "task-start", bad, 400)
				}
			} else if child(hardware, "providers")[tc.action] != serialProvider {
				t.Fatal(hardware)
			}
			changed := maps.Clone(args)
			changed["wiring_revision"] = strings.Repeat("0", 64)
			f.call(t, "task-start", changed, 409)
			first := child(f.call(t, "task-start", args, 202), "task")
			driverWire(t, p, tc.wire)
			p.feed(t, tc.reply)
			task := f.waitJob(t, text(first, "id"))
			result := child(task, "result")
			c := child(result, "control")
			var expectedLabel any
			if tc.profile == "meter" {
				expectedLabel = profile["actions"].([]any)[0].(object)["label"]
			}
			if c["driver_action_label"] != expectedLabel {
				t.Fatalf("wrong action name on the recorded result: %v", c)
			}
			if tc.unknown {
				if task["state"] == "completed" || c["acknowledged"] == true || result["reading"] != nil {
					t.Fatal(task)
				}
			} else {
				if task["state"] != "completed" || c["driver_action"] != tc.action || c["driver"] != profile["id"] || c["acknowledged"] != true || c["provider"] != serialProvider {
					t.Fatal(task)
				}
				if tc.profile == "meter" && (child(result, "reading")["value"] != "+1.23E+01" || child(result, "reading")["unit"] != "V") {
					t.Fatal(result)
				}
			}
			// Reconnect and loss of the original reply must not issue again.
			empty := object{}
			f.s.wiring.Store(&empty)
			if other := child(f.call(t, "task-start", args, 202), "task"); other["id"] != first["id"] {
				t.Fatal("duplicate action")
			} else if child(child(other, "result"), "control")["driver_action_label"] != expectedLabel {
				t.Fatal("request recovery lost the recorded action name after a wiring change")
			}
			f.call(t, "task-start", changed, 409)
			f.expect(t, "")
		})
	}
}

func TestSerialDriverKeepLoadedWiring(t *testing.T) {
	dir, base := t.TempDir(), t.TempDir()
	p := virtualPort(t, dir, "dedicated")
	path := filepath.Join(base, "controller.json")
	t.Setenv("DECKLAB_HARDWARE", path)
	row := object{"profile": json.RawMessage(text(driverPreviewSample(t, "meter"), "profile_json")),
		"serial": "BOARD-1", "port": p.port.Device, "slot": 0, "unit": 1, "allow_agent": false, "enabled": true}
	raw, err := json.Marshal(object{"serial_drivers": []any{row}})
	if err != nil || os.WriteFile(path, raw, 0600) != nil {
		t.Fatal("fixture wiring", err)
	}
	opts := Options{Base: base, Directory: dir}
	if err := opts.LoadSettings(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	station, err := Open(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer station.Close()
	if !station.managedPorts()(p.port.Device) {
		t.Fatal("lost the dedicated control port during startup")
	}
}
