//go:build decklab_registry_slice && (linux || darwin)

package stationcore

import (
	"os"
	"path/filepath"
	"testing"
)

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
