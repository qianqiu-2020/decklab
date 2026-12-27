//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

func modeChange(a *attachment, mode string) object {
	d := object{"key": a.key(), "serial": a.serial(), "connection_id": a.id, "by_path": a.port.Key, "client_id": "mine"}
	if mode != "" {
		d["management_mode"] = mode
	}
	return d
}

func (f *apiFixture) changeMode(t *testing.T, a *attachment, mode string) *attachment {
	t.Helper()
	res := f.call(t, "switch-mode", modeChange(a, mode), 200)
	next := f.s.ports[a.port.Key]
	if next == nil || next == a || next.device != a.device || next.id == a.id || next.id != res["connection_id"] || next.key() != res["device_key"] || next.serial() != "" || next.watch != nil || (next.portID != "") != (mode != "board") {
		t.Fatalf("unexpected mode change: %+v", res)
	}
	return next
}

func TestManagedPortMixedSwapAndReconnect(t *testing.T) {
	opts, v := prepareAPIStation(t, false, 0)
	port := virtualPort(t, opts.Directory, "COM17")
	f := openAPIStation(t, opts, v)
	pending := f.s.ports["COM17"]
	if pending == nil || pending.board != nil {
		t.Fatal("missing new serial interface")
	}
	f.call(t, "port-aliases", object{"port": "COM17", "alias": "DUT6", "revision": aliasRevision(nil), "connection_id": pending.id}, 200)
	wrong := modeChange(pending, "port")
	wrong["by_path"] = "demo"
	f.call(t, "switch-mode", wrong, 409)
	next := f.changeMode(t, pending, "port")
	id := next.portID
	see := func(a *attachment) {
		t.Helper()
		for _, raw := range f.call(t, "devices", nil, 200)["devices"].([]any) {
			d := raw.(object)
			if d["key"] != a.key() {
				continue
			}
			if d["label"] != "DUT6" || d["port_addressable"] != true || d["serial"] != "" || d["management_mode"] != "port" || d["state"] != "online" || d["needs_provisioning"] != false || d["probe_mode"] != "manual" || a.portID != id || a.watch != nil {
				t.Fatalf("missing port metadata: %v", d)
			}
			return
		}
		t.Fatal("missing port")
	}
	see(next)
	if f.s.ports["demo"] != f.a || f.a.serial() != "BOARD-1" {
		t.Fatal("other port changed")
	}
	f.call(t, "identify", object{"key": next.key(), "connection_id": next.id}, 409)
	f.call(t, "probe-settings", object{"key": next.key(), "connection_id": next.id, "mode": "linux"}, 409)
	old := object{"key": next.key(), "connection_id": next.id, "client_id": "mine", "data": "first\r"}
	agent := object{"key": next.key(), "connection_id": next.id, "actor": "device-agent/0123456789abcdef0123456789abcdef", "sid": "serial", "serial": "", "data": "version\r"}
	f.call(t, "send", object{"key": next.key(), "client_id": "mine", "data": "stale\r"}, 409)
	f.call(t, "send", old, 200)
	reader := &apiFixture{v: port}
	reader.expect(t, "first\r")
	receipt := f.call(t, "session-send", agent, 200)
	if receipt["written"] != float64(8) || receipt["ok"] != true || receipt["key"] != next.key() {
		t.Fatal(receipt)
	}
	reader.expect(t, "version\r")
	port.feed(t, "first log\r\nlogin: ")
	awaitBytes(t, next, "first log\r\nlogin: ")
	after := f.changeMode(t, next, "")
	if after.key() != next.key() || next.log.directory == after.log.directory {
		t.Fatal("port name or log segmentation lost")
	}
	see(after)
	f.call(t, "send", old, 404)
	f.call(t, "session-send", agent, 404)
	f.call(t, "switch-mode", modeChange(next, "board"), 409)
	reader.expect(t, "")
	port.feed(t, "new log\r\n")
	awaitBytes(t, after, "new log\r\n")
	archive, err := f.s.logsFor(view{a: after}, request{q: url.Values{"archive_connection": {next.id}}})
	if err != nil || len(archive.Files) == 0 {
		t.Fatalf("cannot read earlier log: %v", err)
	}
	archive.close()
	if err = os.Remove(filepath.Join(opts.Directory, "COM17")); err != nil {
		t.Fatal(err)
	}
	if err = f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	virtualPort(t, opts.Directory, "COM17")
	if err = f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	plugged := f.s.ports["COM17"]
	if plugged == nil || plugged.id == after.id || plugged.portID != id {
		t.Fatal("reattach did not preserve port")
	}
	see(plugged)
	if err = f.s.Close(); err != nil {
		t.Fatal(err)
	}
	s := newTestStation(t, opts)
	if err = s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	restarted := s.ports["COM17"]
	if restarted == nil || restarted.portID != id || restarted.id == plugged.id || restarted.serial() != "" || restarted.watch != nil {
		t.Fatal("restart did not preserve port")
	}
}

func TestManagedPortFromBoardAndBack(t *testing.T) {
	f := apiStation(t, false)
	q := modeChange(f.a, "port")
	if _, err := f.s.prepareSwitch(request{actor: "web", ctx: t.Context(), data: q}); err == nil {
		t.Fatal("non-owner changed port")
	}
	f.a.write.Lock()
	f.call(t, "switch-mode", q, 423)
	f.a.write.Unlock()
	port := f.changeMode(t, f.a, "port")
	if f.s.current(view{a: f.a, b: f.a.board}) || f.s.boards["BOARD-1"] == nil {
		t.Fatal("old board still writable or history lost")
	}
	f.call(t, "switch-mode", q, 409)
	again := f.changeMode(t, port, "board")
	if again.serial() != "" || again.portID != "" || !again.armedUntil.IsZero() {
		t.Fatal("old identity inferred")
	}
	f.v.feed(t, "login: ")
	awaitBytes(t, again, "login: ")
	time.Sleep(15 * time.Millisecond)
	f.expect(t, "")
	reopened := f.changeMode(t, again, "port")
	if reopened.portID == port.portID {
		t.Fatal("stale wiring identity reused")
	}
}

func TestManagedPortArchiveLinksAcrossModes(t *testing.T) {
	f := apiStation(t, false)
	port := f.changeMode(t, f.a, "port")
	original := "sys: 0x1234\r\nold port capture\r\n"
	f.v.feed(t, original)
	awaitBytes(t, port, original)
	pending := f.changeMode(t, port, "board")
	first := f.call(t, "logs?key="+pending.key()+"&archive_connection="+port.id, nil, 200)
	file := first["files"].([]any)[0].(object)["name"].(string)
	boot := first["boots"].([]any)[0].(object)["id"].(string)
	key := port.key()
	check := func(a *attachment) {
		t.Helper()
		end := "&key=" + url.QueryEscape(a.key()) + "&view=preview&archive_key=" + key + "&archive_connection=" + port.id
		for _, path := range []string{"log?file=" + file, "boot-log?id=" + boot} {
			data := f.call(t, path+end, nil, 200)
			if !strings.Contains(fmt.Sprint(data["lines"]), "old port capture") || data["current"] == true {
				t.Fatalf("wrong archive %v", data)
			}
		}
	}
	check(pending)
	f.v.feed(t, "pending capture\r\n")
	awaitBytes(t, pending, "pending capture\r\n")
	pendingKey := pending.key()
	again := f.changeMode(t, pending, "port")
	reverse := "log?file=" + file + "&view=preview&key=" + again.key() + "&archive_key=" + pendingKey + "&archive_connection=" + pending.id
	if data := f.call(t, reverse, nil, 200); !strings.Contains(fmt.Sprint(data["lines"]), "pending capture") {
		t.Fatal(data)
	}
	board := f.changeMode(t, again, "board")
	j := &job{ctx: t.Context(), automatic: true, target: view{a: board}, s: f.s}
	if err := j.bind(object{"serial": "BOARD-1", "eeprom_serial": "BOARD-1"}, stationuart.IdentityEvidence{EEPROM: "BOARD-1", Reported: "BOARD-1", ReportedUsable: true}); err != nil {
		t.Fatal(err)
	}
	check(board)
	if keys := f.s.snapshot(view{board, board.board}, false)["archive_keys"]; !strings.Contains(fmt.Sprint(keys), key) {
		t.Fatal("archive key missing from attached board", keys)
	}
	base := "log?file=" + file + "&key=" + url.QueryEscape(board.key()) + "&view=preview&archive_connection=" + port.id
	f.call(t, base, nil, 403)
	f.call(t, base+"&archive_key="+key+"&serial=BOARD-1", nil, 403)
	f.call(t, base+"&archive_key=interface-ffffffffffffffff", nil, 404)
	f.call(t, strings.Replace(base, "view=preview", "view=lines", 1)+"&archive_key="+key, nil, 403)
	f.call(t, strings.Replace(base, port.id, randomID(), 1)+"&archive_key="+key, nil, 404)
}

func TestManagedPortParallelSerialCommands(t *testing.T) {
	opts, v := prepareAPIStation(t, false, 0)
	second := virtualPort(t, opts.Directory, "other")
	f := openAPIStation(t, opts, v)
	ports := []*attachment{f.changeMode(t, f.a, "port"), f.changeMode(t, f.s.ports["other"], "port")}
	devices := []testPort{v, second}
	tasks := [2]string{}
	for i, a := range ports {
		d := object{"connection_id": a.id, "serial": "", "key": a.key(), "client_id": "first", "kind": "serial-command", "command": "echo hello", "request_id": randomID(), "timeout": 4}
		if i == 0 {
			devices[i].feed(t, "login: ")
			awaitBytes(t, a, "login: ")
			id := text(f.call(t, "task-start", d, 202)["task"].(object), "id")
			if row := f.waitJob(t, id); row["state"] != "failed" {
				t.Fatal("command tried to log in automatically")
			}
			f.expect(t, "")
			d["request_id"] = randomID()
		}
		devices[i].feed(t, "\r\n~ # ")
		awaitBytes(t, a, []string{"login: \r\n~ # ", "\r\n~ # "}[i])
		tasks[i] = text(f.call(t, "task-start", d, 202)["task"].(object), "id")
		if tasks[i] == "" {
			t.Fatal("no task")
		}
	}
	for i, a := range ports {
		reader := *f
		reader.v = devices[i]
		wire := reader.readWire(t, tasks[i], "}\r")
		frame := regexp.MustCompile("__SD_B_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
		rc := regexp.MustCompile("__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
		if len(frame) != 2 || len(rc) != 2 {
			t.Fatal("missing frame")
		}
		f.call(t, "switch-mode", modeChange(a, "board"), 423)
		devices[i].feed(t, "__SD_B_"+frame[1]+"__\r\nhello\r\n__DECKLAB_SERIAL_RC_"+rc[1]+"__:0\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
		task := f.waitJob(t, tasks[i])
		receipt := child(task, "result", "serial_receipt")
		if task["state"] != "completed" || receipt["exit_code"] != float64(0) || receipt["stdout"] != "hello" || receipt["reservation_id"] != tasks[i] {
			t.Fatalf("unexpected port task: %v", task)
		}
		f.changeMode(t, a, "")
	}
}

func TestManagedPortFixedWiring(t *testing.T) {
	f := apiStation(t, false)
	p, c := f.consolePort(t, "controller", "TestController")
	p.feed(t, help)
	awaitBytes(t, c, help)
	console := &apiFixture{f.s, p, c, f.server, f.client}
	list := func() object { return f.call(t, "control-slots", object{"action": "list"}, 200) }
	body := object{"action": "save-serial", "controller_key": c.key(), "connection_id": c.id, "slot": 0, "allow_agent": true, "serial": "BOARD-1", "revision": list()["revision"]}
	f.call(t, "control-slots", body, 200)
	a := f.changeMode(t, f.a, "port")
	ref := portControlKey(a.portID)
	items := list()
	if len(items["pending_uarts"].([]any)) != 0 || len(items["boards"].([]any)) != 1 ||
		len(items["managed_ports"].([]any)) != 1 || items["managed_ports"].([]any)[0].(object)["port_ref"] != ref {
		t.Fatal("port registered as board or pending UART", items)
	}
	if len(f.s.boardControls("BOARD-1", "web")) != 0 || len(f.s.boardControls(ref, "agent")) != 0 || len(f.s.boardControls(ref, "web")) == 0 {
		t.Fatal("physical slot or agent grant followed the wrong target")
	}
	remove := object{"action": "remove-serial", "serial": ref, "revision": items["revision"]}
	f.call(t, "control-slots", remove, 409)
	remove["port_connections"] = object{ref: a.id}
	b := f.changeMode(t, a, "")
	f.call(t, "control-slots", remove, 409)
	remove["port_connections"] = object{ref: b.id}
	saved := f.call(t, "control-slots", remove, 200)
	body["revision"], body["serial"], body["allow_agent"] = saved["revision"], ref, false
	body["port_connections"] = object{ref: a.id}
	f.call(t, "control-slots", body, 409)
	body["port_connections"] = object{ref: b.id}
	f.call(t, "control-slots", body, 200)
	info := f.call(t, "hardware?key="+b.key()+"&connection_id="+b.id, nil, 200)
	rev := text(child(info, "wiring"), "revision")
	if rev == "" || info["controlled_download_supported"] == true {
		t.Fatal(info)
	}
	args := object{"request_id": randomID(), "client_id": "panel", "kind": "hardware-reset", "key": b.key(), "serial": "", "connection_id": b.id, "wiring_revision": rev}
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	if got := console.readWire(t, id, "status\n"); got != "status\n" {
		t.Fatal(got)
	}
	console.v.feed(t, "b0=0 b1=0 b2=0 b3=0\r\n")
	if got := console.readWire(t, id, "reset 0\n"); got != "reset 0\n" {
		t.Fatal(got)
	}
	console.v.feed(t, "ok: reset 0\r\n")
	task := f.waitJob(t, id)
	if task["state"] != "completed" || task["outcome"] != "acknowledged" {
		t.Fatal(task)
	}
	f.changeMode(t, b, "board")
	if len(list()["serial_bindings"].([]any)) != 0 || child(*f.s.wiring.Load(), "boards", ref) != nil {
		t.Fatal("stale interface wiring")
	}
}

func TestManagedPortNetworkWiring(t *testing.T) {
	f := apiStation(t, false)
	a := f.changeMode(t, f.a, "port")
	ref := portControlKey(a.portID)
	origin := simulatedHA(t)
	scan := object{"action": "discover", "origin": origin, "controller": "boardctl", "token": "demo-secret", "revision": ""}
	result := f.call(t, "control-slots", scan, 200)
	save := object{"action": "save", "scan": result["scan"], "revision": result["revision"], "changes": object{"boardctl/0": object{"serial": ref, "allow_agent": false}}}
	f.call(t, "control-slots", save, 409)
	save["port_connections"] = object{ref: a.id}
	f.call(t, "control-slots", save, 200)
	b := f.changeMode(t, a, "")
	if len(f.s.boardControls(ref, "web")) == 0 || len(f.s.boardControls(ref, "agent")) != 0 {
		t.Fatal("missing saved wiring or permission mismatch")
	}
	f.changeMode(t, b, "board")
	if len(f.s.boardControls(ref, "web")) != 0 {
		t.Fatal("port wiring survived exit")
	}
}
