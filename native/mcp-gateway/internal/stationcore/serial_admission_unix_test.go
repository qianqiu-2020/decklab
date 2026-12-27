//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationapi"
	"decklab/mcp-gateway/internal/stationtask"
)

// Edge polls the task and both output streams in a single request. Exercise
// that exact read, including the interval before the first console write.
func TestSerialCommandWriterContention(t *testing.T) {
	for _, mode := range []string{"transient", "busy", "cancel", "operation"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			args := f.serialArgs(t)
			args["titanx"] = object{"job_id": "demo", "command_id": "demo:case-cli:one", "round": 5, "case_code": "EXAMPLE"}
			f.a.write.Lock()
			locked := true
			defer func() {
				if locked {
					f.a.write.Unlock()
				}
			}()
			if mode == "operation" {
				defer f.a.begin(t.Context(), func() {}, "identify", "web", time.Minute)()
			}
			id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
			lookup := "task?request_id=" + text(args, "request_id") + "&stdout_offset=0&stderr_offset=0"
			for until := time.Now().Add(2 * time.Second); ; {
				reply := f.call(t, lookup, nil, 200)
				row := child(reply, "task")
				if row["id"] != id || commandBytes(t, reply, "stdout") != "" || commandBytes(t, reply, "stderr") != "" {
					t.Fatal("unexpected task or output before dispatch")
				}
				if child(row, "progress")["phase"] == "acquiring-console" {
					break
				}
				if time.Now().After(until) {
					t.Fatal("did not record writer contention", row["state"], row["error"])
				}
				time.Sleep(time.Millisecond)
			}
			f.expect(t, "")
			switch mode {
			case "cancel":
				f.call(t, "task-cancel", object{"id": id}, 200)
			case "transient":
				f.a.write.Unlock()
				locked = false
				if f.readWire(t, id, "\r") != "\r" {
					t.Fatal("unexpected shell probe")
				}
				f.v.feed(t, "\r\nroot@fixture:~# ")
				wire := f.readWire(t, id, "}\r")
				frame := regexp.MustCompile("__SD_B_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				exit := regexp.MustCompile("__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
				if len(frame) != 2 || len(exit) != 2 || strings.Count(wire, "中文") != 1 {
					t.Fatal("missing or duplicate dispatch")
				}
				f.v.feed(t, "__SD_B_"+frame[1]+"__\r\nsample\r\n__DECKLAB_SERIAL_RC_"+exit[1]+"__:0\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
			}
			row := f.waitJob(t, id)
			for _, path := range []string{lookup, "task?id=" + id + "&stderr_offset=0"} {
				reply := f.call(t, path, nil, 200)
				task := child(reply, "task")
				receipt := child(task, "result", "serial_receipt")
				if task["id"] != id || task["state"] != row["state"] || child(receipt, "titanx")["command_id"] != "demo:case-cli:one" {
					t.Fatal("did not retain the original command", task["state"], task["error"])
				}
				if mode == "transient" {
					if task["state"] != "completed" || task["outcome"] != "observed" || receipt["exit_code"] != float64(0) || commandBytes(t, reply, "stdout") != "sample" {
						t.Fatal("lost command result", task["state"], task["error"])
					}
				} else {
					if task["outcome"] != "not-issued" || receipt["exit_code"] != nil || commandBytes(t, reply, "stdout") != "" {
						t.Fatal("spurious dispatch", task["state"], task["outcome"])
					}
					if mode == "cancel" {
						if task["state"] != "cancelled" {
							t.Fatal("cancelled command", task["state"])
						}
					} else if task["state"] != "failed" || task["error"] != stationtask.SerialInputBusy {
						t.Fatal("missing refusal reason", task["state"], task["error"])
					}
				}
			}
			f.call(t, lookup+"&serial=OTHER", nil, 404)
			if child(f.call(t, "task-start", args, 202), "task")["id"] != id {
				t.Fatal("replayed task changed")
			}
			f.expect(t, "")
		})
	}
}

func TestNoOutputBeforeCommandReceipt(t *testing.T) {
	s := new(Station)
	r := request{actor: "issuer", q: url.Values{"stdout_offset": {"0"}, "stderr_offset": {"7"}}}
	for _, kind := range []string{"serial-command", "adb-command", "ssh-command"} {
		var task stationtask.TaskReceipt
		if err := json.Unmarshal([]byte(`{"actor":"issuer","state":"failed","outcome":"not-issued","targets":[{"serial":"board","connection_id":"link"}],"result":{}}`), &task); err != nil {
			t.Fatal(err)
		}
		task.Kind = kind
		out, err := s.taskOutput(r, &task)
		if err != nil || len(child(out, "stdout")["data"].([]byte)) != 0 || child(out, "stdout")["incomplete"] != false || child(out, "stderr")["incomplete"] != true {
			t.Fatal(kind, err, out)
		}
		task.Actor = "other"
		if _, err := s.taskOutput(r, &task); err == nil {
			t.Fatal("returned a different actor's receipt")
		}
		task.Actor = r.actor
		task.Outcome = json.RawMessage(`"unknown"`)
		if _, err := s.taskOutput(r, &task); err == nil {
			t.Fatal("treated unknown as not issued")
		}
		task.Outcome = json.RawMessage(`"not-issued"`)
		task.Result = json.RawMessage(`{"serial_receipt":{"stdout":"private"},"adb_receipt":{"stdout":"private"},"ssh_receipt":{"stdout":"private"}}`)
		if _, err := s.taskOutput(r, &task); err == nil {
			t.Fatal("exposed ordinary command output")
		}
	}
}

func TestRenewDuringSerialWrite(t *testing.T) {
	f := apiStation(t, false)
	orig := f.serialArgs(t)
	proof := child(orig, "execution_lease")
	q := object{"serial": orig["serial"], "connection_id": f.a.id, "client_id": "first", "scope": "board", "execution_lease": proof}
	f.a.write.Lock()
	defer f.a.write.Unlock()
	renewed := child(f.call(t, "input-renew", q, 200), "execution_lease")
	if renewed["id"] != proof["id"] || renewed["generation"] != proof["generation"] {
		t.Fatal("renewal changed the lease")
	}
	q["client_id"] = "other"
	f.call(t, "input-renew", q, 423)
	q["client_id"] = "first"
	generation := proof["generation"]
	proof["generation"] = generation.(float64) + 1
	f.call(t, "input-renew", q, 423)
	proof["generation"] = generation
	f.call(t, "input-release", q, 423)
	f.call(t, "input-claim", object{"scope": "board", "serial": q["serial"], "connection_id": f.a.id, "client_id": "other"}, 423)
	f.expect(t, "")
}

func TestSerialHealthSkipsLeasedConsole(t *testing.T) {
	f := apiStation(t, false)
	f.serialArgs(t)
	// If the prompt check starts, it waits for dispatch while holding
	// the writer. A reservation must rule the probe out before this.
	f.a.dispatch.Lock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.s.checkSerialHealth(view{f.a, f.a.board})
	}()
	select {
	case <-done:
		f.a.dispatch.Unlock()
	case <-time.After(time.Second):
		f.a.dispatch.Unlock()
		<-done
		t.Fatal("health check competed for a reserved console")
	}
	f.expect(t, "")
}

func TestSerialRefusalThroughWeb(t *testing.T) {
	f := apiStation(t, false)
	store, server, _, _ := taskWeb(t, f)
	api, err := stationapi.Local(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := stationapi.Attachment{Key: f.a.key(), Serial: f.a.serial(), Connection: f.a.id}
	ctx := t.Context()
	client := func(name string) *stationapi.Session {
		t.Helper()
		token, _, err := store.Issue(ctx, stationaccess.GrantRequest{
			Name: name, Role: "maintainer", Scope: "device", Serial: a.Serial, Key: a.Key,
		})
		if err != nil {
			t.Fatal(err)
		}
		return api.Session("Bearer "+token, "decklab-mcp", name)
	}
	worker := client("worker")
	other := client("observer")
	lease, err := worker.Post(ctx, a, "/api/input-claim", object{"scope": "board", "client_id": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	f.a.write.Lock()
	defer f.a.write.Unlock()
	req := randomID()
	start, err := worker.Post(ctx, a, "/api/task-start", object{
		"request_id": req, "kind": "serial-command", "command": "true", "timeout": 10,
		"execution_lease": lease["execution_lease"], "client_id": "worker",
		"titanx": object{"job_id": "job", "command_id": "job:one", "case_code": "DEMO", "round": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	id := text(child(start, "task"), "id")
	query := object{"request_id": req, "stdout_offset": 0, "stderr_offset": 0}
	for until := time.Now().Add(3 * time.Second); ; {
		reply, err := worker.Get(ctx, a, "/api/task", query)
		task := child(reply, "task")
		if err != nil || id == "" || task["id"] != id {
			t.Fatal("issuer lost original task", err)
		}
		if task["state"] == "failed" {
			if task["outcome"] != "not-issued" || task["error"] != stationtask.SerialInputBusy ||
				child(task, "result", "serial_receipt", "titanx")["command_id"] != "job:one" ||
				commandBytes(t, reply, "stdout") != "" || commandBytes(t, reply, "stderr") != "" {
				t.Fatal("lost refusal or unexpected output", task["outcome"], task["error"])
			}
			break
		}
		if time.Now().After(until) {
			t.Fatal("timed out waiting for a refusal")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := other.Get(ctx, a, "/api/task", query); err == nil {
		t.Fatal("another grant read the worker request")
	}
	f.expect(t, "")
}
