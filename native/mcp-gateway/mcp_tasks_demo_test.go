//go:build decklab_registry_slice

package main

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationcore"
	"decklab/mcp-gateway/internal/stationweb"
)

// Use the same authenticated /mcp handler and SQLite journals as the
// workstation. OpenDemo has only in-memory boards and a simulated shell.
func demoTaskFixture(t *testing.T) *taskFixture {
	t.Helper()
	base := t.TempDir()
	collector, err := stationcore.OpenDemo(t.Context(), base, "", "demo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := collector.Close(); err != nil {
			t.Error(err)
		}
	})
	store, err := stationaccess.Open(t.Context(), filepath.Join(base, "agent-grants.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	f := &taskFixture{t: t, store: store, owner: stationapi.RandomID(32)}
	t.Cleanup(func() { f.store.Close() })
	f.token, f.grant, err = store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	f.other, _, err = store.Issue(t.Context(), stationaccess.GrantRequest{Scope: "all", Role: "maintainer"})
	if err != nil {
		t.Fatal(err)
	}
	backend, stop := stationweb.DemoLink(t.Context(), collector)
	t.Cleanup(stop)
	f.cfg = stationweb.Config{Backend: backend, Store: store, StaticRoot: base, Password: f.owner, RequireLogin: true, PublicOrigin: "https://example.test"}
	f.restart()
	t.Cleanup(func() { f.web.CloseAgent() })
	return f
}

func TestNativeTasksDemo(t *testing.T) {
	f := demoTaskFixture(t)
	call := func(name string, args taskFields) taskFields {
		t.Helper()
		r := f.send("tools/call", taskFields{"name": name, "arguments": args})
		if r["resultType"] != "complete" || r["isError"] == true || r["taskId"] != nil {
			t.Fatalf("%s: %v", name, r)
		}
		return taskObject(r["structuredContent"])
	}
	const serial = "DEMO-001"
	devices, _ := call("list_devices", taskFields{"device": serial})["devices"].([]any)
	if len(devices) != 1 || taskObject(devices[0])["serial"] != serial {
		t.Fatalf("missing simulated board: %v", devices)
	}
	conn := taskString(taskObject(devices[0])["connection_id"])
	if conn == "" {
		t.Fatal("missing demo connection")
	}
	call("claim_board", taskFields{"device": serial})
	command := func(request, channel, cmd string) taskFields {
		return taskFields{"name": "execute_session_command", "arguments": taskFields{
			"device": serial, "connection_id": conn, "channel": channel, "command": cmd, "request_id": request,
		}}
	}
	var archivedID, archivedRequest string
	for _, tc := range []struct {
		channel, command string
		exit             float64
	}{{"serial", "uname -a", 0}, {"ssh", "uname -a", 0}, {"serial", "false", 1}} {
		request := stationapi.RandomID(12)
		p := command(request, tc.channel, tc.command)
		id := f.start(p)
		if f.start(p) != id {
			t.Fatal("changed handle on an identical retry")
		}
		for _, method := range []string{"tasks/get", "tasks/cancel"} {
			_, other := f.rpc(f.other, tasksVersion, method, taskFields{"taskId": id}, true)
			if taskObject(other["error"])["code"] != float64(-32602) {
				t.Fatal("another grant could access a task", other)
			}
		}
		until := time.Now().Add(15 * time.Second)
		for {
			r := f.send("tasks/get", taskFields{"taskId": id})
			if r["status"] != "working" {
				break
			}
			if time.Now().After(until) {
				t.Fatal("demo command timed out", r)
			}
			time.Sleep(20 * time.Millisecond)
		}
		final := taskObject(f.get(id, "completed")["result"])
		data := taskObject(final["structuredContent"])
		row := taskObject(data["task"])
		taskID := taskString(row["id"])
		ref := taskObject(data["receipt"])
		if final["resultType"] != "complete" || (final["isError"] == true) != (tc.exit != 0) || !collectorID.MatchString(taskID) ||
			taskID == id || row["request_id"] != request || row["kind"] != tc.channel+"-command" ||
			ref["tool"] != "get_task" || taskObject(ref["arguments"])["task_id"] != taskID {
			t.Fatal("wrong task result", final)
		}
		result := taskObject(row["result"])
		receipt := taskObject(result[tc.channel+"_receipt"])
		if result["cleanup_confirmed"] != true || receipt["state"] != "exited" || receipt["exit_code"] != tc.exit ||
			tc.exit == 0 && !strings.Contains(taskString(receipt["stdout"]), "demo-k1 6.18.0-demo") {
			t.Fatal("missing command evidence", receipt)
		}
		original := taskObject(call("get_task", taskFields{"request_id": request, "compact": false})["task"])
		if original["actor"] != f.grant.Actor || original["request_id"] != request || original["id"] != taskID || original["state"] != "completed" ||
			!collectorID.MatchString(taskString(row["command_session_id"])) || original["command_session_id"] != row["command_session_id"] ||
			original["command_index"] != row["command_index"] || row["command_index"] == nil {
			t.Fatal("different collector receipt", original)
		}
		if archivedID == "" {
			archivedID, archivedRequest = id, request
			rejected := f.send("tools/call", command(request, tc.channel, "pwd"))
			if rejected["isError"] != true || rejected["taskId"] != nil {
				t.Fatal("changed command accepted for an existing request_id", rejected)
			}
		}
	}
	// Without Tasks, the original tool responds with its admission receipt.
	// Observe the same command through get_task before retrying or releasing.
	for _, version := range []string{"2025-11-25", tasksVersion} {
		request := stationapi.RandomID(12)
		p := command(request, "serial", "pwd")
		code, res := f.rpc(f.token, version, "tools/call", p, false)
		legacy := taskObject(res["result"])
		row := taskObject(taskObject(legacy["structuredContent"])["task"])
		if code != 200 || legacy["taskId"] != nil || (legacy["resultType"] == "complete") != (version == tasksVersion) ||
			!collectorID.MatchString(taskString(row["id"])) || row["request_id"] != request {
			t.Fatal("legacy tool response changed", res)
		}
		code, res = f.rpc(f.token, version, "tools/call", taskFields{"name": "get_task", "arguments": taskFields{
			"request_id": request, "until": "terminal", "wait_seconds": 10,
		}}, false)
		original := taskObject(taskObject(taskObject(res["result"])["structuredContent"])["task"])
		if code != 200 || original["id"] != row["id"] || original["state"] != "completed" || original["actor"] != f.grant.Actor {
			t.Fatal("ordinary task lookup failed", res)
		}
		// A retry after the client gains Tasks support must use the original command.
		final := taskObject(f.get(f.start(p), "completed")["result"])
		if linked := taskObject(taskObject(final["structuredContent"])["task"]); linked["id"] != row["id"] {
			t.Fatal("changed collector task on cross-protocol retry", linked)
		}
	}
	call("release_board", taskFields{"device": serial})
	// The authorization and Tasks journal survive a Web restart. Replaying
	// the same request must still resolve to the receipt after lease release.
	f.restart()
	final := taskObject(f.get(archivedID, "completed")["result"])
	row := taskObject(taskObject(final["structuredContent"])["task"])
	if row["request_id"] != archivedRequest || f.start(command(archivedRequest, "serial", "uname -a")) != archivedID {
		t.Fatal("lost command receipt after Web restart", row)
	}
}

// execute_command uses its original SSH lifecycle. Send, cleanup and
// exit evidence are the same whether or not the caller requested Tasks.
func TestNativeTasksIndependentSSH(t *testing.T) {
	f := demoTaskFixture(t)
	invoke := func(args taskFields) taskFields {
		t.Helper()
		return f.send("tools/call", taskFields{"name": "execute_command", "arguments": args})
	}
	if r := invoke(taskFields{"device": "DEMO-001", "command": "pwd", "connection_id": "old"}); r["taskId"] != nil || r["isError"] != true {
		t.Fatal("accepted stale target", r)
	}
	closeSession := func(row taskFields) {
		t.Helper()
		if row["session_persistent"] == true {
			if row["session_closed"] != false || taskString(row["sid"]) == "" {
				t.Fatal("inconsistent persistent session", row)
			}
			r := f.send("tools/call", taskFields{"name": "close_ssh", "arguments": taskFields{"device": "DEMO-001", "sid": row["sid"]}})
			if r["isError"] == true || r["taskId"] != nil {
				t.Fatal("failed to close test SSH session", r)
			}
		} else if row["session_closed"] != true {
			t.Fatal("session not cleaned up", row)
		}
	}
	for _, tc := range []struct {
		cmd  string
		exit int
	}{{"uname -a", 0}, {"false", 1}} {
		r := invoke(taskFields{"device": "DEMO-001", "command": tc.cmd})
		if r["resultType"] != "task" {
			t.Fatal(r)
		}
		done := f.untilTerminal(taskString(r["taskId"]), "completed")
		result := taskObject(done["result"])
		row := taskObject(result["structuredContent"])
		if row["sent"] != true || row["completed"] != true || row["exit_code"] != float64(tc.exit) || row["may_still_be_running"] != false || (result["isError"] == true) != (tc.exit != 0) {
			t.Fatalf("invalid SSH receipt: %v", result)
		}
		closeSession(row)
	}
	r := invoke(taskFields{"device": "DEMO-001", "command": "pwd", "timeout": 5})
	if r["taskId"] != nil || r["resultType"] != "complete" || taskObject(r["structuredContent"])["completed"] != true {
		t.Fatal("short synchronous command", r)
	}
	closeSession(taskObject(r["structuredContent"]))
}
