package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"testing"
)

func TestExampleProtocol(t *testing.T) {
	for _, protocol := range []string{"rsp", "cmsis-dap"} {
		observed := object{"resource": "probe-1", "generation": "g1"}
		target := maps.Clone(observed)
		target["serial"] = "BOARD-ONE"
		if protocol == "cmsis-dap" {
			observed["serial"] = target["serial"]
			observed["usb_path"], target["usb_path"] = "2-3.1", "2-3.1"
		}
		var in, out bytes.Buffer
		commands := json.NewEncoder(&in)
		step := 0
		send := func(method string, params object) {
			step++
			if err := commands.Encode(object{"jsonrpc": "2.0", "id": step, "method": method, "params": params}); err != nil {
				t.Fatal(err)
			}
		}
		send("link.describe", object{"version": 1})
		send("link.open", object{"session_id": "session-1", "identity": target})
		for _, req := range []string{"request-1", "request-2"} {
			send("link.describe", object{"version": 1})
			send("link.call", object{"session_id": "session-1", "identity": target, "request_id": req, "action": "status", "params": object{}})
		}
		send("link.close", object{"session_id": "session-1"})
		serve(&in, &out, protocol, observed)
		replies := json.NewDecoder(&out)
		for i := 1; i <= step; i++ {
			var msg struct {
				ID     int
				Result struct {
					Identity object
					Output   object
					Closed   bool
				}
			}
			if err := replies.Decode(&msg); err != nil || msg.ID != i {
				t.Fatalf("%s frame %d: %+v, %v", protocol, i, msg, err)
			}
			if i == step {
				if !msg.Result.Closed {
					t.Fatal("missing close receipt")
				}
				continue
			}
			if !maps.Equal(msg.Result.Identity, observed) {
				t.Fatalf("changed identity at step %d", i)
			}
			if i == 4 || i == 6 {
				want := object{"simulated": true, "protocol": protocol, "calls": float64(i/2 - 1)}
				if !maps.Equal(msg.Result.Output, want) {
					t.Fatalf("got %v, want %v", msg.Result.Output, want)
				}
			}
		}
	}
}
