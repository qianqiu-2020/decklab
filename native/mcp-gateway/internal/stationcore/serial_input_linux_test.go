//go:build decklab_registry_slice

package stationcore

import (
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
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

func (f *apiFixture) serialFrame(t *testing.T, task, dir string, transfer bool) string {
	t.Helper()
	end := "}\r"
	if transfer {
		end = "unset __decklab_transfer __decklab_transfer_nl\r"
	}
	raw := strings.ReplaceAll(f.readWire(t, task, end), "\r", "\n")
	if transfer {
		if !strings.HasPrefix(raw, "__decklab_transfer=''") {
			t.Fatal("unexpected transfer helper")
		}
		raw, _, _ = strings.Cut(raw, `eval "$__decklab_transfer"`)
		b, e := exec.CommandContext(t.Context(), "/bin/sh", "-c", raw+`printf %s "$__decklab_transfer"`).Output()
		if e != nil {
			t.Fatal(e)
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
	for _, mode := range []string{"ok", "cancel", "lost-cleanup", "lost-exit"} {
		t.Run(mode, func(t *testing.T) {
			f := apiStation(t, false)
			data := []byte("line one\nline two\n")
			source := f.stageFile(t, data)
			args := f.serialArgs(t)
			args["command"], args["stdin_artifact"] = "cat; exit 7", source["id"]
			args["titanx"] = object{"job_id": "job", "command_id": "step", "round": 1}
			dir := t.TempDir()
			task := f.submitFile(t, args)
			if f.readWire(t, task, "\r") != "\r" {
				t.Fatal("not testing initial prompt")
			}
			f.v.feed(t, "\r\nroot@fixture:~# ")
			for step := range 3 {
				reply := f.serialFrame(t, task, dir, true)
				if step == 2 && (mode == "cancel" || mode == "lost-cleanup") {
					f.call(t, "task-cancel", object{"id": task}, 200)
				} else {
					f.v.feed(t, reply)
				}
			}
			if mode == "cancel" || mode == "lost-cleanup" {
				// First verify that the uncertain publish left no stage, then
				// reconcile the distinct command input file before releasing the UART.
				f.v.feed(t, f.serialFrame(t, task, dir, true))
				cleanup := f.serialFrame(t, task, dir, true)
				if mode == "lost-cleanup" {
					cleanup = strings.ReplaceAll(cleanup, "SD_OK=1", "SD_ERROR=missing")
				}
				f.v.feed(t, cleanup)
			} else {
				reply := f.serialFrame(t, task, dir, false)
				if !strings.Contains(reply, string(data)) {
					t.Fatal("unexpected stdin")
				}
				if mode != "lost-exit" {
					f.v.feed(t, reply)
				}
			}
			row := f.waitJob(t, task)
			result := row["result"].(object)
			receipt := result["serial_receipt"].(object)
			want := map[string]string{"ok": "exited", "cancel": "input-discarded", "lost-exit": "unconfirmed", "lost-cleanup": "input-unconfirmed"}[mode]
			if receipt["state"] != want || result["cleanup_confirmed"] != (!strings.HasPrefix(mode, "lost")) {
				t.Fatal(row["state"], row["error"], receipt["state"], result["cleanup_confirmed"])
			}
			if mode == "ok" {
				transfer := receipt["stdin_transfer"].(object)
				if receipt["stdout"] != string(data) || receipt["exit_code"] != float64(7) || transfer["sha256"] != source["sha256"] || receipt["titanx"].(object)["round"] != float64(1) {
					t.Fatal("receipt missing evidence")
				}
			}
			if items, e := os.ReadDir(filepath.Clean(dir)); e != nil || len(items) != 0 {
				t.Fatal("fixture files remain", e)
			}
			if task != f.submitFile(t, args) {
				t.Fatal("duplicate command")
			}
			f.expect(t, "")
		})
	}
}
