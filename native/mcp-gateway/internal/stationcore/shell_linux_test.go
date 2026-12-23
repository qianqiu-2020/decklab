//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakePTY struct {
	out    chan string
	input  chan string
	resize chan [2]int
	closed chan struct{}
	once   sync.Once
	count  atomic.Int32
}

func (p *fakePTY) Receive() ([]byte, error) {
	select {
	case <-p.closed:
		return nil, io.EOF
	case line := <-p.out:
		return []byte(line), nil
	}
}
func (p *fakePTY) Send(data []byte) error {
	select {
	case <-p.closed:
		return io.ErrClosedPipe
	case p.input <- string(data):
		return nil
	}
}
func (p *fakePTY) Resize(rows, cols int) error {
	p.resize <- [2]int{rows, cols}
	return nil
}
func (p *fakePTY) Close() error { p.once.Do(func() { close(p.closed) }); return nil }
func (f *apiFixture) interactive() *fakePTY {
	p := &fakePTY{out: make(chan string, 4), input: make(chan string, 8), resize: make(chan [2]int, 2), closed: make(chan struct{})}
	f.s.config.ADB = (&simulatedCommand{}).client()
	f.s.config.ADBTerminal = func(_ context.Context, d stationadb.Device, rows, cols int) (stationadb.Terminal, error) {
		if d.Serial != "BOARD-1" || d.BootID != sampleBoot || d.Transport != "8" || cols != 120 || rows != 32 {
			return nil, stationadb.ErrChanged
		}
		p.count.Add(1)
		return p, nil
	}
	f.s.config.SSHTerminal = func(_ context.Context, o stationadb.SSHOptions, rows, cols int, check func() error) (stationadb.Terminal, error) {
		if o.Address != "192.0.2.12" && o.Address != "192.0.2.1" || cols != 120 || rows != 32 {
			return nil, stationadb.ErrSSHConnect
		}
		if e := check(); e != nil {
			return nil, e
		}
		p.count.Add(1)
		return p, nil
	}
	return p
}
func (f *apiFixture) openArgs(kind string) object {
	return object{"serial": f.a.serial(), "connection_id": f.a.id, "kind": kind + "-connect", "request_id": randomID(), "client_id": "first"}
}
func (f *apiFixture) openShell(t *testing.T, args object) string {
	t.Helper()
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	task := f.waitJob(t, id)
	result, _ := task["result"].(object)
	if task["state"] != "completed" || text(result, "sid") == "" {
		t.Fatal("open", task["state"], task["error"], task["progress"], result["code"])
	}
	if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id {
		t.Fatal("session opened twice")
	}
	return text(result, "sid")
}
func TestInteractiveAccess(t *testing.T) {
	for _, kind := range []string{"ssh", "adb"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			p := f.interactive()
			args := f.openArgs(kind)
			sid := f.openShell(t, args)
			if !strings.HasPrefix(sid, kind) || p.count.Load() != 1 {
				t.Fatal("wrong session type")
			}
			sessions := f.call(t, "sessions?serial=BOARD-1", nil, 200)["sessions"].([]any)
			if len(sessions) != 2 || sessions[1].(object)["sid"] != sid {
				t.Fatal("missing session")
			}
			p.out <- "ready\r\n# "
			path := "session?serial=BOARD-1&sid=" + url.QueryEscape(sid) + "&wait=0"
			var row object
			for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
				row = f.call(t, path, nil, 200)
				if text(row, "data") != "" {
					break
				}
				time.Sleep(5 * time.Millisecond)
			}
			if row["alive"] != true || row["data"] != "ready\r\n# " {
				t.Fatal("no output")
			}
			state := row["terminal_state"].(object)
			if state["controller"].(object)["client_id"] != "first" {
				t.Fatal("creator did not acquire PTY")
			}
			q := object{"sid": sid, "client_id": "first", "serial": "BOARD-1", "connection_id": f.a.id, "data": "uptime\n"}
			if f.call(t, "session-send", q, 200)["commands_changed"] != true || <-p.input != "uptime\n" {
				t.Fatal("write")
			}
			q["data"] = "\r"
			if f.call(t, "session-send", q, 200)["commands_changed"] != false || <-p.input != "\r" {
				t.Fatal("empty return refreshed command history")
			}
			q["data"] = "uptime\n"
			q["client_id"] = "second"
			f.call(t, "session-send", q, 409)
			q["rows"], q["cols"] = 40, 132
			if f.call(t, "session-resize", q, 200)["skipped"] != true {
				t.Fatal("peer resized before control")
			}
			q["control_revision"] = state["control_revision"]
			reply := f.call(t, "session-takeover", q, 200)
			if reply["terminal_writable"] != true {
				t.Fatal("takeover")
			}
			f.call(t, "session-release", q, 409)
			f.call(t, "session-resize", q, 200)
			if <-p.resize != [2]int{40, 132} {
				t.Fatal("wrong geometry")
			}
			q["client_id"] = "first"
			f.call(t, "session-close", q, 409)
			q["client_id"] = "second"
			q["control_revision"] = reply["terminal_state"].(object)["control_revision"]
			f.call(t, "session-release", q, 200)
			f.call(t, "session-send", q, 409)
			q["client_id"] = "first"
			q["completed"], q["exit_code"] = true, 0
			f.call(t, "session-result", q, 200)
			f.call(t, "session-close", q, 200)
			f.call(t, path, nil, 404)
			if len(p.input) != 0 {
				t.Fatal("write from outdated controller")
			}
			select {
			case <-p.closed:
			default:
				t.Fatal("wire retained")
			}
			history, e := f.s.registry.Terminal(t.Context(), stationtask.TerminalRequest{Action: "history", Serial: "BOARD-1", Limit: 20})
			if e != nil {
				t.Fatal(e)
			}
			raw, _ := json.Marshal(history.History)
			for _, v := range []string{sid, "session-takeover", "session-release", "completed"} {
				if !strings.Contains(string(raw), v) {
					t.Fatal("missing history", v)
				}
			}
		})
	}
}
func TestInteractiveSSHExplicit(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	f.interactive()
	secret := randomID()
	args := f.openArgs("ssh")
	args["ssh_user"], args["ssh_password"] = "fixture", secret
	sid := f.openShell(t, args)
	if sid == "" {
		t.Fatal("missing session")
	}
	record, e := f.s.registry.BoardLogin(t.Context(), "BOARD-1")
	if e != nil || record == nil || record.User != "fixture" || record.Password != secret {
		t.Fatal("login not saved", e)
	}
	raw, _ := json.Marshal(f.call(t, "task?request_id="+text(args, "request_id"), nil, 200))
	if strings.Contains(string(raw), secret) {
		t.Fatal("credential in task")
	}
	args["ssh_password"] = randomID()
	f.call(t, "task-start", args, 409)
}
func TestInteractiveSSHIdentifyFirst(t *testing.T) {
	f := pendingStation(t)
	f.interactive()
	args := f.openArgs("ssh")
	id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	f.sendProbe(t, id, "BOARD-1")
	task := f.waitJob(t, id)
	if task["state"] != "completed" || task["result"].(object)["serial"] != "BOARD-1" {
		t.Fatal(task["state"], task["error"], task["progress"])
	}
	if f.call(t, "task-start", args, 202)["task"].(object)["id"] != id {
		t.Fatal("pending replay")
	}
}
func TestInteractiveShellIdle(t *testing.T) {
	f := apiStation(t, false)
	p := f.interactive()
	f.s.config.TerminalIdle = 200 * time.Millisecond
	f.openShell(t, f.openArgs("adb"))
	select {
	case <-p.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("idle terminal leaked")
	}
}
func TestInteractiveADBDiagnosis(t *testing.T) {
	f := apiStation(t, false)
	p := f.interactive()
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	f.a.write.Lock()
	f.a.newline = "\r"
	f.a.write.Unlock()
	f.v.feed(t, "root@fixture:~# ")
	for until := time.Now().Add(time.Second); time.Now().Before(until) && f.a.stream.cursor() < 8; {
		time.Sleep(time.Millisecond)
	}
	args := f.openArgs("adb")
	original := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	reply := func(id, token, raw string) {
		wire := f.readWire(t, id, "}\r")
		m := regexp.MustCompile(`[0-9a-f]{24}__`).FindString(wire)
		if m == "" || !strings.Contains(wire, token) {
			t.Fatal("unexpected console operation")
		}
		f.v.feed(t, fmt.Sprintf("\r\n__SD_B_%s\r\n%s\r\n__SD_E_%s\r\nroot@fixture:~# ", m, raw, m))
	}
	reply(original, "journalctl", "adbd=running\r\ngadget=configured\r\nusb_event=closed\r\nboot_id="+sampleBoot)
	task := f.waitJob(t, original)
	if task["state"] != "failed" || task["progress"].(object)["phase"] != "adb-usb-transport-closed" {
		t.Fatal("no evidence", task["state"], task["error"], task["progress"])
	}
	delete(args, "request_id")
	args["recover_from"] = original
	recovery := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
	reply(recovery, "systemctl --no-block restart", "recovery=not-issued")
	task = f.waitJob(t, recovery)
	if task["state"] != "failed" || task["result"].(object)["code"] != "adb-recovery-not-issued" {
		t.Fatal("no refusal", task["state"], task["error"], task["progress"])
	}
	if f.call(t, "task-start", args, 202)["task"].(object)["id"] != recovery || p.count.Load() != 0 {
		t.Fatal("repeated recovery")
	}
	f.expect(t, "")
}

func (f *apiFixture) adapter(actor string) (*stationapi.Session, stationapi.Attachment) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-DeckLab-Actor", actor)
		if actor == "web" {
			r.Header.Set("X-DeckLab-Owner", "1")
		}
		f.s.ServeHTTP(w, r)
	})
	return stationapi.InProcess(h).Session("Bearer fixture", actor, "fixture-tab"), stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
}
func TestInteractiveAgentCommandAndRelease(t *testing.T) {
	for _, name := range []string{"web", "shared-agent/0123456789abcdef"} {
		t.Run(name, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			p := f.interactive()
			remote, a := f.adapter(name)
			done := make(chan bool, 1)
			go func() {
				ok := false
				defer func() { done <- ok }()
				p.out <- "root@fixture:~# "
				select {
				case line := <-p.input:
					match := regexp.MustCompile(`[a-f0-9]{24}__`).FindString(line)
					if match == "" || strings.Count(line, "echo sample") != 1 {
						return
					}
					p.out <- fmt.Sprintf("\r\n__SD_AGENT_B_%s\r\nsample\r\n__SD_AGENT_E_%s:0\r\n# ", match, match)
					ok = true
				case <-time.After(3 * time.Second):
				}
			}()
			reply, e := remote.Action(t.Context(), a, "execute_command", object{"command": "echo sample", "timeout": json.Number("3")})
			if e != nil || reply["ok"] != true || !strings.Contains(text(reply, "output"), "sample") || reply["session_closed"] != (name == "web") || reply["recording_error"] != nil || !<-done {
				t.Fatal("agent command", e, reply["error"], reply["recording_error"], reply["cleanup_error"], reply["completed"], reply["session_closed"], reply["sent"])
			}
			if name != "web" {
				reopened, e := remote.Post(t.Context(), a, "/api/ssh-connect", object{})
				if e != nil || reopened["sid"] != reply["sid"] || p.count.Load() != 1 {
					t.Fatal("agent PTY not reused", e)
				}
				revoked := f.call(t, "agent-revoke", object{"actor": name, "revocation_generation": 1}, 200)
				if revoked["sessions_closed"] != true {
					t.Fatal("revocation not finished")
				}
				select {
				case <-p.closed:
				default:
					t.Fatal("revoked PTY is still active")
				}
			}
		})
	}
}
func TestInteractiveRevokedControl(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	p := f.interactive()
	sid := f.openShell(t, f.openArgs("ssh"))
	who := "shared-agent/0123456789abcdef"
	data := object{"serial": f.a.serial(), "sid": sid, "actor": who, "control_revision": 1}
	f.call(t, "session-takeover", data, 200)
	f.call(t, "agent-revoke", object{"actor": who, "revocation_generation": 1}, 200)
	data["data"] = "blocked"
	f.call(t, "session-send", data, 403)
	data["actor"] = "web"
	data["client_id"] = "first"
	data["data"] = "ok"
	f.call(t, "session-send", data, 200)
	if len(p.input) != 1 || <-p.input != "ok" {
		t.Fatal("revoked control still in use")
	}
}

func TestInteractiveOrigin(t *testing.T) {
	for _, kind := range []string{"ssh", "adb", "guest"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			p := f.interactive()
			guest := kind == "guest"
			protocol := kind
			if guest {
				protocol = "adb"
			}
			args := f.openArgs(protocol)
			post := func(path string, data object, identity string, tabs int, status int) object {
				t.Helper()
				b, _ := json.Marshal(data)
				req, e := http.NewRequest("POST", f.server.URL+"/api/"+path, strings.NewReader(string(b)))
				if e != nil {
					t.Fatal(e)
				}
				req.Header.Set("X-DeckLab-Owner", "0")
				for i := 0; i < tabs; i++ {
					req.Header.Add("X-DeckLab-Client-Id", "tab-header")
				}
				if guest {
					req.Header.Set("X-DeckLab-ADB-Share-Creator", identity)
				} else {
					req.Header.Set("X-DeckLab-Collaborator", fmt.Sprintf("{\"name\":\"Visitor\",\"id\":%q}", identity))
				}
				resp, e := f.client.Do(req)
				if e != nil {
					t.Fatal(e)
				}
				defer resp.Body.Close()
				var m object
				if e = json.NewDecoder(resp.Body).Decode(&m); e != nil || resp.StatusCode != status {
					t.Fatalf("%s got %d, want %d: %s (%v)", path, resp.StatusCode, status, text(m, "error"), e)
				}
				return m
			}
			const owner = "0123456789abcdef"
			const other = "fedcba9876543210"
			post("task-start", args, owner, 2, 400)
			id := text(post("task-start", args, owner, 1, 202)["task"].(object), "id")
			task := f.waitJob(t, id)
			if task["state"] != "completed" {
				t.Fatalf("connect: %v", task["error"])
			}
			post("task-start", args, other, 1, 409)
			sessions := f.call(t, "sessions?serial=BOARD-1", nil, 200)["sessions"].([]any)
			if len(sessions) != 2 || p.count.Load() != 1 {
				t.Fatal("expected a single terminal")
			}
			row := sessions[1].(object)
			if row["terminal_state"].(object)["controller"].(object)["client_id"] != "tab-header" {
				t.Fatal("request body took control")
			}
			if !guest && !strings.Contains(text(row, "title"), "Visitor") {
				t.Fatal("missing attribution")
			}
			h := f.a.shells.all()[0]
			start := time.Now()
			h.page(t.Context(), terminalRead{wait: 25 * time.Millisecond})
			if time.Since(start) < 20*time.Millisecond {
				t.Fatal("empty terminal polled without waiting")
			}
			if guest {
				data := object{"serial": "BOARD-1", "connection_id": f.a.id, "sid": row["sid"], "data": "x"}
				for _, path := range []string{"session-close", "session-send", "session-resize", "session-release"} {
					post(path, data, other, 1, 403)
				}
				post("session-send", data, owner, 1, 200)
				if len(p.input) != 1 || <-p.input != "x" {
					t.Fatal("wrong input")
				}
			}
		})
	}
}
func TestInteractiveConfiguration(t *testing.T) {
	m := map[string]string{"DECKLAB_SSH_LIMIT": "3", "DECKLAB_SSH_IDLE": "61", "DECKLAB_SCROLLBACK": "16384"}
	get := func(key string) (string, bool) { v, ok := m[key]; return v, ok }
	var o Options
	if e := o.loadEnvironment(get); e != nil || o.TerminalLimit != 3 || o.TerminalIdle != 61*time.Second || o.Scrollback != 16384 {
		t.Fatal("settings", e)
	}
	for k, good := range m {
		for _, invalid := range []string{"0", "+61", "61 ", "x", "9999999999999", ""} {
			m[k] = invalid
			if e := o.loadEnvironment(get); e == nil || !strings.HasSuffix(e.Error(), k) {
				t.Fatal(k, invalid, e)
			}
		}
		m[k] = good
	}
}
