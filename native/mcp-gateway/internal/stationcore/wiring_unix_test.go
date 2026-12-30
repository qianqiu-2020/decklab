//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationuart"
	"github.com/gorilla/websocket"
)

const help = "reset <n> | fastboot <n> | power <n> [sec] | status\r\n"

func (f *apiFixture) consolePort(t *testing.T, key, serial string) (testPort, *attachment) {
	t.Helper()
	p := virtualPort(t, f.s.config.Directory, key)
	if e := f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	a := f.s.ports[key]
	if a == nil {
		t.Fatal("port missing")
	}
	a.dispatch.Lock()
	f.s.setControllerCandidate(a, serial)
	a.dispatch.Unlock()
	return p, a
}

func TestControllerRecognitionAndSave(t *testing.T) {
	f := apiStation(t, false)
	p, a := f.consolePort(t, "unit", "UsbTest")
	p.feed(t, help[:9])
	awaitBytes(t, a, help[:9])
	if e := f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	if a.controllerReady() || f.s.controllerNumber(a.controller.identity) != 0 {
		t.Fatal("partial help")
	}
	p.feed(t, help[9:])
	awaitBytes(t, a, help)
	if !a.controllerReady() || a.controller.identity != fingerprint("303a:1001:usbtest") {
		t.Fatal("controller not recognized")
	}
	if e := f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	items := list()
	if len(items["pending_uarts"].([]any)) != 0 || len(items["serial_controllers"].([]any)) != 1 {
		t.Fatal("wrong classification")
	}
	if row := items["serial_controllers"].([]any)[0].(object); row["number"] != float64(1) || row["label"] != "ESPHome #1" {
		t.Fatal("first verified controller did not receive a number", row)
	}
	id := view{a: a}.key()
	body := object{"action": "number-serial", "controller_key": id, "connection_id": a.id, "revision": items["revision"], "number": 4}
	f.call(t, "control-slots", body, 200)
	if f.s.controllerLabel(a) != "ESPHome #4" {
		t.Fatal("missing label")
	}
	if numbers, e := f.s.loadNumbers(); e != nil || numbers[a.controller.identity] != 4 {
		t.Fatal(numbers, e)
	}
	delete(body, "number")
	body["action"] = "save-serial"
	body["slot"] = 2
	body["allow_agent"] = false
	body["serial"] = "BOARD-1"
	body["connection_id"] = "old"
	f.call(t, "control-slots", body, 409)
	body["connection_id"] = a.id
	saved := f.call(t, "control-slots", body, 200)
	f.call(t, "control-slots", body, 409)
	next := list()
	if saved["revision"] != next["revision"] || saved["revision"] == items["revision"] {
		t.Fatal("revision")
	}
	b := next["serial_bindings"].([]any)[0].(object)
	if b["serial"] != "BOARD-1" || b["allow_agent"] != false || b["controller_key"] != id || b["controller_current"] != true || b["slot"] != float64(2) {
		t.Fatal(b)
	}
	if hw := child(f.call(t, "hardware?serial=BOARD-1", nil, 200), "wiring"); hw["name"] != "ESPHome #4" || hw["number"] != float64(2) {
		t.Fatal("controller number and slot must remain distinct", hw)
	}
	q, c := f.consolePort(t, "duplicate", "USBtest")
	if !c.controllerReady() {
		t.Fatal("saved number did not restore")
	}
	duplicate := list()
	if len(duplicate["serial_controllers"].([]any)) != 0 || duplicate["serial_bindings"].([]any)[0].(object)["controller_current"] != false {
		t.Fatal("duplicate identity resolved")
	}
	checkDuplicateControllerLabels(t, f, a, c)
	body["revision"] = next["revision"]
	f.call(t, "control-slots", body, 409)
	if e := os.Remove(filepath.Join(f.s.config.Directory, q.port.Key)); e != nil {
		t.Fatal(e)
	}
	if e := f.s.Scan(t.Context()); e != nil {
		t.Fatal(e)
	}
	if f.s.controllerLabel(a) != "ESPHome #4" || list()["serial_bindings"].([]any)[0].(object)["controller_current"] != true {
		t.Fatal("the conflict changed the original number or binding")
	}
	f.call(t, "control-slots", object{"action": "remove-serial", "revision": next["revision"], "serial": "BOARD-1"}, 200)
	if len(list()["serial_bindings"].([]any)) != 0 {
		t.Fatal("binding survived removal")
	}
	f.expect(t, "")
}

func checkDuplicateControllerLabels(t *testing.T, f *apiFixture, first, second *attachment) {
	t.Helper()
	ports := map[string]string{first.id: filepath.Base(first.port.Device), second.id: filepath.Base(second.port.Device)}
	for _, device := range f.call(t, "devices", nil, 200)["devices"].([]any) {
		row := device.(object)
		id := text(row, "connection_id")
		if port, ok := ports[id]; ok {
			label := text(row, "label")
			if !strings.Contains(label, port) || !strings.Contains(label, "USB 序列号重复") || strings.Contains(label, "#") {
				t.Fatalf("duplicate identity indistinguishable on %s: %q", port, label)
			}
			delete(ports, id)
		}
	}
	if len(ports) != 0 {
		t.Fatal("missing controller ports")
	}
}

func TestControllerNumberOrderAndReplug(t *testing.T) {
	f := apiStation(t, false)
	scan := func() {
		t.Helper()
		if err := f.s.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// The later port sorts first and answers first in the same scan interval.
	p, first := f.consolePort(t, "z", "unit-one")
	q, second := f.consolePort(t, "a", "unit-two")
	q.feed(t, help)
	awaitBytes(t, second, help)
	p.feed(t, help)
	awaitBytes(t, first, help)
	scan()
	if f.s.controllerLabel(first) != "ESPHome #1" || f.s.controllerLabel(second) != "ESPHome #2" {
		t.Fatal("numbers must follow attachment order", f.s.numbers.Load())
	}
	if err := os.Remove(filepath.Join(f.s.config.Directory, p.port.Key)); err != nil {
		t.Fatal(err)
	}
	scan()
	r, replacement := f.consolePort(t, "z", "unit-three")
	if replacement.controllerReady() {
		t.Fatal("a USB port is not controller identity")
	}
	r.feed(t, help)
	awaitBytes(t, replacement, help)
	scan()
	_, moved := f.consolePort(t, "m", "UNIT-ONE")
	if !moved.controllerReady() || f.s.controllerLabel(moved) != "ESPHome #1" || f.s.controllerLabel(replacement) != "ESPHome #3" {
		t.Fatal("offline number reused or original renumbered", f.s.numbers.Load())
	}
	saved, err := f.s.loadNumbers()
	if err != nil || len(saved) != 3 || saved[first.controller.identity] != 1 || saved[second.controller.identity] != 2 || saved[replacement.controller.identity] != 3 {
		t.Fatal("unstable numbers on disk", saved, err)
	}
	f.expect(t, "")
}

func TestControllerNumberNeedsUniqueIdentity(t *testing.T) {
	f := apiStation(t, false)
	p, first := f.consolePort(t, "p", "same")
	q, duplicate := f.consolePort(t, "q", "SAME")
	r, missing := f.consolePort(t, "r", "")
	for a, port := range map[*attachment]testPort{first: p, duplicate: q, missing: r} {
		port.feed(t, help)
		awaitBytes(t, a, help)
	}
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if saved, err := f.s.loadNumbers(); err != nil || len(saved) != 0 {
		t.Fatal("ambiguous controllers consumed a number", saved, err)
	}
	checkDuplicateControllerLabels(t, f, first, duplicate)
	if err := os.Remove(filepath.Join(f.s.config.Directory, q.port.Key)); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Scan(t.Context()); err != nil || f.s.controllerLabel(first) != "ESPHome #1" {
		t.Fatal("first usable unique controller should get the first number", err)
	}
	f.expect(t, "")
}

func TestControllerNumberRetryAndRestart(t *testing.T) {
	opts, port := prepareAPIStation(t, false, 0)
	f := openAPIStation(t, opts, port)
	p, first := f.consolePort(t, "controller", "original")
	p.feed(t, help)
	awaitBytes(t, first, help)
	file := f.s.numbersFile()
	lock, err := stationowner.AcquireFile(file + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	err = f.s.Scan(t.Context())
	lock.Close()
	if err != nil || f.s.controllerNumber(first.controller.identity) != 0 {
		t.Fatal("published before saving", err)
	}
	if err = f.s.Scan(t.Context()); err != nil || f.s.controllerNumber(first.controller.identity) != 1 {
		t.Fatal("did not retry after lock release", err)
	}
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := newTestStation(t, opts)
	if reopened.controllerNumber(first.controller.identity) != 1 {
		t.Fatal("saved number not restored on startup")
	}
}

func TestWiringControllerMovesAndReplacement(t *testing.T) {
	f := apiStation(t, false)
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	connect := func(key, identity string) *attachment {
		p, a := f.consolePort(t, key, identity)
		p.feed(t, help)
		awaitBytes(t, a, help)
		if !a.controllerReady() {
			t.Fatal("controller missing")
		}
		return a
	}
	original := connect("first", "rack-one")
	first := view{a: original}.key()
	f.call(t, "control-slots", object{
		"action": "save-serial", "controller_key": first, "connection_id": original.id,
		"revision": list()["revision"], "slot": 0, "serial": "BOARD-1", "allow_agent": false,
	}, 200)
	check := func(key string, current bool) {
		t.Helper()
		reading := list()["serial_bindings"].([]any)[0].(object)
		if reading["controller_key"] != key || reading["controller_current"] != current {
			t.Fatalf("unexpected binding after reconnect: %v", reading)
		}
	}
	check(first, true)
	state := func(want string) {
		t.Helper()
		info := f.call(t, "hardware?serial=BOARD-1", nil, 200)
		if got := child(info, "wiring")["controller_state"]; got != want {
			t.Fatalf("controller state %v, want %s", got, want)
		}
	}
	state("connected")
	if err := os.Remove(filepath.Join(f.s.config.Directory, original.port.Key)); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(first, false)
	state("offline")
	replacement := connect("first", "rack-two")
	if first != (view{a: replacement}).key() || original.id == replacement.id {
		t.Fatal("expected a new attachment in the same physical port")
	}
	check(first, false)
	state("replaced")
	moved := connect("second", "rack-one")
	check(view{a: moved}.key(), true)
	state("connected")
	f.expect(t, "")
}

func TestReplaceSerialController(t *testing.T) {
	opts := Options{Base: stationTestBase(t), Directory: t.TempDir()}
	ports := []testPort{virtualPort(t, opts.Directory, "demo")}
	for i := 1; i < 4; i++ {
		ports = append(ports, virtualPort(t, opts.Directory, fmt.Sprintf("board%d", i)))
	}
	prepareStation(t, opts, ports...)
	f := openAPIStation(t, opts, ports[0])
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	connect := func(name, id string) *apiFixture {
		p, a := f.consolePort(t, name, id)
		p.feed(t, help)
		awaitBytes(t, a, help)
		return &apiFixture{f.s, p, a, f.server, f.client}
	}
	unplug := func(c *apiFixture) {
		t.Helper()
		if err := os.Remove(filepath.Join(opts.Directory, c.v.port.Key)); err != nil {
			t.Fatal(err)
		}
		if err := f.s.Scan(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	old := connect("control", "rack-old")
	key := old.a.key()
	network := f.call(t, "control-slots", object{"action": "discover", "origin": simulatedHA(t), "controller": "boardctl",
		"revision": list()["revision"], "token": "demo-secret"}, 200)
	f.call(t, "control-slots", object{"action": "save", "scan": network["scan"], "revision": network["revision"],
		"changes": object{"boardctl/0": object{"serial": "BOARD-1", "allow_agent": false}}}, 200)
	slots := object{}
	for i := range ports {
		serial := fmt.Sprintf("BOARD-%d", i+1)
		slots[fmt.Sprint(i)] = serial
		f.call(t, "control-slots", object{"action": "save-serial", "controller_key": key, "connection_id": old.a.id,
			"revision": list()["revision"], "slot": i, "serial": serial, "allow_agent": i%2 == 0}, 200)
	}
	before := stationconfig.Clone(*f.s.wiring.Load())
	unplug(old)
	other, next := f.consolePort(t, "control", "rack-new")
	if state := child(f.call(t, "hardware?serial=BOARD-1", nil, 200), "wiring")["controller_state"]; state != "unverified" {
		t.Fatal(state)
	}
	other.feed(t, help)
	awaitBytes(t, next, help)
	inventory := list()
	controller := inventory["serial_controllers"].([]any)[0].(object)
	if !reflect.DeepEqual(controller["replacement_slots"], slots) {
		t.Fatalf("unexpected replacement preview: %+v", controller)
	}
	body := object{"action": "replace-serial", "revision": inventory["revision"], "controller_key": key,
		"connection_id": next.id, "replacement_slots": slots}
	extra := maps.Clone(body)
	extra["allow_agent"] = true
	f.call(t, "control-slots", extra, 400)
	for _, invalid := range []object{
		{"connection_id": old.a.id}, {"revision": "stale"}, {"controller_key": "wrong"},
		{"replacement_slots": object{"0": "BOARD-1"}}, {"replacement_slots": object{"0": "BOARD-2", "1": "BOARD-1", "2": "BOARD-3", "3": "BOARD-4"}},
	} {
		rejected := maps.Clone(body)
		maps.Copy(rejected, invalid)
		f.call(t, "control-slots", rejected, 409)
	}
	for _, id := range []string{"rack-new", "rack-old"} {
		unexpected := connect("other", id)
		f.call(t, "control-slots", body, 409)
		unplug(unexpected)
	}
	held := object{"serial": "BOARD-4", "scope": "board", "client_id": "fixture", "owner": "fixture"}
	claim := f.call(t, "input-claim", held, 200)
	f.call(t, "control-slots", body, 423)
	held["execution_lease"] = claim["execution_lease"]
	f.call(t, "input-release", held, 200)
	next.operation.Store(&operation{})
	f.call(t, "control-slots", body, 423)
	next.operation.Store(nil)
	if list()["revision"] != body["revision"] || !reflect.DeepEqual(before, *f.s.wiring.Load()) {
		t.Fatal("rejected change altered wiring")
	}
	saved := f.call(t, "control-slots", body, 200)
	f.call(t, "control-slots", body, 409)
	after := list()
	if after["revision"] != saved["revision"] || after["revision"] == body["revision"] {
		t.Fatal("expected one committed wiring change")
	}
	for _, row := range after["serial_bindings"].([]any) {
		b := row.(object)
		if b["controller_current"] != true || b["controller_key"] != key || b["fallback"] != (b["serial"] == "BOARD-1") {
			t.Fatal(b)
		}
		serialBinding(before, text(b, "serial"))["controller_identity"] = next.controller.identity
	}
	if !reflect.DeepEqual(before, *f.s.wiring.Load()) {
		t.Fatal("replacement must change only the controller identity")
	}
	reloaded, err := stationconfig.Load(stationconfig.Path(opts.Base))
	if err != nil || !reflect.DeepEqual(before, wiringDocument(reloaded)) {
		t.Fatal("reopening the saved wiring did not recover the same controller and fallback", err)
	}
	controller = after["serial_controllers"].([]any)[0].(object)
	if controller["replacement_slots"] != nil {
		t.Fatal("reopening confirmed wiring still offered to replace the controller")
	}
	replacement := &apiFixture{f.s, other, next, f.server, f.client}
	replacement.expect(t, "")
	// A workstation upgraded after one manual repair can still transfer
	// the untouched rows, without changing the already confirmed slot.
	unplug(replacement)
	fresh := connect("control", "rack-next")
	f.call(t, "control-slots", object{"action": "save-serial", "controller_key": key, "connection_id": fresh.a.id,
		"revision": after["revision"], "slot": 0, "serial": "BOARD-1", "allow_agent": false}, 200)
	partial := list()
	remaining := child(partial["serial_controllers"].([]any)[0].(object), "replacement_slots")
	if !maps.Equal(remaining, object{"1": "BOARD-2", "2": "BOARD-3", "3": "BOARD-4"}) {
		t.Fatal("unexpected remaining slots", remaining)
	}
	body["revision"], body["connection_id"] = partial["revision"], fresh.a.id
	f.call(t, "control-slots", body, 409)
	body["replacement_slots"] = remaining
	f.call(t, "control-slots", body, 200)
	for _, row := range list()["serial_bindings"].([]any) {
		b := row.(object)
		if b["controller_current"] != true || b["serial"] == "BOARD-1" && b["allow_agent"] != false {
			t.Fatal(b)
		}
	}
	fresh.expect(t, "")
	f.expect(t, "")
}

func TestControllerHelpGuard(t *testing.T) {
	for _, name := range []string{"manual", "interactive", "prompt", "custom-baud", "ready", "silence", "changed-type", "changed-client", "missing-id"} {
		t.Run(name, func(t *testing.T) {
			f := apiStation(t, false)
			p, a := f.consolePort(t, "port-"+name, name)
			if a.callout == "" {
				a.callout = fixtureCallout
			}
			evidence := observedCallout{instance: a.callout, controller: true, controllerID: a.controller.identity}
			f.s.callouts = func(context.Context, []stationuart.Port) map[string]observedCallout {
				return map[string]observedCallout{p.port.Device: evidence}
			}
			switch name {
			case "changed-type":
				evidence.controller = false
			case "changed-client":
				evidence.instance = "181:171:7"
			case "missing-id":
				evidence.instance = ""
			case "manual":
				copy := *a.profile.Load()
				copy.probe = "manual"
				a.profile.Store(&copy)
			case "interactive":
				a.preventProbe()
			case "prompt":
				p.feed(t, "Linux login: ")
				awaitBytes(t, a, "Linux login: ")
			case "custom-baud":
				a.settings.Baud = 9600
			case "ready":
				p.feed(t, help)
				awaitBytes(t, a, help)
			}
			data := ""
			if name == "silence" {
				data = "help\n"
			}
			if f.s.askController(a) != (data != "") {
				t.Fatal("wrong decision")
			}
			(&apiFixture{v: p}).expect(t, data)
		})
	}
}
func simulatedHA(t *testing.T) string {
	t.Helper()
	u := websocket.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, e := u.Upgrade(w, r, nil)
		if e != nil {
			return
		}
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(3 * time.Second))
		c.WriteJSON(object{"type": "auth_required"})
		var auth object
		if c.ReadJSON(&auth) != nil || auth["access_token"] != "demo-secret" {
			return
		}
		c.WriteJSON(object{"type": "auth_ok"})
		for _, rows := range [][]object{
			{{"area_id": "lab", "name": "台架"}}, {{"id": "boardctl", "name": "board", "area_id": "lab"}},
			{{"device_id": "boardctl", "platform": "esphome", "entity_id": "button.demo_board_0_reset"}, {"device_id": "boardctl", "platform": "esphome", "entity_id": "button.demo_board_0_fastboot_mode"}, {"device_id": "boardctl", "platform": "esphome", "entity_id": "button.demo_board_0_power_key"}, {"device_id": "boardctl", "platform": "esphome", "entity_id": "number.demo_board_0_power_key_duration"}},
		} {
			var list object
			if c.ReadJSON(&list) != nil {
				return
			}
			if e = c.WriteJSON(object{"type": "result", "id": list["id"], "success": true, "result": rows}); e != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestControllerNetworkInventory(t *testing.T) {
	f := apiStation(t, false)
	origin := simulatedHA(t)
	scan := object{"action": "discover", "origin": origin + "/", "revision": "", "token": "demo-secret"}
	preview := f.call(t, "control-slots", scan, 200)
	if preview["scan"] != "" || len(preview["slots"].([]any)) != 0 {
		t.Fatal("preview permitted editing")
	}
	scan["controller"] = "boardctl"
	result := f.call(t, "control-slots", scan, 200)
	row := result["slots"].([]any)[0].(object)
	key := "boardctl/0"
	if row["area"] != "台架" || row["timed_power"] != true || row["slot_digest"] != slotDigest(origin, key) {
		t.Fatal(row)
	}
	m := object{"action": "save", "scan": result["scan"], "changes": object{key: object{"serial": "BOARD-1", "allow_agent": false}}}
	f.call(t, "control-slots", m, 400)
	m["revision"] = result["revision"]
	held := object{"serial": "BOARD-1", "scope": "board", "client_id": "fixture", "owner": "fixture"}
	claim := f.call(t, "input-claim", held, 200)
	f.call(t, "control-slots", m, 423)
	held["execution_lease"] = claim["execution_lease"]
	f.call(t, "input-release", held, 200)
	saved := f.call(t, "control-slots", m, 200)
	f.call(t, "control-slots", m, 409)
	cfg, e := stationconfig.Load(stationconfig.Path(f.s.config.Base))
	if e != nil || cfg.Revision != saved["revision"] || haToken(child(wiringDocument(cfg), "home_assistant", origin), "boardctl") != "demo-secret" {
		t.Fatal("readback", e)
	}
	recovered := f.call(t, "control-slots", object{"action": "saved", "origin": origin, "controller": "boardctl"}, 200)
	row = recovered["slots"].([]any)[0].(object)
	if row["present"] != false || row["allow_agent"] != false || row["occupied_online"] != true || row["serial"] != "BOARD-1" {
		t.Fatal(row)
	}
	list := f.call(t, "control-slots", object{}, 200)
	for _, v := range []object{preview, result, list, recovered} {
		b, _ := json.Marshal(v)
		if bytes.Contains(b, []byte("demo-secret")) {
			t.Fatal("credential leaked")
		}
	}
	m["revision"] = saved["revision"]
	m["scan"] = recovered["scan"]
	m["changes"] = object{key: object{"serial": "BOARD-1", "allow_agent": true}}
	f.call(t, "control-slots", m, 200)
	if _, _, b := activeSlot(child(*f.s.wiring.Load(), "home_assistant"), "BOARD-1"); b["allow_agent"] != true {
		t.Fatal("unchanged permission")
	}
	if _, e := haInventory(nil, []object{{"id": "a"}}, []object{{"device_id": "a", "platform": "esphome", "entity_id": "button.board_0_reset"}, {"device_id": "a", "platform": "esphome", "entity_id": "button.same_board_0_reset"}}); e == nil || !strings.Contains(e.Error(), "重复") {
		t.Fatal(e)
	}
}

func TestSlotSavePermission(t *testing.T) {
	f := apiStation(t, false)
	origin := simulatedHA(t)
	key := "boardctl/0"
	scan := f.call(t, "control-slots", object{"action": "discover", "origin": origin, "controller": "boardctl", "token": "demo-secret"}, 200)
	slot := object{"action": "retry-slot-save", "origin": origin, "key": key, "serial": "BOARD-1", "expected_serial": ""}
	f.call(t, "control-slots", slot, 400)
	slot["allow_agent"] = false
	if m := f.call(t, "control-slots", slot, 200); m["reason"] != "token-not-saved" {
		t.Fatal(m)
	}
	edit := object{"action": "save", "revision": scan["revision"], "scan": scan["scan"], "changes": object{key: object{"serial": "BOARD-1", "allow_agent": false}}}
	saved := f.call(t, "control-slots", edit, 200)
	slot["allow_agent"] = true
	if m := f.call(t, "control-slots", slot, 200); m["reason"] != "wiring-changed" {
		t.Fatal(m)
	}
	slot["expected_serial"] = "BOARD-1"
	if m := f.call(t, "control-slots", slot, 200); m["state"] != "saved" || m["revision"] != saved["revision"] {
		t.Fatal(m)
	}
	if _, _, v := activeSlot(child(*f.s.wiring.Load(), "home_assistant"), "BOARD-1"); v["allow_agent"] != false {
		t.Fatal(v)
	}
	ref := slotRef{origin, key}
	r := request{ctx: t.Context()}
	if m := f.s.saveIdentified(r, slotSave{slotRef: ref, revision: text(scan, "revision"), serial: "BOARD-1"}); m["reason"] != "wiring-changed" {
		t.Fatal(m)
	}
	if m := f.s.savePairing(r, object{"origin": origin, "key": key, "slot_digest": "older"}, "BOARD-1", ""); m["reason"] != "wiring-changed" {
		t.Fatal(m)
	}
}
