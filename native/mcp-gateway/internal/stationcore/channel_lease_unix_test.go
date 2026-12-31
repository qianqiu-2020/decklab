//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationtask"
)

func (f *apiFixture) channelClaim(t *testing.T, channel string) object {
	t.Helper()
	return f.namedClaim(t, channel, "")
}

func (f *apiFixture) namedClaim(t *testing.T, channel, name string) object {
	t.Helper()
	p := object{"scope": "channel", "channel": channel, "client_id": "debug-" + channel, "serial": f.a.serial(), "connection_id": f.a.id}
	if name != "" {
		p["session_name"] = name
	}
	row := f.call(t, "input-claim", p, 200)
	delete(p, "session_name")
	proof := child(row, "execution_lease")
	if proof["channel"] != channel || row["channel"] != channel || child(row, "input_owner")["connection_id"] != f.a.id {
		t.Fatal("unconfirmed channel claim")
	}
	p["execution_lease"] = proof
	return p
}

func channelCommand(claim object) object {
	return object{"kind": text(claim, "channel") + "-command", "request_id": randomID(), "command": "printf ok", "timeout": 15,
		"connection_id": claim["connection_id"], "serial": claim["serial"], "client_id": claim["client_id"], "execution_lease": claim["execution_lease"], "command_session": true}
}

func TestChannelLeaseInteractiveController(t *testing.T) {
	for _, kind := range []string{"ssh", "adb"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			p := f.interactive()
			sid := f.openShell(t, f.openArgs(kind))
			sh := f.a.shells.all()[0]
			feedback := func(want bool) {
				t.Helper()
				sh.control.Lock()
				err := sh.sendFeedback("\x1b[1;1R")
				sh.control.Unlock()
				if err != nil {
					t.Fatal(err)
				}
				select {
				case reply := <-p.input:
					if !want || reply != "\x1b[1;1R" {
						t.Fatal("unexpected terminal reply")
					}
				default:
					if want {
						t.Fatal("idle terminal lost protocol reply")
					}
				}
			}
			read := func(client string, writable bool) {
				t.Helper()
				row := f.call(t, "session?serial=BOARD-1&sid="+sid+"&wait=0&screen=1&client_id="+client, nil, 200)
				state := child(row, "terminal_state")
				if row["terminal_writable"] != writable || child(state, "controller")["client_id"] != "first" {
					t.Fatalf("unexpected control on quiet %s terminal: %v %v", kind, state, row["terminal_writable"])
				}
			}
			other := f.channelClaim(t, "serial")
			read("first", true)
			feedback(true)
			gate := &f.a.remoteInput
			gate.Lock()
			feedback(false)
			gate.Unlock()
			claim := f.channelClaim(t, kind)
			read("first", true)
			feedback(true)
			q := object{"serial": f.a.serial(), "connection_id": f.a.id, "sid": sid, "client_id": "first", "data": "test\n"}
			f.call(t, "session-send", q, 200)
			if <-p.input != "test\n" {
				t.Fatal("missing interactive input during another command session")
			}
			f.call(t, "input-release", claim, 200)
			read("peer", false)
			read("first", true)
			feedback(true)
			f.call(t, "session-send", q, 200)
			if <-p.input != "test\n" {
				t.Fatal("unexpected input")
			}
			f.call(t, "input-release", other, 200)
			f.call(t, "session-close", q, 200)
		})
	}
}

// An operator can keep two independent terminals on the same transport.
// Exercise the public client, Web policy and collector with separate fake PTYs.
func TestChannelLeaseMCPParallelTerminals(t *testing.T) {
	for _, kind := range []string{"ssh", "adb"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			p1 := f.interactive()
			ssh1, adb1 := f.s.config.SSHTerminal, f.s.config.ADBTerminal
			p2 := f.interactive()
			ssh2, adb2 := f.s.config.SSHTerminal, f.s.config.ADBTerminal
			var opened atomic.Int32
			f.s.config.SSHTerminal = func(ctx context.Context, o stationadb.SSHOptions, rows, cols int, check func() error) (stationadb.Terminal, error) {
				if opened.Add(1) == 1 {
					return ssh1(ctx, o, rows, cols, check)
				}
				return ssh2(ctx, o, rows, cols, check)
			}
			f.s.config.ADBTerminal = func(ctx context.Context, d stationadb.Device, rows, cols int) (stationadb.Terminal, error) {
				if opened.Add(1) == 1 {
					return adb1(ctx, d, rows, cols)
				}
				return adb2(ctx, d, rows, cols)
			}
			if kind == "adb" {
				f.mockADBTools(t)
			}
			store, server, _, _ := taskWeb(t, f)
			api, err := stationapi.Local(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
			token, _, err := store.Issue(ctx, stationaccess.GrantRequest{Name: randomID(), Role: "operator",
				Scope: "device", Serial: a.Serial, Key: a.Key, Connection: a.Connection})
			if err != nil {
				t.Fatal(err)
			}
			user := api.Session("Bearer "+token, "decklab-mcp", "mcpc-0123456789abcdef")
			open := func(fresh bool) string {
				t.Helper()
				args := object{"kind": kind + "-connect", "request_id": randomID(), "connection_id": a.Connection}
				if fresh {
					args["new_session"] = true
				}
				resp, err := user.Action(ctx, a, "start_task", args)
				if err != nil {
					t.Fatal("open", err)
				}
				id := text(child(resp, "task"), "id")
				resp, err = user.GetTask(ctx, a, object{"task_id": id, "wait_seconds": json.Number("5"), "until": "terminal"})
				task := child(resp, "task")
				result := child(task, "result")
				if err != nil || task["state"] != "completed" || text(result, "sid") == "" || fresh && result["already_connected"] != false {
					t.Fatal("missing terminal receipt", err, task["state"], task["error"], result["code"])
				}
				if dup, err := user.Action(ctx, a, "start_task", args); err != nil || child(dup, "task")["id"] != id {
					t.Fatal("new terminal replayed", err)
				}
				if fresh {
					delete(args, "new_session")
					if _, err := user.Action(ctx, a, "start_task", args); err == nil {
						t.Fatal("changed SSH session selection accepted for the same request")
					}
				}
				return text(result, "sid")
			}
			first := open(false)
			type outcome struct {
				reply object
				err   error
			}
			run := func(sid string) <-chan outcome {
				ch := make(chan outcome, 1)
				go func() {
					row, err := user.Action(ctx, a, "execute_terminal_command", object{"connection_id": a.Connection, "sid": sid, "command": "echo sample"})
					ch <- outcome{row, err}
				}()
				return ch
			}
			frame := func(p *fakePTY, ch <-chan outcome) string {
				t.Helper()
				select {
				case line := <-p.input:
					return regexp.MustCompile("[0-9a-f]{24}").FindString(line)
				case done := <-ch:
					t.Fatal("command ended before input", done.err, done.reply["error"])
				case <-ctx.Done():
					t.Fatal("timeout waiting for command")
				}
				return ""
			}
			finish := func(p *fakePTY, ch <-chan outcome, id, word string) {
				t.Helper()
				p.out <- "__SD_AGENT_B_" + id + "__\r\n" + word + "\r\n__SD_AGENT_E_" + id + "__:0\r\n"
				done := <-ch
				if done.err != nil || done.reply["outcome"] != "observed" || done.reply["stdout"] != word {
					t.Fatal("incorrect PTY output", done.err, done.reply["outcome"], done.reply["error"])
				}
			}
			pending := run(first)
			id := frame(p1, pending)
			if _, err := user.Action(ctx, a, "send_input", object{"sid": first, "connection_id": a.Connection, "data": "conflicting"}); err == nil {
				t.Fatal("interleaved input on the same terminal")
			}
			second := open(kind == "ssh")
			if second == first {
				t.Fatal("reused the first session")
			}
			monitor := run(second)
			finish(p2, monitor, frame(p2, monitor), "second")
			finish(p1, pending, id, "first")
			if kind == "ssh" && open(false) != first {
				t.Fatal("implicit reuse picked an independent SSH terminal")
			}
			if opened.Load() != 2 {
				t.Fatal("unexpected number of opened PTYs", opened.Load())
			}
			for _, sid := range []string{second, first} {
				if _, err := user.Action(ctx, a, "close_"+kind, object{"sid": sid, "connection_id": a.Connection}); err != nil {
					t.Fatal("close", err)
				}
			}
		})
	}
}

func TestChannelLeaseMCPOwnerTerminalIdentity(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	f.interactive()
	_, server, secret, _ := taskWeb(t, f)
	api, err := stationapi.Local(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
	owner := api.Session("Bearer "+secret, "web", "mcpc-0123456789abcdef")
	peer := api.Session("Bearer "+secret, "web", "mcpc-fedcba9876543210")
	start, err := owner.Action(ctx, a, "start_task", object{"kind": "ssh-connect", "request_id": randomID(), "connection_id": a.Connection, "new_session": true})
	if err != nil {
		t.Fatal(err)
	}
	task := f.waitJob(t, text(child(start, "task"), "id"))
	sid := text(child(task, "result"), "sid")
	if sid == "" {
		t.Fatal("missing session", task["error"])
	}
	list, err := owner.Sessions(ctx, a, nil)
	if err != nil || len(list["sessions"].([]any)) != 2 || list["sessions"].([]any)[1].(object)["dedicated"] != true {
		t.Fatal("independent terminal not listed", err)
	}
	for client, writable := range map[*stationapi.Session]bool{owner: true, peer: false} {
		page, err := client.Get(ctx, a, "/api/session", object{"sid": sid, "wait": 0})
		if err != nil || page["terminal_writable"] != writable {
			t.Fatal("incorrect controller after refresh", writable, page["terminal_writable"], err)
		}
	}
	if _, err := owner.Action(ctx, a, "close_ssh", object{"connection_id": a.Connection, "sid": sid}); err != nil {
		t.Fatal(err)
	}
}

func TestChannelLeaseInvalidSelectorsDoNotClaimSerial(t *testing.T) {
	f := apiStation(t, false)
	p := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "test", "session_name": "monitor"}
	f.call(t, "input-claim", p, 400)
	p["scope"], p["channel"] = "channel", "serial"
	f.call(t, "input-claim", p, 400)
	f.call(t, "input-owner?key="+f.a.key()+"&scope=serial&session_name=monitor", nil, 400)
	if f.a.input.owner() != nil {
		t.Fatal("invalid named claim took the serial keyboard")
	}
}

func TestChannelLeaseContendingClaims(t *testing.T) {
	for _, competitor := range []string{"serial", ""} {
		t.Run("serial-vs-"+competitor, func(t *testing.T) {
			f := apiStation(t, true)
			start := make(chan struct{})
			results := make(chan error, 2)
			for i, ch := range []string{"serial", competitor} {
				req := stationtask.LeaseRequest{Action: "claim", Serial: f.a.serial(), ConnectionID: f.a.id,
					Actor: "web", ClientID: fmt.Sprintf("client-%d", i), TTL: 300, Channel: ch}
				go func() {
					<-start
					_, err := f.s.registry.Lease(t.Context(), req)
					results <- err
				}()
			}
			close(start)
			a, b := <-results, <-results
			if a == nil {
				a, b = b, a
			}
			var busy *stationtask.QueueFailure
			if b != nil || !errors.As(a, &busy) || busy.Status != 423 {
				t.Fatal("expected one successful claim and one refusal", a, b)
			}
		})
	}
}

func TestChannelLeaseAlongsideDesktop(t *testing.T) {
	f := desktopFixture(t)
	sn := f.a.serial()
	v, e := f.s.selectView("", sn, f.a.id)
	if e != nil {
		t.Fatal(e)
	}
	r := request{actor: "web", client: "desk"}
	// An existing SSH command session cannot prevent a desktop input.
	ssh := f.channelClaim(t, "ssh")
	if err := f.s.remoteAccess(t.Context(), r, v, "desktop"); err != nil {
		t.Fatal(err)
	}
	// Nor can an existing desktop prevent new command reservations.
	d := &desktopSession{serial: sn, connection: f.a.id, actor: r.actor, client: r.client}
	p := &f.s.desktops
	p.mu.Lock()
	p.boards = map[string]*desktopSession{sn: d}
	p.mu.Unlock()
	d.control = &desktopInputOwner{target: f.a, session: d}
	f.a.desktopInput.Store(d.control)
	defer func() {
		d.release()
		p.mu.Lock()
		delete(p.boards, sn)
		p.mu.Unlock()
	}()
	for _, arg := range []object{f.channelClaim(t, "serial"), f.channelClaim(t, "adb"), ssh} {
		if err := f.s.remoteAccess(t.Context(), r, v, "desktop"); err != nil {
			t.Fatal(err)
		}
		wrong := r
		wrong.data = arg
		if err := f.s.remoteAccess(t.Context(), wrong, v, "desktop"); err == nil {
			t.Fatal("channel proof accepted for desktop")
		}
		f.call(t, "input-release", arg, 200)
	}
	other := request{actor: "web", client: "other"}
	if other.checkControlInput(v) == nil || f.s.checkBoardInput(other, sn) == nil {
		t.Fatal("other controller may interrupt the desktop")
	}
	if release, err := f.s.reserveFlashInput(other, sn); err == nil {
		release()
		t.Fatal("desktop lost conflict with flash")
	}
	whole := object{"scope": "board", "serial": sn, "client_id": "other", "connection_id": f.a.id}
	f.call(t, "input-claim", whole, 423)
	d.release()
	whole["execution_lease"] = f.call(t, "input-claim", whole, 200)["execution_lease"]
	if err := f.s.remoteAccess(t.Context(), r, v, "desktop"); err == nil {
		t.Fatal("desktop bypassed exclusive board reservation")
	}
	f.call(t, "input-release", whole, 200)
}

// Exercise the two independent workers while the first command is waiting
// for a prompt. Serial reads remain available even to a third viewer.
func TestChannelLeaseConcurrentCommands(t *testing.T) {
	f := apiStation(t, false)
	adb := &simulatedCommand{sent: make(chan string, 4)}
	f.s.config.ADB = adb.client()
	serial := f.channelClaim(t, "serial")
	cmd := channelCommand(serial)
	first := child(f.call(t, "task-start", cmd, 202), "task")
	id := text(first, "id")
	if first["lease_channel"] != "serial" || f.readWire(t, id, "\r") != "\r" {
		t.Fatal("missing serial probe")
	}
	row := f.call(t, "devices?session_activity=1", nil, 200)["devices"].([]any)[0].(object)
	act := child(row, "task_activity")
	if row["task_busy"] != true || act["exclusive"] != false || child(act, "paths")["serial"] != "running" {
		t.Fatal("channel command reported as exclusive", act)
	}
	f.call(t, "input-renew", serial, 200)
	f.call(t, "input-release", serial, 423)
	f.call(t, "task-start", channelCommand(serial), 423)
	f.call(t, "input-claim", object{"serial": f.a.serial(), "connection_id": f.a.id, "scope": "board", "client_id": "peer"}, 423)

	other := f.channelClaim(t, "adb")
	read := f.call(t, "session?key="+f.a.key()+"&sid=serial&include_owner=1&wait=0&connection_id="+f.a.id, nil, 200)
	if child(read, "input_owner")["channel"] != "serial" {
		t.Fatal("serial reader cannot see current owner", read["input_owner"])
	}
	for _, request := range []func(object){
		func(a object) { a["kind"] = "hardware-reset" },
		func(a object) { a["kind"] = "ssh-command" },
		func(a object) { a["titanx"] = object{"case_code": "DEMO"} },
		func(a object) { a["serial_case"] = object{} },
	} {
		invalid := channelCommand(other)
		delete(invalid, "command_session")
		request(invalid)
		f.call(t, "task-start", invalid, 423)
	}
	if adb.probes.Load() != 0 {
		t.Fatal("invalid command probed board")
	}
	b := channelCommand(other)
	second := child(f.call(t, "task-start", b, 202), "task")
	if second["lease_channel"] != "adb" || second["command_session_id"] == first["command_session_id"] {
		t.Fatal("mixed sessions")
	}
	if row := f.waitJob(t, text(second, "id")); row["state"] != "completed" || child(child(row, "result"), "adb_receipt")["exit_code"] != float64(7) {
		t.Fatal(row)
	}
	if replay := child(f.call(t, "task-start", b, 202), "task"); replay["id"] != second["id"] || adb.count.Load() != 1 {
		t.Fatal("command replayed")
	}
	f.call(t, "input-release", other, 200)
	if parent := child(f.call(t, "task?id="+text(first, "command_session_id"), nil, 200), "task"); parent["state"] != "running" {
		t.Fatal("released other session", parent)
	}
	f.v.feed(t, "\r\nroot@fixture:~# ")
	wire := f.readWire(t, id, "}\r")
	frame := regexp.MustCompile(`__SD_B_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
	rc := regexp.MustCompile(`__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
	if len(frame) != 2 || len(rc) != 2 {
		t.Fatal("bad serial frame")
	}
	f.v.feed(t, "__SD_B_"+frame[1]+"__\r\nok\r\n__DECKLAB_SERIAL_RC_"+rc[1]+"__:0\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
	if row := f.waitJob(t, id); row["state"] != "completed" || row["lease_channel"] != "serial" {
		t.Fatal(row)
	}
	f.call(t, "input-release", serial, 200)
}

func TestChannelLeaseParallelStreams(t *testing.T) {
	for _, kind := range []string{"adb", "ssh"} {
		t.Run(kind, func(t *testing.T) {
			f := apiStation(t, false)
			f.ip()
			f.v.feed(t, "Debian GNU/Linux 13 fixture\r\n")
			awaitBytes(t, f.a, "Debian GNU/Linux 13 fixture\r\n")
			p := f.interactive()
			if kind == "ssh" {
				rev := int64(0)
				login, err := f.s.registry.Terminal(t.Context(), stationtask.TerminalRequest{Action: "save-login", Serial: f.a.serial(), ConnectionID: f.a.id, User: "fixture", Password: randomID(), Revision: &rev})
				if err != nil || login.Changed == nil || !*login.Changed {
					t.Fatal("missing test account", err)
				}
			}
			started, finish := make(chan struct{}), make(chan struct{})
			defer close(finish)
			var issued atomic.Int32
			serve := func(script string, out io.Writer) error {
				if script == stationadb.HostKeyProbe {
					_, err := io.WriteString(out, "serial=BOARD-1\nboot_id="+sampleBoot+"\nssh-ed25519 synthetic\n")
					return err
				}
				n := issued.Add(1)
				if n == 1 {
					close(started)
					<-finish
				}
				marker := regexp.MustCompile("DECKLAB-" + strings.ToUpper(kind) + "-[0-9a-f]{24}").FindString(script)
				_, err := fmt.Fprintf(out, "output-%d\x1e%s:0\n", n, marker)
				return err
			}
			f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
				return remoteSample{serve, "native-adb-shell-v2"}, nil
			}
			f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) {
				return remoteSample{serve, "native-ssh-exec"}, nil
			}
			command := func(claim object) object {
				args := channelCommand(claim)
				if kind == "ssh" {
					args["ssh_login"] = object{"user": "fixture", "password": randomID()}
				}
				return args
			}
			serial := f.channelClaim(t, "serial")
			a := f.namedClaim(t, kind, "worker")
			first := child(f.call(t, "task-start", command(a), 202), "task")
			select {
			case <-started:
			case <-time.After(5 * time.Second):
				t.Fatal("first command did not start")
			}
			f.call(t, "task-start", command(a), 423)
			f.call(t, "input-release", a, 423)
			b := f.namedClaim(t, kind, "monitor")
			query := "input-owner?key=" + f.a.key() + "&scope=channel&channel=" + kind
			owners := f.call(t, query+"&client_id=debug-"+kind+"&session_name=monitor", nil, 200)
			secondOwner := child(owners, "input_owner")
			if secondOwner["id"] != child(b, "execution_lease")["id"] || len(child(owners, "channel_owners")[kind].([]any)) != 2 {
				t.Fatal("failed to select named sibling")
			}
			admin := f.call(t, query+"&generation="+fmt.Sprint(secondOwner["generation"]), nil, 200)
			if child(admin, "input_owner")["id"] != secondOwner["id"] {
				t.Fatal("failed to select exact generation")
			}
			second := child(f.call(t, "task-start", command(b), 202), "task")
			if first["command_session_id"] == second["command_session_id"] {
				t.Fatal("sibling shared the same history")
			}
			verify := func(task object, want string) {
				t.Helper()
				row := f.waitJob(t, text(task, "id"))
				if row["state"] != "completed" || child(child(row, "result"), kind+"_receipt")["stdout"] != want {
					t.Fatal("unexpected outcome", row["state"], row["error"], row["result"])
				}
			}
			verify(second, "output-2")
			f.call(t, "input-release", b, 200)
			f.call(t, "input-renew", a, 200)
			sid := f.openShell(t, f.openArgs(kind))
			send := object{"serial": f.a.serial(), "connection_id": f.a.id, "sid": sid, "client_id": "first", "data": "interactive\n"}
			f.call(t, "session-send", send, 200)
			if <-p.input != "interactive\n" || issued.Load() != 2 {
				t.Fatal("mixed PTY and command stream")
			}
			f.call(t, "session-close", send, 200)
			f.call(t, "input-release", a, 423)
			finish <- struct{}{}
			verify(first, "output-1")
			f.call(t, "input-release", a, 200)
			f.call(t, "input-release", serial, 200)
		})
	}
}

func TestChannelLeaseRawInputAndRecovery(t *testing.T) {
	f := apiStation(t, false)
	serial := f.channelClaim(t, "serial")
	adb := f.channelClaim(t, "adb")
	ask := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": serial["client_id"], "data": "hello"}
	f.call(t, "send", ask, 423)
	ask["execution_lease"] = serial["execution_lease"]
	f.call(t, "send", ask, 423)
	delete(ask, "execution_lease")
	f.expect(t, "")
	owners := f.call(t, "input-owner?key="+f.a.key(), nil, 200)
	data, _ := json.Marshal(owners)
	if owners["input_owner"] != nil || len(child(owners, "channel_owners")) != 2 || strings.Contains(string(data), "token") {
		t.Fatal("bad public owners")
	}
	for _, change := range []object{{"channel": "other"}, {"scope": "board"}, {"scope": ""}, {"connection_id": "another"}} {
		invalid := maps.Clone(adb)
		maps.Copy(invalid, change)
		code := 400
		if change["channel"] == "other" {
			code = 423
		}
		if change["connection_id"] != nil {
			code = 404 // the selector no longer resolves to this attachment
		}
		f.call(t, "input-renew", invalid, code)
	}
	h := child(owners, "channel_owners")["serial"].([]any)[0].(object)
	q := object{"serial": f.a.serial(), "client_id": "admin", "scope": "channel", "channel": "serial", "expected_generation": h["generation"],
		"process_stopped_confirmed": true, "reason": "fixture stopped"}
	f.call(t, "input-release", q, 200)
	f.call(t, "send", ask, 200)
	f.expect(t, "hello")
	f.call(t, "input-renew", adb, 200)
	f.call(t, "input-release", adb, 200)
}

func TestChannelLeaseSSHIdentityCannotUseReservedSerial(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	adb := &simulatedCommand{sent: make(chan string, 2)}
	f.s.config.ADB = adb.client()
	f.s.config.ADB.Listing = func(context.Context) (string, error) { return "", nil }
	f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) {
		t.Error("SSH opened without independent identity verification")
		return nil, fmt.Errorf("unexpected SSH")
	}
	p := f.channelClaim(t, "ssh")
	f.channelClaim(t, "serial")
	f.channelClaim(t, "adb")
	f.call(t, "task-start", channelCommand(p), 423)
	if adb.probes.Load() != 0 || adb.count.Load() != 0 {
		t.Fatal("unexpected offline identity probe")
	}
	f.expect(t, "")
}

func TestChannelLeaseADBWhileSSHIsRunning(t *testing.T) {
	f := apiStation(t, false)
	f.ip()
	f.v.feed(t, "Debian GNU/Linux 13 fixture\r\n")
	awaitBytes(t, f.a, "Debian GNU/Linux 13 fixture\r\n")
	started, finish := make(chan struct{}), make(chan struct{})
	defer close(finish)
	adb := &simulatedCommand{sent: make(chan string, 1)}
	client := adb.client()
	// An independent ADB stream verifies the SSH host key.
	client.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
		return remoteSample{func(script string, out io.Writer) error {
			if script != stationadb.HostKeyProbe {
				return fmt.Errorf("unexpected identity probe")
			}
			_, e := io.WriteString(out, "serial=BOARD-1\nboot_id="+sampleBoot+"\nssh-ed25519 synthetic\n")
			return e
		}, "native-adb-shell-v2"}, nil
	}
	f.s.config.ADB = client
	f.s.config.OpenSSH = func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error) {
		return remoteSample{func(script string, out io.Writer) error {
			close(started)
			<-finish
			marker := regexp.MustCompile(`DECKLAB-SSH-[0-9a-f]{24}`).FindString(script)
			_, e := fmt.Fprintf(out, "answer\x1e%s:0\n", marker)
			return e
		}, "native-ssh-exec"}, nil
	}
	p := f.channelClaim(t, "ssh")
	a := f.channelClaim(t, "adb")
	args := channelCommand(p)
	args["ssh_login"] = object{"user": "fixture", "password": randomID()}
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("SSH dispatch did not start")
	}
	probes := adb.probes.Load()
	f.call(t, "task-start", channelCommand(p), 423)
	if probes != adb.probes.Load() {
		t.Fatal("second SSH command probed a busy channel")
	}
	// The host identity has been checked and the SSH command is still
	// active. A second caller can now use USB on the same board.
	client.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return adb, nil }
	next := child(f.call(t, "task-start", channelCommand(a), 202), "task")
	if row := f.waitJob(t, text(next, "id")); row["state"] != "completed" || adb.count.Load() != 1 {
		t.Fatal(row)
	}
	f.call(t, "input-release", a, 200)
	f.call(t, "input-release", p, 423)
	finish <- struct{}{}
	if row := f.waitJob(t, id); row["state"] != "completed" || child(child(row, "result"), "ssh_receipt")["identity_channel"] != "adb" {
		t.Fatal(row)
	}
	f.call(t, "input-release", p, 200)
}
