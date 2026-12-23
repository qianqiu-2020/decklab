//go:build decklab_registry_slice

package stationcore

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtransfer"
)

func TestLostADBPreparationBlocksSerialUpload(t *testing.T) {
	f := apiStation(t, false)
	channel := &simulatedCommand{mode: "disconnect", sent: make(chan string, 4)}
	f.s.config.ADB = channel.client()
	args := f.serialArgs(t)
	args["kind"], args["command"] = "adb-command", "ip addr"
	args["titanx"] = object{"job_id": "test-job", "command_id": "network-19", "case_code": "TC-1", "round": 19}
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	row := f.waitJob(t, id)
	result := child(row, "result")
	if row["state"] != "failed" || row["outcome"] != "unknown" || result["cleanup_confirmed"] != false ||
		child(result, "adb_receipt")["exit_code"] != nil {
		t.Fatal("lost network preparation exit was not retained", row["state"], row["outcome"])
	}

	// A serial script on the same board must not bypass the unresolved
	// network operation, even though it uses a different transport.
	source := f.stageNamed(t, "titanx-case-script", []byte("printf sample\n"))
	upload := maps.Clone(args)
	upload["kind"], upload["request_id"] = "serial-command", randomID()
	upload["command"], upload["stdin_artifact"] = "file='/tmp/shell-cases/sample.sh'\ncat > \"$file\"", source["id"]
	upload["titanx"] = object{"job_id": "test-job", "command_id": "stage-19", "case_code": "TC-1", "round": 19}
	f.call(t, "task-start", upload, 423)
	lease := object{"serial": f.a.serial(), "scope": "board", "connection_id": f.a.id, "client_id": args["client_id"], "execution_lease": args["execution_lease"]}
	f.call(t, "input-release", lease, 423)
	if child(f.call(t, "task-start", args, 202), "task")["id"] != id {
		t.Fatal("replay replaced the original network operation")
	}
	f.call(t, "task-recovery", object{"id": id, "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture command stopped"}, 200)
	f.call(t, "input-release", lease, 200)
	after := f.waitJob(t, id)
	if after["state"] != "failed" || after["outcome"] != "unknown" || child(after, "result")["recovery_confirmation"] == nil ||
		channel.count.Load() != 1 {
		t.Fatal("recovery retried or replaced an unconfirmed command")
	}
	f.expect(t, "")
}

func TestSerialUploadTimeoutRetainsOriginalBoard(t *testing.T) {
	f := apiStation(t, false)
	script := strings.Repeat("#", 1099) + "\n"
	source := f.stageNamed(t, "titanx-case-script", []byte(script))
	args := f.serialArgs(t)
	args["command"] = "file='/tmp/shell-cases/sample.sh'\ncat > \"$file\""
	args["stdin_artifact"] = source["id"]
	args["titanx"] = object{"job_id": "test-job", "command_id": "stage-2", "case_code": "TC-1", "round": 2}
	task := f.submitFile(t, args)
	if f.readWire(t, task, "\r") != "\r" {
		t.Fatal("missing shell check")
	}
	f.v.feed(t, "\r\nroot@fixture:~# ")
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "shell-cases"), 0700); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		f.v.feed(t, f.serialFrame(t, task, dir, true))
	}
	// The simulated board has the complete file. Drop its reply: staging
	// alone cannot prove the command exited or the script ran.
	reply := f.serialFrame(t, task, dir, false)
	staged, err := os.ReadFile(filepath.Join(dir, "shell-cases", "sample.sh"))
	if err != nil || string(staged) != script || reply == "" {
		t.Fatal("simulated staging did not complete", err)
	}
	row := f.waitJob(t, task)
	result := child(row, "result")
	receipt := child(result, "serial_receipt")
	if row["state"] != "failed" || row["outcome"] != "unknown" || child(row, "progress")["phase"] != "waiting-probe-response" ||
		receipt["state"] != "unconfirmed" || receipt["wait_rx_bytes"] != float64(0) || receipt["exit_code"] != nil || result["cleanup_confirmed"] != false {
		t.Fatal("lost upload exit was not retained", row["state"], row["outcome"], child(row, "progress")["phase"])
	}
	silent := func() bool {
		page := f.call(t, "session?key="+f.a.key()+"&sid=serial&wait=0&include_owner=1", nil, 200)
		return page["alive"] == true && child(page, "serial_health")["no_rx_since"] != nil
	}
	if !silent() {
		t.Fatal("successful input preparation hid the missing command response")
	}
	lease := object{"serial": f.a.serial(), "scope": "board", "connection_id": f.a.id, "client_id": args["client_id"], "execution_lease": args["execution_lease"]}
	f.call(t, "input-release", lease, 423)
	next := maps.Clone(args)
	delete(next, "stdin_artifact")
	next["command"], next["request_id"] = "printf prepare", randomID()
	next["titanx"] = object{"job_id": "test-job", "command_id": "prepare-3", "case_code": "TC-1", "round": 3}
	f.call(t, "task-start", next, 423)
	if f.submitFile(t, args) != task {
		t.Fatal("replayed upload changed task")
	}
	ready := func() any {
		return child(f.call(t, "input-owner?serial=BOARD-1&scope=board&check_release=1&client_id=first", nil, 200), "input_owner")["release_ready"]
	}
	if ready() != false {
		t.Fatal("premature release")
	}
	f.call(t, "task-recovery", object{"id": task, "expected_updated": row["updated"], "process_stopped_confirmed": true, "reason": "fixture command stopped"}, 200)
	if ready() != true {
		t.Fatal("original reservation cannot release after recovery")
	}
	f.call(t, "input-release", lease, 200)
	after := f.waitJob(t, task)
	if after["state"] != "failed" || after["outcome"] != "unknown" || child(after, "result")["recovery_confirmation"] == nil {
		t.Fatal("recovery overwrote original failure")
	}
	if !silent() {
		t.Fatal("manual recovery was mistaken for a new serial byte")
	}
	now := time.Now()
	round := object{"job_id": "test-job", "round": 2, "started_at": now.Add(-6 * time.Second).Format(time.DateTime), "ended_at": now.Format(time.DateTime)}
	evidence, err := f.s.teamRound(request{ctx: t.Context(), actor: "web", owner: true}, view{f.a, f.a.board},
		&stationtask.TaskReceipt{ID: randomID(), Created: float64(now.Unix() - 7), Updated: float64(now.Unix())},
		object{"case_code": "TC-1"}, round, 2)
	if err != nil {
		t.Fatal(err)
	}
	steps := evidence["commands"].([]object)
	if len(steps) != 1 || steps[0]["phase"] != "upload" || steps[0]["id"] != task || steps[0]["wait_rx_bytes"] != json.Number("0") {
		t.Fatal("missing original upload evidence or invented an execution step")
	}
	head := f.a.stream.cursor()
	f.v.feed(t, "x")
	if len(f.a.stream.read(t.Context(), head, "", 0, time.Second).Data) != 1 || silent() {
		t.Fatal("later byte did not clear live warning")
	}
	if child(child(f.waitJob(t, task), "result"), "serial_receipt")["wait_rx_bytes"] != float64(0) {
		t.Fatal("later byte changed the timed-out command")
	}
	f.expect(t, "")
}

// Run each staging assignment in one persistent shell. It must return an
// acknowledgement before the next write. Intercept the trigger so the
// simulated board can map /tmp into the fixture's private directory.
func (f *apiFixture) stagedInput(t *testing.T, task string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "/bin/sh")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(); _ = cmd.Wait() }()
	reader := bufio.NewReader(out)
	for {
		line := f.readWire(t, task, "\r")
		if line == stationshell.RunTransfer+"\r" {
			if _, err := io.WriteString(in, `printf '%b' "$__decklab_transfer";exit`+"\n"); err != nil {
				t.Fatal(err)
			}
			frame, e := io.ReadAll(reader)
			if e != nil {
				t.Fatal(e)
			}
			return string(frame)
		}
		if len(line) > 256 || strings.Count(line, "\r") != 1 || strings.Contains(line, "eval ") {
			t.Fatal("unexpected staging line", len(line))
		}
		if _, err := io.WriteString(in, strings.TrimSuffix(line, "\r")+"\n"); err != nil {
			t.Fatal(err)
		}
		if blank, e := reader.ReadString('\n'); blank != "\n" || e != nil {
			t.Fatal("missing acknowledgement prefix", e)
		}
		ack, err := reader.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		f.v.feed(t, "\r\n"+ack+"# ")
	}
}

func (f *apiFixture) serialFrame(t *testing.T, task, dir string, transfer bool) string {
	t.Helper()
	var raw string
	if transfer {
		raw = f.stagedInput(t, task)
	} else {
		payload := f.stagedProbe(t, task, false)
		b, err := exec.CommandContext(t.Context(), "/bin/sh", "-c", `printf '%b' "$1"`, "sh", payload).Output()
		if err != nil {
			t.Fatal(err)
		}
		raw = string(b)
	}
	if !strings.Contains(raw, "/tmp/") {
		t.Fatal("missing input path")
	}
	// Map the board's /tmp to this test's private directory.
	cmd := exec.CommandContext(t.Context(), "/bin/sh", "-c", strings.ReplaceAll(raw, "/tmp/", dir+"/"))
	b, e := cmd.CombinedOutput()
	if e != nil {
		t.Fatal(e)
	}
	return string(b)
}

func TestSerialCommandWithFile(t *testing.T) {
	for _, scenario := range []string{"ok", "cancel", "cancel-data", "rejected", "lost-cleanup", "lost-exit", "session-ok", "session-cancel", "session-cancel-data"} {
		t.Run(scenario, func(t *testing.T) {
			mode, session := strings.CutPrefix(scenario, "session-")
			f := apiStation(t, false)
			data := []byte("line one\nline two\n")
			source := f.stageFile(t, data)
			args := f.serialArgs(t)
			args["command"], args["stdin_artifact"] = "cat; exit 7", source["id"]
			if session {
				args["command_session"] = true
			}
			args["titanx"] = object{"job_id": "job", "command_id": "step", "round": 1}
			dir := t.TempDir()
			task := f.submitFile(t, args)
			if f.readWire(t, task, "\r") != "\r" {
				t.Fatal("not testing initial prompt")
			}
			f.v.feed(t, "\r\nroot@fixture:~# ")
			missing := mode == "cancel" || mode == "cancel-data"
			rejected := mode == "rejected" || mode == "lost-cleanup"
			for step := range 3 {
				reply := f.serialFrame(t, task, dir, true)
				if step == 2 && mode == "cancel" || step == 1 && mode == "cancel-data" {
					// All bytes were written, but the shell returned no end frame.
					f.v.feed(t, "\r\n> \r\n> ")
					f.call(t, "task-cancel", object{"id": task}, 200)
					break
				}
				if step == 2 && rejected {
					// Unlike a missing frame, an explicit failure leaves the
					// shell ready for checked cleanup of this task's own file.
					reply = strings.ReplaceAll(reply, "SD_OK=1", "SD_ERROR=promote")
				}
				f.v.feed(t, reply)
			}
			if rejected {
				// First verify that the uncertain publish left no stage, then
				// reconcile the distinct command input file before releasing the UART.
				f.v.feed(t, f.serialFrame(t, task, dir, true))
				cleanup := f.serialFrame(t, task, dir, true)
				if mode == "lost-cleanup" {
					cleanup = strings.ReplaceAll(cleanup, "SD_OK=1", "SD_ERROR=missing")
				}
				f.v.feed(t, cleanup)
			} else if !missing {
				reply := f.serialFrame(t, task, dir, false)
				if !strings.Contains(reply, string(data)) {
					t.Fatal("unexpected stdin")
				}
				if mode != "lost-exit" {
					f.v.feed(t, reply)
				}
			}
			row := f.waitJob(t, task)
			if session {
				f.checkOnlySessionCommand(t, task, row)
			}
			result := row["result"].(object)
			receipt := result["serial_receipt"].(object)
			want := map[string]string{"ok": "exited", "rejected": "input-discarded", "cancel": "input-unconfirmed", "cancel-data": "input-unconfirmed", "lost-exit": "unconfirmed", "lost-cleanup": "input-unconfirmed"}[mode]
			if receipt["state"] != want || result["cleanup_confirmed"] != (mode == "ok" || mode == "rejected") {
				t.Fatal(row["state"], row["error"], receipt["state"], result["cleanup_confirmed"])
			}
			if mode == "ok" {
				transfer := receipt["stdin_transfer"].(object)
				if receipt["stdout"] != string(data) || receipt["exit_code"] != float64(7) || transfer["sha256"] != source["sha256"] || receipt["titanx"].(object)["round"] != float64(1) {
					t.Fatal("receipt missing evidence")
				}
			}
			if missing && (row["outcome"] != "unknown" || receipt["started_at"] != nil || receipt["exit_code"] != nil) {
				t.Fatal("incomplete upload counted as execution")
			}
			if items, e := os.ReadDir(filepath.Clean(dir)); e != nil || missing && len(items) != 1 || !missing && len(items) != 0 {
				t.Fatal("unexpected remaining fixture files", len(items), e)
			}
			if task != f.submitFile(t, args) {
				t.Fatal("duplicate command")
			}
			f.expect(t, "")
		})
	}
}

// Use the actual assignments, shell printf and execute line. No command
// can create the sentinel before the collector matches the current nonce.
func TestSerialVerifiedShell(t *testing.T) {
	for _, shell := range []string{"/bin/sh", "/bin/bash"} {
		t.Run(filepath.Base(shell), func(t *testing.T) {
			f := apiStation(t, false)
			dir := t.TempDir()
			args := f.serialArgs(t)
			body := strings.Repeat("abc 中文 ' $ % \\ ", 23)
			args["command"] = "printf %s " + stationshell.Quote(body) + " > observed\nprintf done"
			id := f.submitFile(t, args)
			f.readWire(t, id, "\r")
			start := time.Now()
			f.v.feed(t, "\r\n# ")
			wire := f.readWireTimeout(t, id, "\"$__decklab_command\"\r", 12*time.Second)
			if strings.Contains(wire, "eval ") || time.Since(start) < time.Duration(len(wire)/32)*10*time.Millisecond {
				t.Fatal("unverified or unpaced command")
			}
			for _, line := range strings.Split(wire, "\r") {
				if len(line) > 190 {
					t.Fatal("long line", len(line))
				}
			}
			row := child(f.call(t, "task?id="+id, nil, 200), "task")
			if child(row, "progress")["phase"] != "verifying-command" || child(row, "result", "serial_receipt")["started_at"] != nil {
				t.Fatal("staging counted as execution", row["outcome"])
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, shell)
			cmd.Dir = dir
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err = cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = cmd.Wait() })
			if _, err = io.WriteString(in, strings.ReplaceAll(wire, "\r", "\n")); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(out)
			if line, e := reader.ReadString('\n'); e != nil || line != "\n" {
				t.Fatal("missing check prefix", e)
			}
			line, e := reader.ReadString('\n')
			if e != nil || !strings.HasPrefix(line, "__SD_CHECK_") {
				t.Fatal("no shell check", e)
			}
			if _, err = os.Stat(filepath.Join(dir, "observed")); !os.IsNotExist(err) {
				t.Fatal("executed during check")
			}
			// Neither an echo nor the same bytes under an older nonce count.
			f.v.feed(t, wire+"\n"+strings.Replace(line, "__SD_CHECK_", "__SD_CHECK_stale", 1))
			f.expect(t, "")
			f.v.feed(t, "\n"+line)
			trigger := f.readWire(t, id, "\r")
			if trigger != stationshell.RunProbe+"\r" {
				t.Fatal("wrong execution line")
			}
			if _, err = io.WriteString(in, strings.ReplaceAll(trigger, "\r", "\n")); err != nil {
				t.Fatal(err)
			}
			if err = in.Close(); err != nil {
				t.Fatal(err)
			}
			reply, e := io.ReadAll(reader)
			if e != nil {
				t.Fatal(e)
			}
			f.v.feed(t, string(reply))
			done := f.waitJob(t, id)
			receipt := child(done, "result", "serial_receipt")
			data, e := os.ReadFile(filepath.Join(dir, "observed"))
			if done["state"] != "completed" || receipt["stdout"] != "done" || receipt["exit_code"] != float64(0) || e != nil || string(data) != body {
				t.Fatal("shell or journal changed the payload", done["state"], done["error"], e)
			}
			if f.submitFile(t, args) != id {
				t.Fatal("duplicate launch")
			}
			f.expect(t, "")
		})
	}
}

func TestSerialInputNoEnd(t *testing.T) {
	for _, mode := range []string{"short-write", "no-reply", "continuation", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			f.a.write.Lock()
			defer f.a.write.Unlock()
			f.a.newline = "\r"
			guards := 0
			stop := errors.New("second burst refused")
			c := console{a: f.a, guard: func(context.Context) error {
				guards++
				if mode == "short-write" && guards == 3 {
					return stop
				}
				return nil
			}}
			link := c.inputLink(false)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "short-write" {
				if _, err := link.Eval(ctx, strings.Repeat("x", 1348), time.Second); !errors.Is(err, stop) {
					t.Fatal("did not stop before the second write", err)
				}
				f.expect(t, "command -v sha256sum >/d")
			} else {
				done := make(chan error, 1)
				go func() {
					_, err := link.Eval(ctx, ":", time.Second)
					done <- err
				}()
				f.stagedInput(t, "")
				if mode == "cancel" {
					cancel()
				} else if mode == "continuation" {
					f.v.feed(t, "SD_OK=1\r\n__SD_E_old__\r\n> ")
				}
				if err := <-done; err == nil || mode != "cancel" && err.Error() != stationtask.SerialInputFrameTimeout {
					t.Fatal("expected a missing end frame", err)
				}
			}
			before := guards
			for range 3 {
				if _, err := link.Eval(t.Context(), ":", time.Millisecond); err == nil || guards != before {
					t.Fatal("another write after an incomplete staging frame")
				}
			}
			f.expect(t, "")
		})
	}
}

func TestSerialVerifiedInput(t *testing.T) {
	for _, mode := range []string{"ok", "damage", "cancel", "partial-exit", "multi-batch"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			dir := t.TempDir()
			if e := os.Mkdir(filepath.Join(dir, "shell-cases"), 0700); e != nil {
				t.Fatal(e)
			}
			payload := strings.Repeat("#", 1347) + "\n"
			frames := 3
			if mode == "multi-batch" {
				// Exercise the original maximum with poorly compressible bytes.
				// A single write at command pacing would exceed its deadline.
				r := rand.New(rand.NewPCG(1, 2))
				body := make([]byte, stationtransfer.Batch)
				for i := range body {
					body[i] = byte(33 + r.IntN(94))
				}
				body[0], body[len(body)-1] = '#', '\n'
				payload = string(body)
				frames = 2 + (len(body)+serialInputBatch-1)/serialInputBatch
			}
			source := f.stageNamed(t, "titanx-case-script", []byte(payload))
			args := f.serialArgs(t)
			args["command"] = "file='/tmp/shell-cases/sample.sh'\nif [ ! -f \"$file\" ]; then { cat > \"$file\"; }; fi\n#" + strings.Repeat("a", 440)
			args["stdin_artifact"] = source["id"]
			args["titanx"] = object{"job_id": "fixture", "command_id": "stage", "case_code": "SAMPLE", "round": 1}
			id := f.submitFile(t, args)
			f.readWire(t, id, "\r")
			f.v.feed(t, "\r\n# ")
			for range frames {
				f.v.feed(t, f.serialFrame(t, id, dir, true))
			}
			switch mode {
			case "damage":
				f.stagedProbe(t, id, true)
				// The mismatch allows only the original input's checked removal.
				f.v.feed(t, f.serialFrame(t, id, dir, true))
			case "cancel":
				f.readWireTimeout(t, id, "\"$__decklab_command\"\r", 9*time.Second)
				f.call(t, "task-cancel", object{"id": id}, 200)
			default:
				reply := f.serialFrame(t, id, dir, false)
				if mode == "ok" || mode == "multi-batch" {
					f.v.feed(t, reply)
				} else {
					f.v.feed(t, strings.Repeat("x", 5277))
				}
			}
			row := f.waitJob(t, id)
			result := child(row, "result")
			rc := child(result, "serial_receipt")
			step := child(row, "progress")["phase"]
			if child(rc, "stdin_transfer")["sha256"] != source["sha256"] || rc["stdin_size"] != float64(len(payload)) {
				t.Fatal("lost verified input", row["state"], row["error"])
			}
			staged, e := os.ReadFile(filepath.Join(dir, "shell-cases", "sample.sh"))
			temp, err := os.ReadFile(filepath.Join(dir, filepath.Base(text(rc, "stdin_path"))))
			if mode == "cancel" {
				if err != nil || string(temp) != payload {
					t.Fatal("uncertain input changed", err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatal("unexpected temporary file", err)
			}
			if mode == "cancel" || mode == "damage" {
				if !os.IsNotExist(e) || step != "verifying-command" || rc["exit_code"] != nil || rc["started_at"] != nil || rc["wait_rx_bytes"] != nil {
					t.Fatal("unverified input executed or counted as sent", step, row["outcome"])
				}
			} else if e != nil || string(staged) != payload {
				t.Fatal("wrong staged script", e)
			}
			switch mode {
			case "damage":
				if row["state"] != "failed" || row["outcome"] != "not-issued" || row["error"] != stationtask.SerialCommandMismatch || rc["state"] != "input-discarded" || result["cleanup_confirmed"] != true {
					t.Fatal("damaged command result", row["state"], row["outcome"], row["error"], rc["state"])
				}
			case "cancel":
				if row["outcome"] != "unknown" || rc["state"] != "input-unconfirmed" || result["cleanup_confirmed"] != false {
					t.Fatal("unverified cleanup lost", row["state"], row["outcome"], row["error"], rc["state"])
				}
			case "partial-exit":
				if step != "waiting-probe-response" || row["outcome"] != "unknown" || rc["state"] != "unconfirmed" || rc["wait_rx_bytes"] != float64(5277) || rc["exit_code"] != nil || result["cleanup_confirmed"] != false {
					t.Fatal("staging bytes confused with exit", row["outcome"], rc["wait_rx_bytes"])
				}
			case "ok", "multi-batch":
				if row["state"] != "completed" || rc["exit_code"] != float64(0) || result["cleanup_confirmed"] != true {
					t.Fatal("did not confirm exit", row["error"])
				}
			}
			if id != f.submitFile(t, args) {
				t.Fatal("replayed command")
			}
			f.expect(t, "")
		})
	}
}

func TestSerialVerifiedCaseTimeout(t *testing.T) {
	f := apiStation(t, false)
	a := f.changeMode(t, f.a, "port")
	item := child(f.call(t, "board-test-cases", object{"name": "串口校验", "timeout": 2, "commands": []object{{"command": "printf one\nprintf two"}}}, 200), "case")
	f.v.feed(t, "\r\n# ")
	awaitBytes(t, a, "\r\n# ")
	args := serialCaseArgs(a, item)
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	f.readWire(t, id, "\"$__decklab_command\"\r")
	row := f.waitJob(t, id)
	rc := child(row, "result", "serial_receipt")
	if row["state"] != "failed" || row["outcome"] != "not-issued" || row["error"] != stationtask.SerialCheckTimeout || child(row, "progress")["phase"] != "verifying-command" || rc["exit_code"] != nil || rc["wait_rx_bytes"] != nil || rc["started_at"] != nil {
		t.Fatal("check timeout recorded as a dispatched command", row["state"], row["outcome"], row["error"])
	}
	f.expect(t, "")
}

// A reconnect while waiting for the variable must not let either the
// previous shell or the new attachment receive an execute line.
func TestSerialVerifiedReconnect(t *testing.T) {
	opts, first := prepareAPIStation(t, false, 0)
	port := virtualPort(t, opts.Directory, "other")
	f := openAPIStation(t, opts, first)
	a := f.changeMode(t, f.s.ports["other"], "port")
	item := child(f.call(t, "board-test-cases", object{"name": "串口重连", "timeout": 10, "commands": []object{
		{"command": "echo first"}, {"command": "printf two\nprintf three"}}}, 200), "case")
	port.feed(t, "\r\n# ")
	awaitBytes(t, a, "\r\n# ")
	id := text(child(f.call(t, "task-start", serialCaseArgs(a, item), 202), "task"), "id")
	serialCaseReply(t, f, port, id, "echo first", "first", 0)
	reader := *f
	reader.v = port
	reader.readWire(t, id, "\"$__decklab_command\"\r")
	if err := os.Remove(filepath.Join(opts.Directory, "other")); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	row := f.waitJob(t, id)
	rc := child(row, "result", "serial_receipt")
	steps := child(rc, "local_case")["steps"].([]any)
	if row["state"] == "completed" || child(row, "progress")["phase"] != "verifying-command" ||
		steps[0].(object)["exit_code"] != float64(0) || steps[1].(object)["started_at"] != nil || rc["wait_rx_bytes"] != nil {
		t.Fatal("wrong disconnect evidence", row["state"], row["error"])
	}
	reader.v = virtualPort(t, opts.Directory, "other")
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next := f.s.ports["other"]; next == nil || next.id == a.id {
		t.Fatal("reused stale connection")
	}
	reader.expect(t, "")
}
