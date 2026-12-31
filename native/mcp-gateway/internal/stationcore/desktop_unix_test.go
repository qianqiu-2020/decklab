//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"github.com/gorilla/websocket"
)

func desktopFixture(t *testing.T) *apiFixture {
	t.Helper()
	for _, name := range []string{"HARDWARE", "FLASH", "PROFILES", "DESKTOP", "AGENT_TOKENS_FILE", "DESKTOP_WORKER"} {
		t.Setenv("DECKLAB_"+name, "")
	}
	return apiStation(t, false)
}

func TestDesktopNativeConfigure(t *testing.T) {
	f := desktopFixture(t)
	list := func() object { return f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200) }
	first := list()
	if first["supported"] != false {
		t.Fatal("new board should have no binding")
	}
	config := object{"serial": f.a.serial(), "revision": first["setup"].(object)["revision"], "provider": "rdp", "transport": "network", "host": "example.test", "port": 3389, "username": "operator", "password": "synthetic-value", "allow_agent": false}
	saved := f.call(t, "desktop/configure", config, 200)
	raw, _ := json.Marshal(saved)
	if bytes.Contains(raw, []byte("synthetic-value")) || bytes.Contains(raw, []byte("secret_url")) {
		t.Fatal("private configuration escaped")
	}
	f.call(t, "desktop/configure", config, 409)
	config["revision"] = saved["setup"].(object)["revision"]
	config["reuse_password"] = true
	delete(config, "password")
	config["host"] = "other.example.test"
	f.call(t, "desktop/configure", config, 409)
	config["host"] = "example.test"
	f.call(t, "desktop/configure", config, 200)
	agent := f.call(t, "desktop/open", object{"actor": "test-agent", "serial": f.a.serial()}, 404)
	if agent["details"] != nil {
		t.Fatal("unauthorized request reached worker")
	}
}

func TestTitanXDesktopAccessUsesActiveSettings(t *testing.T) {
	f := desktopFixture(t)
	sn := f.a.serial()
	check := func(path string, want any) {
		t.Helper()
		result := f.call(t, path, nil, 200)
		raw, _ := json.Marshal(result)
		for _, secret := range []string{"synthetic-value", "example.test", "secret_url", "allow_agent"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Fatal("desktop configuration escaped the access summary")
			}
		}
		for _, r := range result["devices"].([]any) {
			row := r.(object)
			if row["serial"] == sn {
				if row["desktop_access"] != want {
					t.Fatalf("got access %v, want %v", row["desktop_access"], want)
				}
				return
			}
		}
		t.Fatal("board missing")
	}
	const endpoint = "devices?desktop_access=1&session_activity=1"
	check(endpoint, "allowed")
	setup := f.call(t, "desktop/sessions?serial="+sn, nil, 200)["setup"].(object)
	config := object{"serial": sn, "revision": setup["revision"], "provider": "rdp", "transport": "network",
		"host": "example.test", "port": 3389, "username": "operator", "password": "synthetic-value", "allow_agent": false}
	saved := f.call(t, "desktop/configure", config, 200)
	check(endpoint, "disabled")
	delete(config, "allow_agent")
	config["revision"] = saved["setup"].(object)["revision"]
	saved = f.call(t, "desktop/configure", config, 200)
	check(endpoint, "disabled")
	if f.s.checkTeamDesktop(sn) == nil {
		t.Fatal("a disabled desktop was available to team cases")
	}
	config["revision"], config["allow_agent"] = saved["setup"].(object)["revision"], true
	f.call(t, "desktop/configure", config, 200)
	check(endpoint, "allowed")
	check("devices", nil)
	for _, actor := range []string{"web", "fixture-agent"} {
		req, err := http.NewRequest(http.MethodGet, f.server.URL+"/api/"+endpoint, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-DeckLab-Actor", actor)
		req.Header.Set("X-DeckLab-Owner", "0")
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || !bytes.Contains(raw, []byte(sn)) ||
			bytes.Contains(raw, []byte("desktop_access")) || bytes.Contains(raw, []byte("session_active")) || bytes.Contains(raw, []byte("task_busy")) || bytes.Contains(raw, []byte("session_counts")) || bytes.Contains(raw, []byte("serial_input_owner")) || bytes.Contains(raw, []byte("desktop_activity")) ||
			bytes.Contains(raw, []byte("task_activity")) || bytes.Contains(raw, []byte("transfer_activity")) {
			t.Fatalf("unexpected directory for non-owner %s, status %d", actor, resp.StatusCode)
		}
	}
	if f.s.desktops.get(sn) != nil {
		t.Fatal("reading the policy opened a desktop")
	}
}

func TestTitanXTaskActivityTracksDelegatedRecovery(t *testing.T) {
	f := desktopFixture(t)
	id, sn := randomID(), f.a.serial()
	origin := strings.Repeat("a", 64)
	advance := func(q stationtask.TeamRun) {
		t.Helper()
		q.Actor, q.TaskID = "web", id
		if _, err := f.s.registry.Team(t.Context(), q); err != nil {
			t.Fatal(q.Action, err)
		}
	}
	check := func(path string, want any) {
		t.Helper()
		res := f.call(t, path, nil, 200)
		raw, _ := json.Marshal(res)
		if bytes.Contains(raw, []byte(id)) || bytes.Contains(raw, []byte(origin)) {
			t.Fatal("task details in device directory")
		}
		for _, entry := range res["devices"].([]any) {
			row := entry.(object)
			if row["serial"] == sn {
				if row["busy"] != false || row["session_active"] == true || row["task_busy"] != want {
					t.Fatalf("operation %v, session %v, task %v (want %v)", row["busy"], row["session_active"], row["task_busy"], want)
				}
				return
			}
		}
		t.Fatal("board missing")
	}
	const endpoint = "devices?session_activity=1"
	check(endpoint, false)
	advance(stationtask.TeamRun{Action: "accept", Serial: sn, ConnectionID: f.a.id,
		RequestID: "fixture-plan", InputDigest: strings.Repeat("b", 64), CaseID: 1, Rounds: 1,
		PlatformDevice: "remote", PlatformOrigin: origin, Delegated: new(true), Limit: 1})
	check(endpoint, true)
	advance(stationtask.TeamRun{Action: "claim"})
	result, _ := json.Marshal(object{"source": "titanx", "case_id": 1, "platform_device": "remote", "platform_plan": "DeckLab-" + id})
	advance(stationtask.TeamRun{Action: "creating", Result: result})
	advance(stationtask.TeamRun{Action: "created", PlatformID: 42})
	advance(stationtask.TeamRun{Action: "issue", PlatformID: 42})
	check(endpoint, true)
	advance(stationtask.TeamRun{Action: "finish", Error: "lost response"})
	check(endpoint, true)
	check("devices", nil)
	advance(stationtask.TeamRun{Action: "recover", AttemptID: "fixture-plan", Reason: "platform stopped",
		PlatformID: 42, PlatformStatus: new(2), PlatformOrigin: origin, WorkerActive: new(false)})
	check(endpoint, false)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	row := object{"serial": sn}
	f.s.describeSessionActivity(ctx, []object{row})
	if _, ok := row["task_busy"]; ok {
		t.Fatal("cancelled registry read reported task activity")
	}
}

func TestTitanXActivityIncludesQuietSessions(t *testing.T) {
	f := desktopFixture(t)
	sn := f.a.serial()
	check := func(path string, want any) {
		t.Helper()
		for _, r := range f.call(t, path, nil, 200)["devices"].([]any) {
			row := r.(object)
			if row["serial"] == sn {
				if row["session_active"] != want {
					t.Fatalf("got activity %v, want %v", row["session_active"], want)
				}
				return
			}
		}
		t.Fatal("board missing")
	}
	const endpoint = "devices?session_activity=1"
	check(endpoint, false)
	if !f.a.shells.reserve(1) {
		t.Fatal("failed to reserve a shell")
	}
	check(endpoint, true)
	f.a.shells.release()
	h := &shell{sid: "quiet", kind: "adb", v: view{a: f.a, b: f.a.board}}
	f.a.shells.add(h)
	defer f.a.shells.remove(h)
	check(endpoint, true)
	if counts := child(f.call(t, endpoint, nil, 200)["devices"].([]any)[0].(object), "session_counts"); counts["adb"] != float64(1) || len(counts) != 1 {
		t.Fatalf("expected a single ADB session, got %v", counts)
	}
	check("devices", nil)
	f.a.shells.remove(h)
	check(endpoint, false)
	p := &f.s.desktops
	p.mu.Lock()
	p.boards = map[string]*desktopSession{sn: {serial: sn}}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.boards, sn)
		p.mu.Unlock()
	}()
	check(endpoint, true)
}

// A tiny synthetic RFB endpoint for the actual native worker binary. The
// service only accepts a single loopback connection and sends a 4 x 3 image.
func desktopRFB(t *testing.T) (int, <-chan []byte) {
	t.Helper()
	listener, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	events := make(chan []byte, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		c, e := listener.Accept()
		if e != nil {
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(12 * time.Second))
		serveDesktopRFB(c, c, events)
	}()
	t.Cleanup(func() {
		listener.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("desktop worker connection retained")
		}
	})
	return listener.Addr().(*net.TCPAddr).Port, events
}
func serveDesktopRFB(input io.Reader, output io.Writer, events chan<- []byte) {
	in := bufio.NewReader(input)
	exchange := func(data []byte, count int64) bool {
		if _, e := output.Write(data); e != nil {
			return false
		}
		_, e := io.CopyN(io.Discard, in, count)
		return e == nil
	}
	header := make([]byte, 24)
	header[1], header[3] = 4, 3
	if !exchange([]byte("RFB 003.008\n"), 12) || !exchange([]byte{1, 1}, 1) || !exchange(make([]byte, 4), 1) || !exchange(header, 40) {
		return
	}
	for {
		kind, e := in.ReadByte()
		if e != nil {
			return
		}
		n := map[byte]int{3: 9, 4: 7, 5: 5, 6: 7}[kind]
		if n == 0 {
			return
		}
		msg := make([]byte, n+1)
		msg[0] = kind
		if _, e = io.ReadFull(in, msg[1:]); e != nil {
			return
		}
		if kind == 3 {
			if msg[1] == 1 {
				continue
			}
			data := []byte{3, 0, 0, 0, 0, 0, 0, 2, 'A', 0xe9, 0, 0, 0, 1, 0, 0, 0, 0, 0, 4, 0, 3, 0, 0, 0, 0}
			if _, e = output.Write(append(data, bytes.Repeat([]byte{56, 99, 255, 0}, 12)...)); e != nil {
				return
			}
			continue
		}
		if kind == 6 {
			size := binary.BigEndian.Uint32(msg[4:])
			if size > 32768 {
				return
			}
			body := make([]byte, size)
			if _, e = io.ReadFull(in, body); e != nil {
				return
			}
			msg = append(msg, body...)
		}
		select {
		case events <- msg:
		default:
			return
		}
	}
}

func openSynthetic(t *testing.T) (*apiFixture, object, <-chan []byte) {
	return openSyntheticFor(t, "web")
}
func openSyntheticFor(t *testing.T, actor string) (*apiFixture, object, <-chan []byte) {
	t.Helper()
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	port, events := desktopRFB(t)
	f := desktopFixture(t)
	f.s.config.DesktopWorker = path
	base := object{"serial": f.a.serial(), "client_id": "tabA", "actor": actor}
	setup := f.call(t, "desktop/sessions?serial="+f.a.serial(), nil, 200)["setup"].(object)
	config := object{"serial": f.a.serial(), "revision": setup["revision"], "provider": "vnc", "host": "127.0.0.1", "port": port, "allow_agent": true}
	f.call(t, "desktop/configure", config, 200)
	sess := f.call(t, "desktop/open", base, 200)["session"].(object)
	if sess["connection_id"] != f.a.id || sess["provider"] != "vnc" || sess["transport"] != "network" {
		t.Fatal("wrong desktop identity")
	}
	base["sid"] = sess["id"]
	f.call(t, "desktop/configure", config, 423)
	return f, base, events
}

func TestDesktopNativeUSBWayVNC(t *testing.T) {
	// The fake ADB client below starts this same test binary as an RFB
	// peer. No adb server, forwarding rule or attached device is used.
	if os.Getenv("DECKLAB_TEST_RFB_STDIN") == "1" {
		serveDesktopRFB(os.Stdin, os.Stdout, make(chan []byte, 8))
		return
	}
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	peer, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, adb, base := desktopUSBFixture(t, "lxqt-initial")
	f.s.config.DesktopWorkerResolver = nil
	f.s.config.DesktopWorker = path
	t.Setenv("DECKLAB_TEST_RFB_PEER", peer)
	t.Setenv("DECKLAB_TEST_RFB_BOOT", sampleBoot)
	const script = `#!/bin/sh
[ "$#" = 5 ] && [ "$1" = -t ] && [ "$2" = 8 ] && [ "$3" = shell ] && [ "$4" = -T ] || exit 1
[ "$ADB_SERVER_SOCKET" = tcp:5037 ] || exit 2
case "$5" in
  *BOARD-1*"$DECKLAB_TEST_RFB_BOOT"*python3*) ;;
  *) exit 3 ;;
esac
export DECKLAB_TEST_RFB_STDIN=1
exec "$DECKLAB_TEST_RFB_PEER" -test.run '^TestDesktopNativeUSBWayVNC$' -test.timeout=20s
`
	client := filepath.Join(t.TempDir(), "adb")
	if err := os.WriteFile(client, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f.s.desktops.adbPath = func() string { return client }
	request := autoDesktopRequest(t, f, base)
	open := func() object { return child(f.call(t, "desktop/quick-open", request, 200), "session") }
	session := open()
	if session["provider"] != "vnc" || session["transport"] != "usb" || session["identified_via"] != "adb" {
		t.Fatal("wrong USB desktop attachment")
	}
	if open()["id"] != session["id"] || adb.count.Load() != 1 {
		t.Fatal("repeated opening did not reuse the original connection")
	}
	id := text(session, "id")
	frame := child(f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+id+"&client_id=panel", nil, 200), "frame")
	if frame["width"] != float64(4) || frame["height"] != float64(3) {
		t.Fatal("missing RFB display")
	}
	base["sid"] = id
	input := maps.Clone(base)
	input["action"], input["frame_id"], input["request_id"] = "click", frame["id"], "wayvnc-click"
	input["x"], input["y"], input["button"] = 2, 1, "right"
	receipt := f.call(t, "desktop/input", input, 202)
	job := f.waitJob(t, text(child(receipt, "task"), "id"))
	if job["state"] != "completed" || job["outcome"] != "acknowledged" || child(job, "result")["desktop_route"] != "vnc-usb" {
		t.Fatal("missing VNC USB input receipt")
	}
	f.call(t, "desktop/close", base, 200)
	if f.s.desktops.get(f.a.serial()) != nil || adb.count.Load() != adb.closed.Load() {
		t.Fatal("desktop or ADB channel not closed")
	}
	f.expect(t, "")
}

func TestDesktopNativeLifecycle(t *testing.T) {
	f, base, events := openSynthetic(t)
	other := maps.Clone(base)
	other["client_id"] = "tabB"
	f.call(t, "desktop/open", other, 423)
	f.call(t, "desktop/close", other, 403)
	f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(base, "sid")+"&client_id=tabB", nil, 403)
	get := func() string {
		frame := f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(base, "sid")+"&client_id=tabA", nil, 200)["frame"].(object)
		if frame["width"] != float64(4) || frame["height"] != float64(3) {
			t.Fatal("wrong screenshot geometry")
		}
		return text(frame, "id")
	}
	send := func(data object) object {
		accepted := f.call(t, "desktop/input", data, 202)
		return f.waitJob(t, text(accepted["task"].(object), "id"))
	}
	cmd := maps.Clone(base)
	cmd["action"], cmd["frame_id"], cmd["request_id"] = "click", get(), "desktop-first"
	cmd["x"], cmd["y"], cmd["button"] = 2, 1, "right"
	current := get()
	if task := send(cmd); task["state"] != "failed" || task["outcome"] != "not-issued" {
		t.Fatal(task["state"], task["outcome"])
	}
	cmd["frame_id"], cmd["request_id"] = current, "desktop-next"
	preview := f.call(t, "desktop/preview?serial="+f.a.serial()+"&connection_id="+f.a.id, nil, 200)
	if preview["state"] != "watching" || preview["frame"] != nil || preview["session"] != nil {
		t.Fatal("spectator gained authority")
	}
	task := send(cmd)
	if task["state"] != "completed" || task["outcome"] != "acknowledged" || task["result"].(object)["desktop_route"] != "vnc-network" {
		t.Fatalf("incorrect desktop task: %v", task)
	}
	for _, mask := range []byte{0, 4, 0} {
		select {
		case msg := <-events:
			if !bytes.Equal(msg, []byte{5, mask, 0, 2, 0, 1}) {
				t.Fatal("wrong mouse input")
			}
		case <-time.After(time.Second):
			t.Fatal("missing mouse input")
		}
	}
	current = get()
	if send(cmd)["id"] != task["id"] {
		t.Fatal("repeated command lost original receipt")
	}
	cmd["x"] = 1
	f.call(t, "desktop/input", cmd, 409)
	clip := maps.Clone(base)
	clip["action"], clip["frame_id"], clip["connection_id"] = "read", current, f.a.id
	if resp := f.call(t, "desktop/clipboard", clip, 200); resp["text"] != "Aé" {
		t.Fatal("clipboard text missing")
	}
	clip["action"], clip["text"], clip["request_id"] = "write", "测试", "desktop-clip"
	f.call(t, "desktop/clipboard", clip, 400)
	clip["text"] = "private clipboard"
	accepted := f.call(t, "desktop/clipboard", clip, 202)
	receipt := f.waitJob(t, text(accepted["task"].(object), "id"))
	raw, _ := json.Marshal(receipt)
	if bytes.Contains(raw, []byte("private clipboard")) || receipt["result"].(object)["application_result"] != "clipboard-only" {
		t.Fatal("unsafe clipboard receipt")
	}
	select {
	case msg := <-events:
		if msg[0] != 6 || string(msg[8:]) != "private clipboard" {
			t.Fatal("unexpected replay or clipboard value")
		}
	case <-time.After(time.Second):
		t.Fatal("missing clipboard input")
	}
	if f.a.input.owner() != nil || f.a.desktopInput.Load() == nil {
		t.Fatal("desktop affected UART input")
	}
	other["takeover"], other["connection_id"] = true, f.a.id
	f.call(t, "desktop/close", other, 200)
	if f.a.input.owner() != nil || f.a.desktopInput.Load() != nil {
		t.Fatal("input owner leaked")
	}
}

func (f *apiFixture) checkDesktopActivity(t *testing.T, mode string) {
	t.Helper()
	until := time.Now().Add(time.Second)
	for {
		row := f.call(t, "devices?session_activity=1", nil, 200)["devices"].([]any)[0].(object)
		projection := child(row, "desktop_activity")
		if mode == "" {
			if projection != nil || child(row, "session_counts")["desktop"] != nil {
				t.Fatal("stale desktop", projection)
			}
			return
		}
		if projection["mode"] == "busy" && time.Now().Before(until) {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		if projection["mode"] != mode || projection["client_id"] != "tabA" || projection["provider"] != "vnc" ||
			projection["transport"] != "network" || len(projection) != 5 || child(row, "session_counts")["desktop"] != float64(1) ||
			(f.a.desktopInput.Load() != nil) != (mode == "control") {
			t.Fatal("desktop/keyboard mismatch", projection, mode)
		}
		return
	}
}

func TestAutoReturnWithDesktopViewer(t *testing.T) {
	f, base, _ := openSynthetic(t)
	f.checkDesktopActivity(t, "connected")
	data := object{"serial": f.a.serial(), "connection_id": f.a.id, "scope": "board", "client_id": "different"}
	f.call(t, "input-claim", data, 200)
	f.expireLeaseRow(t, "UPDATE board_input_owners SET expires=1")
	f.s.expireDueLeases(epoch() + 600)
	if f.call(t, "input-owner?serial="+f.a.serial(), nil, 200)["input_owner"] != nil {
		t.Fatal("idle desktop kept the board reservation")
	}
	f.checkDesktopActivity(t, "connected")
	f.call(t, "desktop/close", base, 200)
	f.checkDesktopActivity(t, "")
}

func TestDesktopNativeSeparateInputs(t *testing.T) {
	for _, peer := range []string{"raw", "same-tab", "desktop-first", "serial", "ssh", "adb"} {
		t.Run(peer, func(t *testing.T) {
			f, base, _ := openSynthetic(t)
			var arg object
			serialKeyboard := func(client string) object {
				raw := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": client}
				raw["id"] = child(f.call(t, "input-claim", raw, 200), "input_owner")["id"]
				return raw
			}
			switch peer {
			case "raw":
				arg = serialKeyboard("uart")
			case "same-tab":
				arg = serialKeyboard("tabA")
			case "desktop-first":
				// Acquire and release UART while remote control is still live.
			default:
				arg = f.channelClaim(t, peer)
			}
			frame := child(f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(base, "sid")+"&client_id=tabA", nil, 200), "frame")
			cmd := maps.Clone(base)
			cmd["frame_id"], cmd["action"], cmd["request_id"], cmd["keys"] = frame["id"], "key", "desktop-independent", []string{"a"}
			// A physical UART writer may hold this lock for a full command.
			done := func() object {
				f.a.write.Lock()
				defer f.a.write.Unlock()
				task := child(f.call(t, "desktop/input", cmd, 202), "task")
				return f.waitJob(t, text(task, "id"))
			}()
			if done["state"] != "completed" {
				t.Fatal(done["error"])
			}
			f.checkDesktopActivity(t, "control")
			if peer == "desktop-first" {
				f.call(t, "input-release", serialKeyboard("uart"), 200)
				f.checkDesktopActivity(t, "control")
			}
			f.call(t, "desktop/close", base, 200)
			if f.a.desktopInput.Load() != nil {
				t.Fatal("stale desktop control")
			}
			// A successful release of the exact original ID proves desktop
			// control and close neither took nor released this peer's input.
			if arg != nil {
				f.call(t, "input-release", arg, 200)
			}
		})
	}
}

func TestDesktopNativeStream(t *testing.T) {
	f, base, events := openSynthetic(t)
	raw := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "uart"}
	raw["id"] = child(f.call(t, "input-claim", raw, 200), "input_owner")["id"]
	defer f.call(t, "input-release", raw, 200)
	addr := "ws" + strings.TrimPrefix(f.server.URL, "http") + "/api/desktop/stream?" + url.Values{"key": {f.a.key()}, "sid": {text(base, "sid")}, "client_id": {"tabA"}}.Encode()
	for _, protocol := range []string{desktopControl, desktopView} {
		dial := websocket.Dialer{Subprotocols: []string{protocol}}
		ws, resp, e := dial.Dial(addr, http.Header{"Origin": {f.server.URL}, "X-Decklab-Desktop-Origin": {f.server.URL}, "X-Decklab-Owner": {"1"}})
		if e != nil {
			if resp != nil {
				resp.Body.Close()
				t.Fatal(e, resp.StatusCode)
			}
			t.Fatal(e)
		}
		defer ws.Close()
		ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		read := func(kind string) object {
			t.Helper()
			for {
				var result object
				if e := ws.ReadJSON(&result); e != nil {
					t.Fatal(e)
				}
				if kind != "frame" && result["type"] == "frame" && result["reset"] == false {
					continue
				}
				if result["type"] != kind {
					t.Fatalf("want %s got %v", kind, result["type"])
				}
				return result
			}
		}
		if read("ready")["view_only"] != (protocol == desktopView) {
			t.Fatal("wrong stream privilege")
		}
		if protocol == desktopView {
			f.checkDesktopActivity(t, "view")
		} else {
			f.checkDesktopActivity(t, "connected")
		}
		frame := read("frame")
		if frame["reset"] != true || frame["rect_width"] != float64(4) {
			t.Fatal("incomplete initial frame")
		}
		ws.WriteJSON(object{"type": "observed", "frame_id": frame["frame_id"], "sequence": frame["sequence"]})
		read("observed")
		ws.WriteJSON(object{"type": "input", "seq": 1, "event": object{"type": "pointer", "buttons": 1, "x": 1, "y": 1}, "frame_id": frame["frame_id"]})
		if protocol == desktopView {
			read("error")
		} else {
			read("ack")
			f.checkDesktopActivity(t, "control")
			if f.a.input.owner()["id"] != raw["id"] {
				t.Fatal("live input took over UART")
			}
			select {
			case msg := <-events:
				if msg[0] != 5 || msg[1] != 1 {
					t.Fatal("live pointer not pressed")
				}
			case <-time.After(time.Second):
				t.Fatal("pointer missing")
			}
			ws.WriteJSON(object{"type": "release_all", "seq": 2})
			if read("ack")["release_confirmed"] != true {
				t.Fatal("release unconfirmed")
			}
			f.checkDesktopActivity(t, "connected")
			if read("frame")["frame_id"] == frame["frame_id"] {
				t.Fatal("release did not fence stale observations")
			}
			select {
			case msg := <-events:
				if msg[0] != 5 || msg[1] != 0 {
					t.Fatal("pointer not released")
				}
			case <-time.After(time.Second):
				t.Fatal("missing release")
			}
		}
		ws.Close()
		d := f.s.desktops.get(f.a.serial())
		if d == nil {
			t.Fatal("normal stream teardown closed the desktop")
		}
		d.mu.Lock()
		done := d.streamDone
		d.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("stream did not release")
			}
		}
	}
	select {
	case <-events:
		t.Fatal("view-only stream sent input")
	default:
	}
	f.call(t, "desktop/close", base, 200)
}

func TestDesktopNativeRevocation(t *testing.T) {
	f, base, _ := openSyntheticFor(t, "shared-agent/1234567890abcdef")
	actor := text(base, "actor")
	get := "desktop/frame?serial=" + f.a.serial() + "&sid=" + text(base, "sid")
	req, e := http.NewRequest("GET", f.server.URL+"/api/"+get, nil)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("X-DeckLab-Actor", actor)
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	var reply object
	e = json.NewDecoder(resp.Body).Decode(&reply)
	resp.Body.Close()
	if e != nil || resp.StatusCode != 200 {
		t.Fatal("agent frame rejected", e)
	}
	cmd := maps.Clone(base)
	cmd["frame_id"], cmd["action"], cmd["request_id"], cmd["keys"] = reply["frame"].(object)["id"], "key", "desktop-agent", []string{"a"}
	task := f.call(t, "desktop/input", cmd, 202)["task"].(object)
	done := f.waitJob(t, text(task, "id"))
	if done["state"] != "completed" || f.a.desktopInput.Load() == nil || f.a.input.owner() != nil {
		t.Fatal("missing agent input receipt or owner", done["error"])
	}
	f.call(t, "agent-revoke", object{"actor": actor, "revocation_generation": 1}, 200)
	if f.a.input.owner() != nil || f.a.desktopInput.Load() != nil || f.s.desktops.get(f.a.serial()) != nil {
		t.Fatal("revocation left an active desktop")
	}
	f.call(t, "desktop/open", base, 403)
}

func TestDesktopNativeBoardExpiry(t *testing.T) {
	for _, scenario := range []string{"lease-input", "independent-input", "view"} {
		t.Run(scenario, func(t *testing.T) {
			f, base, _ := openSynthetic(t)
			claim := object{"serial": f.a.serial(), "scope": "board", "connection_id": f.a.id, "client_id": "tabA"}
			session := f.s.desktops.get(f.a.serial())
			press := func(proof any) {
				cmd := maps.Clone(base)
				if proof != nil {
					cmd["execution_lease"] = proof
				}
				frame := child(f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(base, "sid")+"&client_id=tabA", nil, 200), "frame")
				cmd["frame_id"], cmd["action"], cmd["request_id"], cmd["keys"] = frame["id"], "key", "expiry-input", []string{"a"}
				row := child(f.call(t, "desktop/input", cmd, 202), "task")
				if task := f.waitJob(t, text(row, "id")); task["state"] != "completed" {
					t.Fatal(task["error"])
				}
			}
			if scenario == "independent-input" {
				press(nil)
			}
			proof := f.call(t, "input-claim", claim, 200)["execution_lease"]
			if scenario == "lease-input" {
				press(proof)
			}
			f.expireLeaseRow(t, "UPDATE board_input_owners SET expires=1")
			f.s.expireDueLeases(epoch() + 700)
			if f.call(t, "input-owner?serial="+f.a.serial(), nil, 200)["input_owner"] != nil {
				t.Fatal("idle board was not returned")
			}
			if scenario == "lease-input" {
				select {
				case <-session.ctx.Done():
				case <-time.After(time.Second):
					t.Fatal("expired desktop controller still blocks the next reservation")
				}
				for until := time.Now().Add(2 * time.Second); f.a.desktopInput.Load() != nil && time.Now().Before(until); {
					time.Sleep(5 * time.Millisecond)
				}
				claim["client_id"] = "next"
				claim["execution_lease"] = f.call(t, "input-claim", claim, 200)["execution_lease"]
				f.call(t, "input-release", claim, 200)
			} else {
				if session.ctx.Err() != nil || (f.a.desktopInput.Load() != nil) != (scenario == "independent-input") {
					t.Fatal("unrelated desktop was interrupted")
				}
				f.call(t, "desktop/close", base, 200)
			}
		})
	}
}
func TestDesktopNativeLeaseAndStaleConnection(t *testing.T) {
	f, base, events := openSynthetic(t)
	data := object{"serial": f.a.serial(), "scope": "board", "connection_id": f.a.id, "client_id": "different"}
	lease := f.call(t, "input-claim", data, 200)["execution_lease"]
	cmd := maps.Clone(base)
	frame := f.call(t, "desktop/frame?serial="+f.a.serial()+"&sid="+text(base, "sid")+"&client_id=tabA", nil, 200)["frame"].(object)
	cmd["frame_id"], cmd["action"], cmd["request_id"], cmd["keys"] = frame["id"], "key", "desktop-blocked", []string{"a"}
	row := f.call(t, "desktop/input", cmd, 202)["task"].(object)
	if task := f.waitJob(t, text(row, "id")); task["outcome"] != "not-issued" || task["state"] != "failed" {
		t.Fatal("lease did not prevent input")
	}
	data["execution_lease"] = lease
	f.call(t, "input-release", data, 200)
	cmd["connection_id"] = randomID()
	f.call(t, "desktop/input", cmd, 404)
	select {
	case <-events:
		t.Fatal("invalid lease or connection sent input")
	default:
	}
	f.call(t, "desktop/close", base, 200)
}

func TestDesktopNativeRebootCloseReceipt(t *testing.T) {
	path := os.Getenv("DECKLAB_TEST_DESKTOP_WORKER")
	if path == "" {
		t.Skip("set DECKLAB_TEST_DESKTOP_WORKER to a locally built desktop-worker")
	}
	f := desktopFixture(t)
	f.s.config.DesktopWorker = path
	sn := f.a.serial()
	claim := object{"serial": sn, "connection_id": f.a.id, "actor": "shared-agent/1234567890abcdef", "scope": "board"}
	proof := f.call(t, "input-claim", claim, 200)["execution_lease"].(object)
	open := func() object {
		t.Helper()
		port, _ := desktopRFB(t)
		setup := f.call(t, "desktop/sessions?serial="+sn, nil, 200)["setup"].(object)
		f.call(t, "desktop/configure", object{"serial": sn, "revision": setup["revision"],
			"provider": "vnc", "host": "127.0.0.1", "port": port, "allow_agent": true}, 200)
		body := maps.Clone(claim)
		delete(body, "scope")
		body["execution_lease"] = proof
		body["sid"] = f.call(t, "desktop/open", body, 200)["session"].(object)["id"]
		return body
	}
	first := open()
	// Simulate the desktop process exiting before the Edge cleanup request.
	d := f.s.desktops.get(sn)
	d.worker.Close()
	for deadline := time.Now().Add(3 * time.Second); f.s.desktops.get(sn) != nil; {
		if time.Now().After(deadline) {
			t.Fatal("worker exit did not remove the original desktop")
		}
		time.Sleep(5 * time.Millisecond)
	}
	badProof := maps.Clone(proof)
	badProof["token"] = strings.Repeat("x", 43)
	invalid := object{"sid": "desktop-" + randomID(), "actor": "shared-agent/abcdef1234567890",
		"execution_lease": badProof, "connection_id": ""}
	for key, value := range invalid {
		other := maps.Clone(first)
		other[key] = value
		f.call(t, "desktop/close", other, 404)
	}
	unbound := maps.Clone(first)
	delete(unbound, "execution_lease")
	f.call(t, "desktop/close", unbound, 404)
	closed := f.call(t, "desktop/close", first, 200)
	if closed["ok"] != true || closed["already_closed"] != true || closed["sid"] != first["sid"] ||
		closed["serial"] != sn || closed["connection_id"] != f.a.id || closed["execution_lease"] != nil {
		t.Fatal("missing or incorrect close receipt after worker exit")
	}
	second := open()
	f.call(t, "desktop/close", first, 404)
	if current := f.s.desktops.get(sn); current == nil || current.id != second["sid"] {
		t.Fatal("a stale close affected the new desktop")
	}
	f.call(t, "desktop/close", second, 200)
	f.call(t, "desktop/close", first, 404)
	claim["execution_lease"] = proof
	f.call(t, "input-release", claim, 200)
	f.call(t, "desktop/close", second, 404)
	delete(claim, "execution_lease")
	second["execution_lease"] = f.call(t, "input-claim", claim, 200)["execution_lease"]
	f.call(t, "desktop/close", second, 404)
	claim["execution_lease"] = second["execution_lease"]
	f.call(t, "input-release", claim, 200)
}
