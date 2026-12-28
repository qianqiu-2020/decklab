//go:build decklab_registry_slice

package stationsettings_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationsettings"
)

type doc = map[string]any
type policy = stationsettings.Policy

func api(t *testing.T, s *stationsettings.Service, p policy, body doc, want int) doc {
	t.Helper()
	status, result, after := s.Request(t.Context(), stationconfig.Clone(body), p)
	if status != want {
		t.Fatalf("settings status %d want %d; error %v", status, want, result["error"])
	}
	if after != nil {
		after()
	}
	return result
}
func patch(env, documents doc) doc {
	p := doc{"version": 1}
	if env != nil {
		p["environment"] = env
	}
	if documents != nil {
		p["documents"] = documents
	}
	return p
}
func edit(rev any, change doc) doc {
	return doc{"action": "save", "revision": rev, "configuration": change}
}

func TestSettingsRedactionAndConcurrency(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	token := strings.Repeat("x", 36)
	initial := patch(doc{"AUTH_TOKEN": "fixture-passphrase", "SSH_PASSWORD": "fixture-other"},
		doc{"agent_tokens": doc{"robot": token}, "profiles": doc{"profiles": doc{"desk": doc{"ssh_password": "fixture-secret"}}}})
	current := s.Revision()
	request := edit(current, initial)
	request["action"] = "preview"
	before := api(t, s, policy{}, request, 200)
	if before["revision"] != current || before["preview"] != true {
		t.Fatal("preview committed configuration")
	}
	if _, e := os.Stat(stationconfig.Path(d)); !os.IsNotExist(e) {
		t.Fatal("preview wrote file")
	}
	request["action"] = "save"
	saved := api(t, s, policy{}, request, 200)
	after := api(t, s, policy{}, nil, 200)
	if after["active_revision"] != current || saved["revision"] != after["revision"] {
		t.Fatal("wrong active revision")
	}
	raw, _ := json.Marshal(after)
	if bytes.Contains(raw, []byte("fixture-")) || bytes.Contains(raw, []byte(token)) {
		t.Fatal("unredacted settings")
	}
	if info, e := os.Stat(stationconfig.Path(d)); e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("settings not private")
	}
	config := stationconfig.ObjectAt(after, "configuration")
	stationconfig.ObjectAt(config, "environment")["BAUD"] = "9600"
	updated := api(t, s, policy{}, edit(saved["revision"], config), 200)
	data := api(t, s, policy{}, doc{"action": "export", "include_secrets": true}, 200)
	if stationconfig.ObjectAt(data, "configuration", "documents", "profiles", "profiles", "desk")["ssh_password"] != "fixture-secret" || stationconfig.ObjectAt(data, "configuration", "documents", "agent_tokens")["robot"] != token {
		t.Fatal("credentials not retained")
	}
	api(t, s, policy{}, request, 409)
	api(t, s, policy{}, doc{"action": "export", "include_secrets": "true"}, 400)
	results := make(chan int, 2)
	for _, port := range []string{"9801", "9802"} {
		other := stationcore.NewSettings(d, "web")
		go func() {
			status, _, _ := other.Request(t.Context(), edit(updated["revision"], patch(doc{"PORT": port}, nil)), policy{})
			results <- status
		}()
	}
	a, b := <-results, <-results
	if a+b != 609 {
		t.Fatalf("expected one writer, got %d and %d", a, b)
	}
}

func TestSerialExclusionsSavedAndRestored(t *testing.T) {
	base := t.TempDir()
	s := stationcore.NewSettings(base, "web")
	key := "SERIAL_EXCLUDE_PORTS"
	for _, value := range []string{"COM*", "COM0", "COM1,,COM2", "COM3 COM4", "ttyUSB0", "/dev/serial/by-path/../ttyUSB0"} {
		api(t, s, policy{}, edit(s.Revision(), patch(doc{key: value}, nil)), 400)
	}
	for _, value := range []string{"com1, COM10，COM1, /dev/ttyUSB3, /dev/serial/by-path/pci-0000:00-usb-0:1.0-port0", ""} {
		saved := api(t, s, policy{}, edit(s.Revision(), patch(doc{key: value}, nil)), 200)
		opts := stationcore.Options{Base: base, Reserved: []string{"reserved"}}
		if err := opts.LoadSettings(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(opts.Reserved, []string{"reserved"}) {
			t.Fatal("settings must not overwrite independent collector reservations")
		}
		if value == "" {
			if len(opts.ExcludedSerial) != 0 {
				t.Fatal("clearing settings did not restore excluded ports")
			}
		} else if !slices.Equal(opts.ExcludedSerial, []string{"COM1", "COM10", "/dev/ttyUSB3", "/dev/serial/by-path/pci-0000:00-usb-0:1.0-port0"}) {
			t.Fatalf("collector exclusions %v", opts.ExcludedSerial)
		}
		s = stationcore.NewSettings(base, "web")
		if s.Revision() != saved["revision"] || s.Environment()[key] != value {
			t.Fatal("the web form and collector settings differ")
		}
	}
}

func TestSerialDriversPreviewSaveAndReload(t *testing.T) {
	base := t.TempDir()
	s := stationcore.NewSettings(base, "web")
	row := doc{
		"enabled": true, "allow_agent": false, "serial": "BOARD", "port": "COM77", "unit": 0, "slot": 3,
		"profile": doc{
			"schema": 1, "id": "fixture", "name": "测试板控", "version": "1", "baud": 115200, "timeout_ms": 1200,
			"actions": []any{doc{"id": "reset", "label": "复位", "format": "text", "send": "RST {slot}\r\n", "expect": "OK {slot}\r\n"}},
		},
	}
	initial := s.Revision()
	change := func(rev string, rows ...any) doc {
		return edit(rev, patch(nil, doc{"hardware": doc{"serial_drivers": rows}}))
	}
	valid := change(initial, row)
	valid["action"] = "preview"
	if preview := api(t, s, policy{}, valid, 200); preview["revision"] != initial || preview["preview"] != true {
		t.Fatal("preview committed settings")
	}
	other := stationconfig.Clone(row)
	other["serial"], other["unit"], other["port"] = "OTHER", 11, "com77"
	for _, action := range []string{"preview", "save"} {
		conflict := change(initial, row, other)
		conflict["action"] = action
		got := api(t, s, policy{}, conflict, 400)
		if !strings.Contains(got["error"].(string), "指令相同") || strings.Contains(got["error"].(string), "RST") {
			t.Fatal("settings must identify conflicting frames without returning the command")
		}
	}
	if _, err := os.Stat(stationconfig.Path(base)); !os.IsNotExist(err) {
		t.Fatal("preview or invalid save wrote settings")
	}
	other["slot"] = 4
	saved := api(t, s, policy{}, change(initial, row, other), 200)
	reopened := stationcore.NewSettings(base, "web")
	if reopened.Err() != nil || reopened.Revision() != saved["revision"] {
		t.Fatal("station did not restore the saved revision")
	}
	restored := api(t, reopened, policy{}, nil, 200)
	hardware := stationconfig.ObjectAt(restored, "configuration", "documents", "hardware")
	book, err := stationboard.Compile(hardware)
	if err != nil || len(book.Routes) != 2 || book.Routes["OTHER"]["reset"].Slot != 4 || book.Routes["BOARD"]["reset"].ProfileRevision != stationconfig.Digest(row) {
		t.Fatalf("saved hardware changed on reload: %v", err)
	}
	api(t, reopened, policy{}, change(initial, row), 409)
	other["enabled"], other["serial"], other["port"] = false, "", ""
	api(t, reopened, policy{}, change(reopened.Revision(), row, other), 200)
	after := stationcore.NewSettings(base, "web")
	book, err = stationboard.Compile(stationconfig.ObjectAt(after.Documents(), "hardware"))
	if err != nil || len(book.Routes) != 1 || len(book.Ports) != 1 || book.Routes["OTHER"] != nil {
		t.Fatalf("draft driver still occupies a port or board: %v", err)
	}
}

func TestSerialDriverExclusions(t *testing.T) {
	const key = "SERIAL_EXCLUDE_PORTS"
	row := doc{
		"enabled": true, "allow_agent": false, "serial": "BOARD", "port": "COM5", "unit": 0, "slot": 3,
		"profile": doc{
			"schema": 1, "id": "fixture", "name": "测试继电器", "version": "1", "baud": 115200, "timeout_ms": 1200,
			"actions": []any{doc{"id": "reset", "label": "复位", "format": "text", "send": "RST {slot}\r\n", "expect": "OK {slot}\r\n"}},
		},
	}
	hardware := doc{"serial_drivers": []any{row}}
	for _, external := range []bool{false, true} {
		base := t.TempDir()
		var documents doc
		if external {
			path := filepath.Join(base, "hardware.json")
			if err := os.WriteFile(path, stationconfig.Canonical(hardware), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("DECKLAB_HARDWARE", path)
		} else {
			documents = doc{"hardware": hardware}
		}
		s := stationcore.NewSettings(base, "web")
		rev := s.Revision()
		for _, action := range []string{"preview", "save"} {
			body := edit(rev, patch(doc{key: "COM50, com5"}, documents))
			body["action"] = action
			got := api(t, s, policy{}, body, 400)
			if !strings.Contains(got["error"].(string), "排除串口 COM5") || s.Revision() != rev {
				t.Fatal("missing excluded port diagnostic or changed revision")
			}
		}
		saved := api(t, s, policy{}, edit(rev, patch(doc{key: "COM50"}, documents)), 200)
		api(t, s, policy{}, edit(saved["revision"], patch(doc{key: "com5"}, nil)), 400)
		if (api(t, s, policy{}, nil, 200)["hardware_external"] == true) != external {
			t.Fatal("validating exclusions changed the wiring source")
		}
		draft := stationconfig.Clone(row)
		draft["enabled"] = false
		relay := doc{"provider": "serial-relay", "slot": 1, "port": "COM5", "actions": doc{"reset": true}}
		legacy := doc{"boards": doc{"BOARD": doc{"control": relay}}, "serial_drivers": []any{draft}}
		// A disabled driver claims no port. Existing built-in relays
		// still load, and runtime exclusions decide whether they can run.
		api(t, s, policy{}, edit(saved["revision"], patch(doc{key: "COM5"}, doc{"hardware": legacy})), 200)
		opts := stationcore.Options{Base: base}
		if err := opts.LoadSettings(); err != nil || !slices.Equal(opts.ExcludedSerial, []string{"COM5"}) {
			t.Fatalf("legacy relay settings failed to reload: %v", err)
		}
	}
}

func TestSettingsInvalidPatchesNeverPersist(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	for _, env := range []doc{
		{"IMAGE_RAPIDGZIP": "yes"}, {"UNKNOWN": "x"}, {"PORT": "0"}, {"HTTPS_PORT": "65536"}, {"BAUD": "49"}, {"BASE": "relative"},
		{"PROFILES": filepath.Join(d, "missing.json")}, {"MCP_ENABLED": "no"}, {"STOP_BITS": "3"},
		{"PROBE": "custom", "PROBE_COMMAND": "echo x", "AUTO_CONFIGURE_SSH": "1"}, {"SSH_USER": "-bad"},
		{"TRANSFER_MAX_FILES": "0"}, {"LOG_RETENTION_DAYS": "36501"}, {"FLASH_USB2_PORTS": "1.2,bad"},
		{"HTTPS_CERT_MODE": "provided"}, {"PUBLIC_ORIGIN": "http://example.test"}, {"TEAM_CATALOGUE_URL": "https://example.test"},
		{"BIND": "0.0.0.0", "HTTPS_LISTEN_ADDRESSES": "192.0.2.1,192.0.2.1"},
	} {
		api(t, s, policy{Private: true}, edit(s.Revision(), patch(env, nil)), 400)
	}
	for _, docs := range []doc{
		{"hardware": doc{"boards": doc{"bad": doc{"unknown": doc{}}}}},
		{"hardware": doc{"home_assistant": doc{"https://example.test": doc{"slots": doc{"bad": doc{}}}}}},
		{"flash": doc{"boards": doc{"bad": doc{}}}}, {"profiles": doc{"default": "missing"}},
		{"profiles": doc{"profiles": doc{"new": doc{"ssh_password": doc{"$redacted": true}}}}},
		{"desktop": doc{"unexpected": true}}, {"agent_tokens": doc{"web": "bad"}},
	} {
		api(t, s, policy{}, edit(s.Revision(), patch(nil, docs)), 400)
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"PROBE": "manual", "AUTO_CONFIGURE_SSH": "0"}, doc{"profiles": doc{"profiles": doc{"other": doc{"auto_configure_ssh": true}}}})), 400)
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"PUBLIC_ORIGIN": "https://example.test"}, nil)), 403)
	api(t, s, policy{RequireLogin: true}, edit(s.Revision(), patch(doc{"AUTH_TOKEN": ""}, nil)), 400)
	if _, e := os.Stat(stationconfig.Path(d)); !os.IsNotExist(e) {
		t.Fatal("invalid configuration was written")
	}
}

func TestSettingsExternalDocumentsAndLiveChanges(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "profiles.json")
	if e := os.WriteFile(path, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	t.Setenv("DECKLAB_PROFILES", path)
	s := stationcore.NewSettings(d, "web")
	change := patch(doc{"FLASH_K3_USB_SPEED": "usb2", "IMAGE_RAPIDGZIP": "1"}, nil)
	saved := api(t, s, policy{}, edit(s.Revision(), change), 200)
	snapshot := api(t, s, policy{}, nil, 200)
	if snapshot["active_revision"] != saved["revision"] || snapshot["revision"] != saved["revision"] {
		t.Fatal("live changes need no restart")
	}
	api(t, s, policy{}, edit(saved["revision"], patch(doc{"TEAM_CATALOGUE_URL": "https://new.example.test", "TEAM_CATALOGUE_TOKEN": doc{"$redacted": true}}, nil)), 400)
	record, e := stationconfig.Saved(stationconfig.Path(d))
	if e != nil || len(stationconfig.ObjectAt(record, "documents")) != 0 {
		t.Fatal("imported an external file")
	}
	if e = os.WriteFile(path, []byte(`{"profiles":{"new":{}}}`), 0600); e != nil {
		t.Fatal(e)
	}
	api(t, s, policy{}, edit(saved["revision"], patch(doc{"PORT": "9123"}, nil)), 409)
}

func TestSettingsHardwareExternalTracksDocumentOrigin(t *testing.T) {
	base := t.TempDir()
	path := filepath.Join(base, "hardware.json")
	if err := os.WriteFile(path, []byte(`{"boards":{"EXAMPLE":{}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DECKLAB_HARDWARE", path)
	s := stationcore.NewSettings(base, "web")
	current := api(t, s, policy{}, nil, 200)
	if current["hardware_external"] != true || stationconfig.ObjectAt(current, "configuration", "documents", "hardware", "boards", "EXAMPLE") == nil {
		t.Fatal("expanded external hardware missing its source indicator")
	}
	for _, include := range []bool{false, true} {
		exported := api(t, s, policy{}, doc{"action": "export", "include_secrets": include}, 200)
		if _, found := exported["hardware_external"]; found {
			t.Fatal("read-only source hint included in backup")
		}
	}
	saved := api(t, s, policy{}, edit(current["revision"], patch(doc{"PORT": "9227"}, nil)), 200)
	if api(t, s, policy{}, nil, 200)["hardware_external"] != true {
		t.Fatal("unrelated change detached the external hardware document")
	}
	req := edit(saved["revision"], patch(nil, doc{"hardware": doc{}}))
	req["action"] = "preview"
	api(t, s, policy{}, req, 200)
	if api(t, s, policy{}, nil, 200)["hardware_external"] != true {
		t.Fatal("preview changed hardware origin")
	}
	req["action"] = "save"
	api(t, s, policy{}, req, 200)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, settings := range []*stationsettings.Service{s, stationcore.NewSettings(base, "web")} {
		after := api(t, settings, policy{}, nil, 200)
		if _, found := after["hardware_external"]; found || len(stationconfig.ObjectAt(after, "configuration", "documents", "hardware")) != 0 {
			t.Fatal("inline hardware must take precedence even when HARDWARE remains configured")
		}
	}
}

func TestSettingsScopeAndStartup(t *testing.T) {
	d := t.TempDir()
	s := stationcore.NewSettings(d, "web")
	state := api(t, s, policy{}, nil, 200)
	env := stationconfig.ObjectAt(state, "configuration", "environment")
	if env["AUTH_TOKEN"] == nil || env["BAUD"] == nil || state["node_role"] != nil || state["remote_backend"] != nil {
		t.Fatal("not a single local configuration")
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"BAUD": "9600", "SSH_USER": "guest"}, doc{"profiles": doc{"default": "custom", "profiles": doc{"custom": doc{"serial": doc{"baud": 57600}}}}})), 200)
	opts := stationcore.Options{Base: d}
	if e := opts.LoadSettings(); e != nil || opts.Profiles == nil || opts.Settings.Environment()["CONSOLE_USER"] != "guest" {
		t.Fatal("collector startup ignored settings")
	}
}

func TestLocalUpgradeWithSavedDefaults(t *testing.T) {
	d := t.TempDir()
	path := stationconfig.Path(d)
	old := doc{
		"BACKEND_BIND": "127.0.0.1", "BACKEND_PORT": "8899", "BACKEND_URL": "", "BACKEND_TOKEN": "",
		"BACKEND_CA": "", "BACKEND_CERT": "", "BACKEND_KEY": "", "MCP_PYTHON": "",
	}
	values := stationconfig.Clone(old)
	values["BAUD"] = "57600"
	before := stationconfig.Canonical(patch(values, doc{}))
	if err := os.WriteFile(path, before, 0600); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"web", "backend"} {
		s := stationcore.NewSettings(d, node)
		if err := s.Err(); err != nil {
			t.Fatal(node, err)
		}
		env := s.Environment()
		if env["BAUD"] != "57600" {
			t.Fatal("lost saved baud rate")
		}
		for _, body := range []doc{nil, {"action": "export", "include_secrets": true}} {
			result := api(t, s, policy{}, body, 200)
			visible := stationconfig.ObjectAt(result, "configuration", "environment")
			for k := range old {
				_, effective := env[k]
				if effective || visible[k] != nil {
					t.Fatalf("exposed retired field %s", k)
				}
			}
		}
	}
	s := stationcore.NewSettings(d, "web")
	for k, v := range old {
		api(t, s, policy{}, edit(s.Revision(), patch(doc{k: v}, nil)), 400)
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(before, after) {
		t.Fatal("startup or rejected settings rewrote the previous configuration")
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"BAUD": "9600"}, nil)), 200)
	if stationcore.NewSettings(d, "backend").Environment()["BAUD"] != "9600" {
		t.Fatal("could not update settings after upgrade")
	}
}

func TestUnknownSettingsAreRejected(t *testing.T) {
	d := t.TempDir()
	path := stationconfig.Path(d)
	incoming := patch(doc{"UNKNOWN_FIELD": "unused"}, doc{})
	svc := stationcore.NewSettings(d, "web")
	for _, action := range []string{"preview", "save"} {
		body := edit(svc.Revision(), incoming)
		body["action"] = action
		api(t, svc, policy{}, body, 400)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("invalid settings were saved")
	}
	if err := os.WriteFile(path, stationconfig.Canonical(incoming), 0600); err != nil {
		t.Fatal(err)
	}
	if stationcore.NewSettings(d, "web").Err() == nil {
		t.Fatal("startup accepted unknown settings")
	}
	for _, settings := range []doc{{"BACKEND_URL": "https://example.test"}, {"BACKEND_PORT": "8900"}, {"BACKEND_EXTRA": ""}} {
		if err := os.WriteFile(path, stationconfig.Canonical(patch(settings, doc{})), 0600); err != nil {
			t.Fatal(err)
		}
		if stationcore.NewSettings(d, "web").Err() == nil {
			t.Fatal("non-default or unrecognized backend configuration silently treated as local")
		}
	}
}

func TestRetiredTeamSettingsAreInert(t *testing.T) {
	d := t.TempDir()
	file := stationconfig.Path(d)
	legacy := doc{"TEAM_CATALOGUE_URL": "https://retired.example.test", "TEAM_CATALOGUE_TOKEN": "unused-fixture"}
	data, _ := json.Marshal(patch(legacy, doc{}))
	if err := os.WriteFile(file, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := stationcore.NewSettings(d, "web")
	for _, req := range []doc{nil, {"action": "export", "include_secrets": true}} {
		raw, _ := json.Marshal(api(t, s, policy{}, req, 200))
		if bytes.Contains(raw, []byte("TEAM_CATALOGUE_")) || bytes.Contains(raw, []byte("unused-fixture")) || bytes.Contains(raw, []byte("retired.example.test")) {
			t.Fatal("obsolete credentials exposed")
		}
	}
	for k, v := range legacy {
		if _, ok := s.Environment()[k]; ok {
			t.Errorf("%s remains active", k)
		}
		api(t, s, policy{}, edit(s.Revision(), patch(doc{k: v}, nil)), 400)
	}
	api(t, s, policy{}, edit(s.Revision(), patch(doc{"BAUD": "9600"}, nil)), 200)
	saved, err := stationconfig.Saved(file)
	for k, v := range legacy {
		if err != nil || stationconfig.ObjectAt(saved, "environment")[k] != v {
			t.Fatalf("unrelated edit discarded %s", k)
		}
	}
}

func TestMacSerialExclusions(t *testing.T) {
	value := "/dev/cu.usbserial-A, /dev/cu.SLAB_USBtoUART，/dev/cu.usbserial-A, com1, /dev/ttyUSB0"
	got, err := stationsettings.SerialExclusions(value)
	if err != nil || !slices.Equal(got, []string{"/dev/cu.usbserial-A", "/dev/cu.SLAB_USBtoUART", "COM1", "/dev/ttyUSB0"}) {
		t.Fatal(got, err)
	}
	for _, port := range []string{"cu.usbmodem", "/dev/cu.", "/dev/cu.*", "/dev/cu.usb/../null", "/dev/cu.usb modem"} {
		if _, err := stationsettings.SerialExclusions(port); err == nil {
			t.Errorf("accepted malformed port %q", port)
		}
	}
}

func TestExternalDriverImportDistinguishesApplicationBundleAndProgram(t *testing.T) {
	base := t.TempDir()
	s := stationcore.NewSettings(base, "web")
	bundle := filepath.Join(base, "板控 工具.app")
	programDir := filepath.Join(bundle, "Contents", "MacOS")
	if err := os.MkdirAll(programDir, 0700); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(programDir, "板控 驱动")
	if err := os.WriteFile(program, []byte("fixture: preflight must not execute this"), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(bundle, "驱动 清单.json")
	control := doc{"provider": "external", "manifest": manifest, "controller": "fixture",
		"slot": 2, "actions": []any{"reset"}}
	change := patch(nil, doc{"hardware": doc{"boards": doc{"BOARD-FIXTURE": doc{"control": control}}}})
	writeManifest := func(executable string) {
		t.Helper()
		raw, err := json.Marshal(doc{"id": "fixture", "protocol": 1, "platforms": []string{runtime.GOOS},
			"actions": []string{"reset"}, "argv": []string{executable, "中文 参数"}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manifest, raw, 0600); err != nil {
			t.Fatal(err)
		}
	}

	writeManifest(bundle)
	request := edit(s.Revision(), change)
	request["action"] = "preview"
	got := api(t, s, policy{}, request, 400)
	if !strings.Contains(got["error"].(string), "Contents/MacOS") {
		t.Fatal("preflight did not explain how to select the program")
	}
	api(t, s, policy{}, edit(s.Revision(), change), 400)
	if _, err := os.Stat(stationconfig.Path(base)); !os.IsNotExist(err) {
		t.Fatal("invalid import wrote station settings")
	}
	writeManifest(program)
	api(t, s, policy{}, request, 200)
	writeManifest(filepath.Join(base, "未挂载的驱动", "executable"))
	saved := api(t, s, policy{}, edit(s.Revision(), change), 200)
	writeManifest(bundle)
	// An existing unrelated settings edit does not recheck the executable.
	api(t, s, policy{}, edit(saved["revision"], patch(doc{"LOG_RETENTION_DAYS": "8"}, nil)), 200)
}
