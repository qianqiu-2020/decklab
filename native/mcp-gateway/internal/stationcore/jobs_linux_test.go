//go:build decklab_registry_slice

package stationcore

import (
	"golang.org/x/sys/unix"
	"regexp"
	"strings"
	"testing"
	"time"
)

func (f *apiFixture) readWire(t *testing.T, id, end string) string {
	t.Helper()
	return f.readWireTimeout(t, id, end, 2*time.Second)
}
func (f *apiFixture) readWireTimeout(t *testing.T, id, end string, timeout time.Duration) string {
	t.Helper()
	var b [4096]byte
	wire := ""
	for until := time.Now().Add(timeout); time.Now().Before(until); {
		n, e := unix.Read(f.v.fd, b[:])
		if e == unix.EAGAIN {
			time.Sleep(time.Millisecond * 5)
			continue
		}
		if e != nil {
			t.Fatal(e)
		}
		wire += string(b[:n])
		if strings.HasSuffix(wire, end) {
			return wire
		}
	}
	if id == "" {
		t.Fatalf("no complete private serial frame after %s (%d bytes)", timeout, len(wire))
	}
	receipt := f.call(t, "task?id="+id, nil, 200)["task"].(object)
	t.Fatalf("no frame after %d bytes; task %v %v", len(wire), receipt["state"], receipt["error"])
	return ""
}
func (f *apiFixture) waitJob(t *testing.T, id string) object {
	t.Helper()
	for until := time.Now().Add(4 * time.Second); time.Now().Before(until); {
		row := f.call(t, "task?id="+id, nil, 200)["task"].(object)
		switch row["state"] {
		case "completed", "failed", "cancelled", "interrupted":
			return row
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("job did not stop")
	return nil
}
func (f *apiFixture) serialArgs(t *testing.T) object {
	args := object{"scope": "board", "serial": "BOARD-1", "connection_id": f.a.id, "client_id": "first"}
	proof := f.call(t, "input-claim", args, 200)["execution_lease"]
	delete(args, "scope")
	args["kind"], args["request_id"], args["command"], args["timeout"], args["execution_lease"] = "serial-command", randomID(), "printf '中文' > /dev/null", 1, proof
	return args
}
func TestJobSerialReceipt(t *testing.T) {
	for _, outcome := range []string{"observed", "timeout", "partial", "cancel", "interrupt"} {
		t.Run(outcome, func(t *testing.T) {
			f := apiStation(t, false)
			args := f.serialArgs(t)
			id := text(f.call(t, "task-start", args, 202)["task"].(object), "id")
			if data := f.readWire(t, id, "\r"); data != "\r" {
				t.Fatal("first probe was not a newline")
			}
			f.v.feed(t, "\r\nroot@fixture:~# ")
			wire := f.readWire(t, id, "}\r")
			frame := regexp.MustCompile(`__SD_B_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
			rc := regexp.MustCompile(`__DECKLAB_SERIAL_RC_' '([0-9a-f]{24})__`).FindStringSubmatch(wire)
			if len(frame) != 2 || len(rc) != 2 || strings.Count(wire, "中文") != 1 {
				t.Fatal("bad command frame")
			}
			if replay := f.call(t, "task-start", args, 202)["task"].(object); replay["id"] != id {
				t.Fatal("different active task")
			}
			if row := f.call(t, "task?request_id="+text(args, "request_id"), nil, 200)["task"].(object); row["id"] != id {
				t.Fatal("wrong request record")
			}
			args["command"] = "true"
			f.call(t, "task-start", args, 409)
			args["command"] = "printf '中文' > /dev/null"
			switch outcome {
			case "observed":
				f.v.feed(t, "__SD_B_"+frame[1]+"__\r\nhello\r\n__DECKLAB_SERIAL_RC_"+rc[1]+"__:7\r\n\r\n__SD_E_"+frame[1]+"__\r\n# ")
			case "partial":
				f.v.feed(t, "echo only")
			case "interrupt":
				row := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object)
				op := row["operation"].(object)
				if row["busy"] != true || op["kind"] != "serial-command" {
					t.Fatal("missing active operation")
				}
				cancel := object{"serial": "BOARD-1", "connection_id": f.a.id, "id": "stale"}
				f.call(t, "operation-cancel", cancel, 404)
				cancel["id"] = op["id"]
				f.call(t, "operation-cancel", cancel, 200)
			case "cancel":
				f.call(t, "task-cancel", object{"id": id}, 200)
			}
			task := f.waitJob(t, id)
			result, _ := task["result"].(object)
			receipt, _ := result["serial_receipt"].(object)
			if outcome == "observed" {
				if task["state"] != "completed" || receipt["exit_code"] != float64(7) || receipt["stdout"] != "hello" || result["cleanup_confirmed"] != true {
					t.Fatal("receipt mismatch", task["state"], task["error"], receipt["state"], receipt["stdout"], receipt["exit_code"])
				}
			} else if task["state"] == "completed" || receipt["state"] != "unconfirmed" || result["cleanup_confirmed"] != false {
				t.Fatal("lost uncertainty", task["state"], task["error"], receipt["state"])
			}
			var want any
			switch outcome {
			case "timeout":
				want = float64(0)
			case "partial":
				want = float64(len("echo only"))
			}
			if receipt["wait_rx_bytes"] != want {
				t.Fatalf("wait_rx_bytes = %v, want %v", receipt["wait_rx_bytes"], want)
			}
			device := f.call(t, "devices", nil, 200)["devices"].([]any)[0].(object)
			silent := child(device, "serial_health")["no_rx_since"] != nil
			if device["alive"] != true || silent != (outcome == "timeout") {
				t.Fatal("capture liveness confused with command response", child(device, "serial_health"))
			}
			if replay := f.call(t, "task-start", args, 202)["task"].(object); replay["id"] != id {
				t.Fatal("different terminal task")
			}
			f.expect(t, "")
		})
	}
}
func TestJobSerialRequiresProof(t *testing.T) {
	f := apiStation(t, false)
	args := f.serialArgs(t)
	delete(args, "execution_lease")
	f.call(t, "task-start", args, 423)
	f.expect(t, "")
}
