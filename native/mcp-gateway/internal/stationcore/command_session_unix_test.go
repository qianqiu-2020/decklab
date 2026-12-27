//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationapi"
)

func (f *apiFixture) checkOnlySessionCommand(t *testing.T, id string, row object) {
	t.Helper()
	parent := text(row, "command_session_id")
	page := child(f.call(t, "task?id="+parent+"&commands_after=0", nil, 200), "command_page")
	items := page["commands"].([]any)
	if len(items) != 1 || items[0].(object)["id"] != id || items[0].(object)["state"] != row["state"] ||
		items[0].(object)["outcome"] != row["outcome"] || items[0].(object)["request_id"] != row["request_id"] {
		t.Fatal("session does not match the original command")
	}
}

func TestCommandSessionMCPWeb(t *testing.T) {
	t.Run("board", func(t *testing.T) { testCommandSessionMCPWeb(t, nil) })
	t.Run("channel", func(t *testing.T) { testCommandSessionMCPWeb(t, object{"channel": "adb"}) })
}

func testCommandSessionMCPWeb(t *testing.T, scope object) {
	ctx := t.Context()
	f := apiStation(t, false)
	f.mockADBTools(t)
	worker := new(recipeCommand)
	f.s.config.ADB = (&simulatedCommand{}).client()
	f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) { return worker, nil }
	store, server, _, _ := taskWeb(t, f)
	api, err := stationapi.Local(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
	client := func(scope, role string) *stationapi.Session {
		t.Helper()
		token, _, err := store.Issue(ctx, stationaccess.GrantRequest{Name: randomID(), Role: role, Scope: scope,
			Serial: a.Serial, Key: a.Key, Connection: a.Connection})
		if err != nil {
			t.Fatal(err)
		}
		return api.Session("Bearer "+token, "decklab-mcp", "mcpc-0123456789abcdef")
	}
	user := client("device", "operator")
	other := client("device", "operator")
	args := object{"channel": "adb", "command": "echo sample", "request_id": "session-first", "connection_id": a.Connection}
	for _, denied := range []*stationapi.Session{client("connection", "maintainer"), client("device", "observer"), user} {
		if _, err = denied.Action(ctx, a, "execute_session_command", args); err == nil || worker.count.Load() != 0 {
			t.Fatal("unleased write was accepted")
		}
	}
	if _, err = user.Action(ctx, a, "claim_board", scope); err != nil {
		t.Fatal("claim", err)
	}
	if scope != nil {
		for _, denied := range []*stationapi.Session{client("connection", "maintainer"), client("device", "observer")} {
			if _, err := denied.Action(ctx, a, "claim_board", object{"channel": "ssh"}); err == nil {
				t.Fatal("grant escaped its access scope")
			}
		}
		if _, err := other.Action(ctx, a, "claim_board", scope); err != nil {
			t.Fatal("independent ADB session", err)
		}
		if _, err := other.Action(ctx, a, "release_board", scope); err != nil {
			t.Fatal("release peer session", err)
		}
		if _, err := other.Action(ctx, a, "claim_board", nil); err == nil {
			t.Fatal("whole board granted during ADB claim")
		}
		if _, err := other.Action(ctx, a, "release_board", scope); err == nil {
			t.Fatal("another credential used our proof")
		}
		if _, err := other.Action(ctx, a, "claim_board", object{"channel": "serial"}); err != nil {
			t.Fatal("parallel serial", err)
		}
		all, err := other.InputOwner(ctx, a, nil)
		if err != nil || all["input_owner"] != nil || len(child(all, "channel_owners")) != 2 {
			t.Fatal(all, err)
		}
		one, err := user.InputOwner(ctx, a, scope)
		if err != nil || child(one, "input_owner")["channel"] != "adb" || child(one, "input_owner")["connection_id"] != a.Connection || one["execution_lease"] != nil {
			t.Fatal(one, err)
		}
		if _, err := other.Action(ctx, a, "execute_session_command", args); err == nil || worker.count.Load() != 0 {
			t.Fatal("another credential used the ADB lease")
		}
		side := object{"channel": "adb", "session_name": "watch"}
		if _, err := user.Action(ctx, a, "claim_board", side); err != nil {
			t.Fatal("independent session", err)
		}
		owner, err := user.InputOwner(ctx, a, side)
		if err != nil || child(owner, "input_owner")["session_name"] != "watch" || len(child(owner, "channel_owners")["adb"].([]any)) != 2 {
			t.Fatal("parallel sessions not visible", owner, err)
		}
		watch := object{"channel": "adb", "session_name": "watch", "command": "echo sample", "request_id": "watch-first", "connection_id": a.Connection}
		if _, err := user.Action(ctx, a, "execute_session_command", watch); err != nil {
			t.Fatal("named command", err)
		}
		result, err := user.GetTask(ctx, a, object{"request_id": "watch-first", "status_only": true, "wait_seconds": json.Number("5"), "until": "terminal"})
		task := child(result, "task")
		if err != nil || task["state"] != "completed" || worker.count.Load() != 1 || task["session_name"] != "watch" || task["lease_generation"] != child(owner, "input_owner")["generation"] {
			t.Fatal("named result", err, result)
		}
		if _, err := user.Action(ctx, a, "renew_board", side); err != nil {
			t.Fatal("renew", err)
		}
		if _, err := user.Action(ctx, a, "release_board", side); err != nil {
			t.Fatal("release", err)
		}
		history, err := user.GetTask(ctx, a, object{"task_id": task["command_session_id"], "compact": true})
		if err != nil || history["session_name"] != "watch" || history["lease_generation"] != task["lease_generation"] {
			t.Fatal("named history", err, history)
		}
		watch["request_id"] = "no-fallback"
		if _, err := user.Action(ctx, a, "execute_session_command", watch); err == nil || worker.count.Load() != 1 {
			t.Fatal("missing session fell back to the default proof")
		}
	}
	count := worker.count.Load()
	var parent string
	for i, request := range []string{"session-first", "session-next"} {
		args["request_id"] = request
		reply, err := user.Action(ctx, a, "execute_session_command", args)
		if err != nil {
			t.Fatal("command", err)
		}
		record := child(reply, "task")
		if scope != nil && record["lease_channel"] != "adb" {
			t.Fatal("missing command lease", record)
		}
		if i == 0 {
			parent = text(record, "command_session_id")
		}
		if !taskID.MatchString(parent) || record["command_session_id"] != parent || fmt.Sprint(record["command_index"]) != fmt.Sprint(i+1) {
			t.Fatal("wrong command position")
		}
		row, err := user.GetTask(ctx, a, object{"request_id": request, "status_only": true, "wait_seconds": json.Number("5"), "until": "terminal"})
		task := child(row, "task")
		if err != nil || task["id"] != record["id"] || task["state"] != "completed" || task["outcome"] != "observed" || task["command_session_id"] != parent ||
			child(task, "result")["cleanup_confirmed"] != true || child(child(task, "result"), "adb_receipt")["exit_code"] != json.Number("0") {
			t.Fatal("command receipt", row, err)
		}
		if scope != nil && task["lease_channel"] != "adb" {
			t.Fatal("missing status lease", task)
		}
		if _, err = user.Action(ctx, a, "renew_board", scope); err != nil {
			t.Fatal("renew", err)
		}
	}
	if _, err = user.Action(ctx, a, "release_board", scope); err != nil {
		t.Fatal("release", err)
	}
	query := object{"task_id": parent, "commands_after": json.Number("1"), "commands_limit": json.Number("1"), "compact": true}
	page, err := user.GetTask(ctx, a, query)
	if err != nil || page["state"] != "completed" || child(page, "result")["lease_released"] != true ||
		child(page, "command_page")["next_after"] != json.Number("2") || worker.count.Load() != count+2 {
		t.Fatal("history", page, err)
	}
	if _, err := other.GetTask(ctx, a, query); err == nil {
		t.Fatal("session contents visible outside original grant")
	}
	if scope != nil {
		if page["lease_channel"] != "adb" {
			t.Fatal("missing archived lease", page)
		}
		if _, err := other.Action(ctx, a, "release_board", object{"channel": "serial"}); err != nil {
			t.Fatal("remaining serial owner", err)
		}
		if _, err := user.Action(ctx, a, "claim_board", nil); err != nil {
			t.Fatal("board stayed blocked", err)
		}
		if _, err := user.Action(ctx, a, "release_board", nil); err != nil {
			t.Fatal("board release", err)
		}
	}
}

func TestChannelLeaseWebLostRelease(t *testing.T) {
	ctx := t.Context()
	f := apiStation(t, false)
	store, server, _, _ := taskWeb(t, f)
	a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
	token, _, err := store.Issue(ctx, stationaccess.GrantRequest{Name: randomID(), Role: "operator", Scope: "device",
		Serial: a.Serial, Key: a.Key, Connection: a.Connection})
	if err != nil {
		t.Fatal(err)
	}
	releases := 0
	api := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/input-release" {
			releases++
			if releases == 1 {
				// Commit at the collector, then lose the response before MCP sees it.
				rec := httptest.NewRecorder()
				server.Config.Handler.ServeHTTP(rec, r)
				if rec.Code != http.StatusOK {
					t.Errorf("release failed with %d", rec.Code)
				}
				panic(http.ErrAbortHandler)
			}
		}
		server.Config.Handler.ServeHTTP(w, r)
	}))
	user := api.Session("Bearer "+token, "decklab-mcp", "mcpc-0123456789abcdef")
	run := func(action, name string) object {
		t.Helper()
		reply, err := user.Action(ctx, a, action, object{"channel": "ssh", "session_name": name})
		if err != nil {
			t.Fatal(action, name, err)
		}
		return reply
	}
	original := child(run("claim_board", "load"), "input_owner")
	args := object{"channel": "ssh", "session_name": "load"}
	if _, err := user.Action(ctx, a, "release_board", args); err == nil {
		t.Fatal("lost response reported success")
	}
	peer := child(run("claim_board", "monitor"), "input_owner")
	got, err := user.InputOwner(ctx, a, args)
	released := child(got, "released_lease")
	if err != nil || released["id"] != original["id"] || released["generation"] != original["generation"] ||
		len(released) != 3 || got["input_owner"] != nil || releases != 1 {
		t.Fatal("release could not be reconciled with a single read", err, got)
	}
	if child(run("claim_board", "load"), "input_owner")["id"] == original["id"] ||
		child(run("renew_board", "monitor"), "input_owner")["id"] != peer["id"] {
		t.Fatal("wrong session restored")
	}
	run("release_board", "monitor")
	run("release_board", "load")
}

func TestCommandSessionMixed(t *testing.T) {
	f := apiStation(t, false)
	channel := &simulatedCommand{sent: make(chan string, 4)}
	f.s.config.ADB = channel.client()
	args := f.serialArgs(t)
	proof := args["execution_lease"]
	args["command_session"] = "yes"
	f.call(t, "task-start", args, 400)
	args["command_session"] = true
	delete(args, "execution_lease")
	f.call(t, "task-start", args, 423)
	args["execution_lease"] = proof
	first := child(f.call(t, "task-start", args, 202), "task")
	id, session := text(first, "id"), text(first, "command_session_id")
	if first["command_index"] != float64(1) || id == session || !taskID.MatchString(session) {
		t.Fatal("session identity", first)
	}
	if data := f.readWire(t, id, "\r"); data != "\r" {
		t.Fatal("unexpected probe")
	}
	f.v.feed(t, "\r\nroot@fixture:~# ")
	wire := f.readWire(t, id, "}\r")
	frame := regexp.MustCompile(`__SD_B_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
	rc := regexp.MustCompile(`__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
	if len(frame) != 2 || len(rc) != 2 {
		t.Fatal("bad command frame")
	}
	f.v.feed(t, "__SD_B_"+frame[1]+"__\r\nhello\r\n__DECKLAB_SERIAL_RC_"+rc[1]+"__:0\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
	if row := f.waitJob(t, id); row["state"] != "completed" || child(child(row, "result"), "serial_receipt")["stdout"] != "hello" {
		t.Fatal(row)
	}
	if child(f.call(t, "task-start", args, 202), "task")["id"] != id {
		t.Fatal("duplicate dispatch")
	}
	args["command_session"] = false
	f.call(t, "task-start", args, 409)
	args["kind"], args["request_id"], args["command_session"] = "adb-command", randomID(), true
	next := child(f.call(t, "task-start", args, 202), "task")
	if next["command_index"] != float64(2) || next["command_session_id"] != session {
		t.Fatal(next)
	}
	if row := f.waitJob(t, text(next, "id")); row["state"] != "completed" || child(child(row, "result"), "adb_receipt")["exit_code"] != float64(7) {
		t.Fatal(row)
	}
	list := f.call(t, "tasks", nil, 200)["tasks"].([]any)
	if len(list) != 1 || list[0].(object)["id"] != session {
		t.Fatal("extra task", len(list))
	}
	f.call(t, "task?id="+id+"&commands_after=0", nil, 404)
	f.call(t, "task?id="+session+"&commands_after=0&serial=OTHER", nil, 404)
	f.call(t, "task?id="+session+"&commands_limit=101", nil, 400)
	for i, want := range []string{id, text(next, "id")} {
		page := child(f.call(t, fmt.Sprintf("task?id=%s&commands_after=%d&commands_limit=1", session, i), nil, 200), "command_page")
		if page["has_more"] != (i == 0) || page["next_after"] != float64(i+1) || page["commands"].([]any)[0].(object)["id"] != want {
			t.Fatal(page)
		}
	}
	release := object{"scope": "board", "serial": "BOARD-1", "client_id": "first", "execution_lease": proof}
	f.call(t, "input-release", release, 200)
	task := child(f.call(t, "task?id="+session, nil, 200), "task")
	if task["state"] != "failed" || child(task, "result")["successful_commands"] != float64(1) || child(task, "result")["failed_commands"] != float64(1) || child(task, "result")["lease_released"] != true {
		t.Fatal(task)
	}
	if child(f.call(t, "task?request_id="+text(args, "request_id"), nil, 200), "task")["id"] != next["id"] || channel.count.Load() != 1 {
		t.Fatal("previous command changed")
	}
}

func TestCommandSessionUnconfirmed(t *testing.T) {
	for _, test := range []struct{ scope, mode string }{
		{"board", "cancel"}, {"board", "disconnect"}, {"channel", "cancel"}, {"channel", "disconnect"},
	} {
		t.Run(test.scope+"/"+test.mode, func(t *testing.T) {
			mode := test.mode
			f := apiStation(t, false)
			channel := &simulatedCommand{mode: mode, sent: make(chan string, 4)}
			f.s.config.ADB = channel.client()
			var args, release, peer object
			worker := new(recipeCommand)
			if test.scope == "channel" {
				release = f.channelClaim(t, "adb")
				args = channelCommand(release)
				peer = f.namedClaim(t, "adb", "monitor")
				f.s.config.ADB.Prepare = func(context.Context, stationadb.Device) (stationadb.Channel, error) {
					if channel.count.Load() == 0 {
						return channel, nil
					}
					return worker, nil
				}
			} else {
				args = f.serialArgs(t)
				release = object{"scope": "board", "serial": "BOARD-1", "client_id": "first", "execution_lease": args["execution_lease"]}
			}
			args["kind"], args["command_session"], args["timeout"] = "adb-command", true, 10
			task := child(f.call(t, "task-start", args, 202), "task")
			id, session := text(task, "id"), text(task, "command_session_id")
			select {
			case <-channel.sent:
			case <-t.Context().Done():
				t.Fatal("no command")
			}
			if mode == "cancel" {
				parent := child(f.call(t, "task?id="+session, nil, 200), "task")
				if child(parent, "result")["active_command_id"] != id {
					t.Fatal(parent)
				}
				f.call(t, "task-cancel", object{"id": session}, 409)
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			row := f.waitJob(t, id)
			if row["outcome"] != "unknown" || child(row, "result")["cleanup_confirmed"] != false {
				t.Fatal(row)
			}
			if child(f.call(t, "task-start", args, 202), "task")["id"] != id {
				t.Fatal("lost original")
			}
			if len(f.call(t, "tasks", nil, 200)["tasks"].([]any)) != 2 {
				t.Fatal("hidden recovery")
			}
			args["request_id"] = randomID()
			f.call(t, "task-start", args, 423)
			f.call(t, "input-release", release, 423)
			if peer != nil {
				// An unconfirmed exit blocks any new command, but does not
				// cancel the other session or change its lease generation.
				f.call(t, "task-start", channelCommand(peer), 423)
				f.call(t, "input-renew", peer, 200)
				if worker.count.Load() != 0 {
					t.Fatal("peer issued a command while recovery was pending")
				}
			}
			send := object{"serial": f.a.serial(), "connection_id": f.a.id, "client_id": "peer", "data": "hello"}
			f.call(t, "send", send, 423)
			f.expect(t, "")
			f.call(t, "task-recovery", object{"id": id, "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture command stopped"}, 200)
			f.call(t, "input-release", release, 200)
			if peer != nil {
				next := child(f.call(t, "task-start", channelCommand(peer), 202), "task")
				result := f.waitJob(t, text(next, "id"))
				if result["state"] != "completed" || result["session_name"] != "monitor" || result["command_session_id"] == session ||
					result["lease_generation"] != child(peer, "execution_lease")["generation"] || worker.count.Load() != 1 {
					t.Fatal("peer did not resume with its own receipt", result["state"], result["error"])
				}
				f.call(t, "input-release", peer, 200)
			}
			f.call(t, "send", send, 200)
			f.expect(t, "hello")
			if original := f.waitJob(t, id); original["outcome"] != "unknown" || original["state"] != row["state"] || child(original, "result")["recovery_confirmation"] == nil {
				t.Fatal("lost original result after recovery", original)
			}
			if channel.count.Load() != 1 {
				t.Fatal("uncertain command replay")
			}
		})
	}
}
