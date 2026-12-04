package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

const (
	describeRequest = `{"jsonrpc":"2.0","id":"describe","method":"driver.describe","params":{"protocol":1}}` + "\n"
	resetZero       = `{"jsonrpc":"2.0","id":"execute","method":"control.execute","params":{"protocol":1,"serial":"BOARD","controller":"fixture","port":"COM12","slot":0,"action":"reset"}}` + "\n"
	statusZero      = "b0=0 b1=0 b2=0 b3=0\r\n"
	readLimit       = 16 * 1024
)

func TestDescribeAndAcceptExplicitSlotZero(t *testing.T) {
	var output bytes.Buffer
	var invoked []any
	code := serve(strings.NewReader(describeRequest+resetZero+resetZero), &output, options{controller: "fixture", baud: 115200},
		func(port string, baud int, action string, slot int) error {
			invoked = append(invoked, port, baud, action, slot)
			return nil
		})
	if code != 0 || !reflect.DeepEqual(invoked, []any{"COM12", 115200, "reset", 0}) {
		t.Fatalf("exit %d, executor received %v", code, invoked)
	}
	decoder := json.NewDecoder(&output)
	var first, second struct {
		ID     string         `json:"id"`
		Result map[string]any `json:"result"`
	}
	if decoder.Decode(&first) != nil || decoder.Decode(&second) != nil {
		t.Fatal("missing RPC replies")
	}
	if first.ID != "describe" || first.Result["id"] != "esphome-board" ||
		!reflect.DeepEqual(first.Result["actions"], []any{"reset"}) || second.ID != "execute" ||
		second.Result["outcome"] != "acknowledged" || len(second.Result["receipt_id"].(string)) != 32 {
		t.Fatalf("invalid replies: %+v %+v", first, second)
	}
}

func TestRejectsInvalidBoardBindingBeforeOpeningPort(t *testing.T) {
	requests := []string{
		strings.Replace(resetZero, `"slot":0,`, "", 1),
		strings.Replace(resetZero, `"slot":0`, `"slot":4`, 1),
		strings.Replace(resetZero, `"slot":0`, `"slot":-1`, 1),
		strings.Replace(resetZero, `"slot":0`, `"slot":0,"slot":1`, 1),
		strings.Replace(resetZero, `"fixture"`, `"other-controller"`, 1),
		strings.Replace(resetZero, `"reset"`, `"power-on"`, 1),
		strings.Replace(resetZero, `"reset"`, `"reset\nstatus"`, 1),
	}
	for _, line := range requests {
		var output bytes.Buffer
		code := serve(strings.NewReader(describeRequest+line), &output, options{controller: "fixture", baud: 115200},
			func(string, int, string, int) error {
				t.Fatal("unsafe request reached the serial port")
				return nil
			})
		if code == 0 {
			t.Fatalf("accepted %s", line)
		}
	}
}

type scriptedConsole struct {
	responses map[string]string
	commands  []string
	pending   string
	buffer    *strings.Reader
	writeErr  error
}

func (*scriptedConsole) Close() {}

func (s *scriptedConsole) Write(_ context.Context, data []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	// Only partially accept writes to exercise actual write continuation.
	data = data[:min(3, len(data))]
	s.pending += string(data)
	if strings.HasSuffix(s.pending, "\n") {
		s.commands = append(s.commands, s.pending)
		s.buffer = strings.NewReader(s.responses[s.pending])
		s.pending = ""
	}
	return len(data), nil
}

func (s *scriptedConsole) Read(_ context.Context, data []byte) (int, error) {
	return s.buffer.Read(data)
}

func TestControlRequiresStatusAndCompleteMatchingAcknowledgement(t *testing.T) {
	const expected = "ok: reset 0\r\n"
	for _, test := range []struct {
		name     string
		status   string
		receipt  string
		commands []string
		passes   bool
	}{
		{"confirmed", "[I] unrelated log\r\n" + statusZero, "\x1b[0;32m[I] unrelated log\x1b[0m\r\n" + expected, []string{"status\n", "reset 0\n"}, true},
		{"wrong firmware", "console login:\r\n", expected, []string{"status\n"}, false},
		{"unsupported status", "err: unknown command, try 'help'\r\n", expected, []string{"status\n"}, false},
		{"wrong slot", statusZero, "ok: reset 1\r\n", []string{"status\n", "reset 0\n"}, false},
		{"ambient log", statusZero, "[I] " + expected, []string{"status\n", "reset 0\n"}, false},
		{"incomplete ack", statusZero, "ok: reset 0", []string{"status\n", "reset 0\n"}, false},
		{"stale ack", statusZero + expected, "", []string{"status\n", "reset 0\n"}, false},
		{"bounded before status", strings.Repeat("x", readLimit) + "\n" + statusZero, expected, []string{"status\n"}, false},
		{"bounded waiting for ack", statusZero, strings.Repeat("x", readLimit) + "\n" + expected, []string{"status\n", "reset 0\n"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := &scriptedConsole{responses: map[string]string{"status\n": test.status, "reset 0\n": test.receipt}}
			err := exchange(context.Background(), s, "reset", 0)
			if (err == nil) != test.passes || !reflect.DeepEqual(s.commands, test.commands) {
				t.Fatalf("commands %q, error %v", s.commands, err)
			}
		})
	}
}

func TestControlSendsNothingElseAfterWriteFailure(t *testing.T) {
	s := &scriptedConsole{writeErr: io.ErrClosedPipe}
	if err := exchange(context.Background(), s, "reset", 0); !errors.Is(err, io.ErrClosedPipe) || len(s.commands) != 0 {
		t.Fatalf("commands %q, error %v", s.commands, err)
	}
}

func TestFourSlotProfileReportsOnlyVerifiedAcknowledgements(t *testing.T) {
	options := options{controller: "fixture", baud: 115200, profile: fourSlotProfile}
	for _, tc := range []struct {
		name    string
		action  string
		slot    string
		command string
		ack     string
		exit    int
	}{
		{"fastboot on last slot", "enter-download", "3", "fastboot 3\n", "ok: fastboot 3\r\n", 0},
		{"power on sends three seconds", "power-on", "0", "power 0 3\n", "ok: power 0 3\r\n", 0},
		{"power on accepts the firmware duration", "power-on", "0", "power 0 3\n", "ok: power 0 3.0s\r\n", 0},
		{"power off accepts the firmware duration", "power-off", "0", "power 0 8\n", "ok: power 0 8.0s\r\n", 0},
		{"wake accepts a one-second receipt", "wake", "0", "power 0 1\n", "ok: power 0 1.0s\r\n", 0},
		{"wake only works on slot zero", "wake", "1", "", "", 2},
		{"other duration is not a receipt", "power-off", "0", "power 0 8\n", "ok: power 0 3.0s\r\n", 1},
		{"other slot is not a receipt", "power-off", "0", "power 0 8\n", "ok: power 1 8.0s\r\n", 1},
		{"echo is not a receipt", "power-off", "0", "power 0 8\n", "power 0 8\r\n", 1},
		{"power cannot run on slot one", "power-off", "1", "", "", 2},
		{"local write without acknowledgement", "enter-download", "0", "fastboot 0\n", "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := strings.Replace(strings.Replace(resetZero, `"reset"`, `"`+tc.action+`"`, 1), `"slot":0`, `"slot":`+tc.slot, 1)
			console := &scriptedConsole{responses: map[string]string{
				"help\n":   "reset <n> | fastboot <n> | power <n> [sec] | status\r\n",
				"status\n": statusZero,
				tc.command: tc.ack,
			}}
			var output bytes.Buffer
			code := serve(strings.NewReader(describeRequest+request), &output, options,
				func(_ string, _ int, action string, slot int) error {
					return exchangeFourSlot(context.Background(), console, action, slot)
				})
			expected := []string(nil)
			if tc.command != "" {
				expected = []string{"help\n", "status\n", tc.command}
			}
			if code != tc.exit || !reflect.DeepEqual(expected, console.commands) ||
				strings.Contains(output.String(), `"outcome":"acknowledged"`) != (tc.exit == 0) {
				t.Fatalf("exit %d, sent %q, replies %s", code, console.commands, output.String())
			}
			if !strings.Contains(output.String(), `"actions":["reset","enter-download","power-on","power-off","wake"]`) {
				t.Fatalf("unrecognized four-slot capabilities: %s", output.String())
			}
		})
	}
}
