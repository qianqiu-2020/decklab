//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func serialCaseArgs(a *attachment, item object) object {
	return object{"key": a.key(), "connection_id": a.id, "serial": "", "client_id": "first", "kind": "serial-command",
		"request_id": randomID(), "serial_case": item["id"], "revision": item["revision"]}
}

func serialCaseReply(t *testing.T, f *apiFixture, port testPort, task, command, output string, code int) {
	t.Helper()
	reader := *f
	reader.v = port
	wire := reader.readWire(t, task, "}\r")
	frame := regexp.MustCompile("__SD_B_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
	exit := regexp.MustCompile("__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__").FindStringSubmatch(wire)
	if len(frame) != 2 || len(exit) != 2 || !strings.Contains(wire, command) {
		t.Fatalf("unexpected command frame: %q", wire)
	}
	port.feed(t, fmt.Sprintf("__SD_B_%s__\r\n%s\r\n__DECKLAB_SERIAL_RC_%s__:%d\r\n\r\n__SD_E_%s__\r\n# ", frame[1], output, exit[1], code, frame[1]))
}

func TestSerialCaseIndependentPortReceipts(t *testing.T) {
	opts, first := prepareAPIStation(t, false, 0)
	second := virtualPort(t, opts.Directory, "second")
	f := openAPIStation(t, opts, first)
	devices := []testPort{first, second}
	ports := []*attachment{f.changeMode(t, f.a, "port"), f.changeMode(t, f.s.ports["second"], "port")}
	body := object{"name": "串口检查", "timeout": 10, "commands": []object{
		{"command": "echo first", "expected": "ready"}, {"command": "echo next", "expected": "done"}}}
	item := child(f.call(t, "board-test-cases", body, 200), "case")
	ids := [2]string{}
	for i, a := range ports {
		devices[i].feed(t, "\r\n# ")
		awaitBytes(t, a, "\r\n# ")
		args := serialCaseArgs(a, item)
		id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
		ids[i] = id
		if id == "" || child(f.call(t, "task-start", args, 202), "task")["id"] != id {
			t.Fatal("lost original request")
		}
		f.call(t, "switch-mode", modeChange(a, "board"), 423)
	}
	if ids[0] == ids[1] {
		t.Fatal("ports shared one task")
	}
	serialCaseReply(t, f, first, ids[0], "echo first", strings.Repeat("x", 4150)+"ready", 0)
	serialCaseReply(t, f, second, ids[1], "echo first", "missing", 0)
	serialCaseReply(t, f, first, ids[0], "echo next", "done", 0)
	for i, id := range ids {
		task := f.waitJob(t, id)
		receipt := child(task, "result", "serial_receipt")
		report := child(receipt, "local_case")
		target := task["targets"].([]any)[0].(object)
		steps := report["steps"].([]any)
		if task["state"] != []string{"completed", "failed"}[i] || target["serial"] != "" ||
			target["connection_id"] != ports[i].id || receipt["reservation_id"] != id || receipt["titanx"] != nil ||
			report["id"] != item["id"] || report["revision"] != item["revision"] || len(steps) != 2 ||
			steps[0].(object)["expected_matched"] != (i == 0) || (steps[1].(object)["started_at"] != nil) != (i == 0) {
			t.Fatalf("wrong task for port %d: %v", i, task)
		}
		if i == 0 && steps[0].(object)["stdout_truncated_bytes"] != float64(59) {
			t.Fatal("truncated output was not identified")
		}
		if i == 1 && task["error"] != "串口用例未找到预期输出" {
			t.Fatalf("missing failure reason: %v", task["error"])
		}
		f.changeMode(t, ports[i], "")
	}
}

func TestSerialCaseRequiresOwnerRevisionAndCurrentPort(t *testing.T) {
	f := apiStation(t, false)
	body := object{"name": "旧脚本", "script": "echo hello", "timeout": 4}
	item := child(f.call(t, "board-test-cases", body, 200), "case")
	board := serialCaseArgs(f.a, item)
	board["serial"] = f.a.serial()
	f.call(t, "task-start", board, 409)
	a := f.changeMode(t, f.a, "port")
	args := serialCaseArgs(a, item)
	for _, field := range []string{"command", "titanx", "stdin_artifact", "timeout", "source"} {
		bad := maps.Clone(args)
		bad[field] = "extra"
		f.call(t, "task-start", bad, 400)
	}
	j := job{r: request{actor: "agent", ctx: t.Context(), data: args}, target: view{a: a}}
	if _, err := j.serialCase(); err == nil {
		t.Fatal("non-owner used saved shell definition")
	}
	body["id"], body["revision"] = item["id"], item["revision"]
	current := child(f.call(t, "board-test-cases", body, 200), "case")
	f.call(t, "task-start", args, 409)
	f.v.feed(t, "login: ")
	awaitBytes(t, a, "login: ")
	id := text(child(f.call(t, "task-start", serialCaseArgs(a, current), 202), "task"), "id")
	if task := f.waitJob(t, id); task["state"] != "failed" || task["error"] != "请先在接口串口终端手动登录 Shell" {
		t.Fatal(task)
	}
	f.expect(t, "")
	stale := serialCaseArgs(a, current)
	next := f.changeMode(t, a, "")
	stale["key"] = next.key()
	f.call(t, "task-start", stale, 404)
	f.v.feed(t, "\r\n# ")
	awaitBytes(t, next, "\r\n# ")
	id = text(child(f.call(t, "task-start", serialCaseArgs(next, current), 202), "task"), "id")
	serialCaseReply(t, f, f.v, id, "echo hello", "hello", 7)
	if task := f.waitJob(t, id); task["state"] != "failed" || child(task, "result", "serial_receipt")["exit_code"] != float64(7) {
		t.Fatal(task)
	}
}

func TestSerialCaseDisconnectPreservesOriginalTask(t *testing.T) {
	opts, first := prepareAPIStation(t, false, 0)
	port := virtualPort(t, opts.Directory, "other")
	f := openAPIStation(t, opts, first)
	a := f.changeMode(t, f.s.ports["other"], "port")
	item := child(f.call(t, "board-test-cases", object{"name": "检测连接", "timeout": 5, "commands": []object{
		{"command": "echo one"}, {"command": "echo two"}, {"command": "echo three"}}}, 200), "case")
	port.feed(t, "\r\n# ")
	awaitBytes(t, a, "\r\n# ")
	args := serialCaseArgs(a, item)
	id := text(child(f.call(t, "task-start", args, 202), "task"), "id")
	serialCaseReply(t, f, port, id, "echo one", "one", 0)
	reader := *f
	reader.v = port
	if !strings.Contains(reader.readWire(t, id, "}\r"), "echo two") {
		t.Fatal("second step was not dispatched")
	}
	if err := os.Remove(filepath.Join(opts.Directory, "other")); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	task := f.waitJob(t, id)
	receipt := child(task, "result", "serial_receipt")
	steps := child(receipt, "local_case")["steps"].([]any)
	if task["state"] == "completed" || receipt["state"] != "unconfirmed" ||
		steps[0].(object)["exit_code"] != float64(0) || steps[1].(object)["exit_code"] != nil ||
		steps[2].(object)["started_at"] != nil {
		t.Fatalf("lost step evidence: %v", task)
	}
	reader.v = virtualPort(t, opts.Directory, "other")
	if err := f.s.Scan(t.Context()); err != nil {
		t.Fatal(err)
	}
	if next := f.s.ports["other"]; next == nil || next.id == a.id {
		t.Fatal("new attachment reused connection")
	}
	reader.expect(t, "")
}
