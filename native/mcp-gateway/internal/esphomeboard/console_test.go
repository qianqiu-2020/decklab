package esphomeboard

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
)

const (
	observedHelp   = "reset <n> | fastboot <n> | power <n> [sec] | status\r\n"
	observedStatus = "b0=0 b1=0 b2=0 b3=0\r\n"
	slot0Active    = "b0=1 b1=0 b2=0 b3=0\r\n"
)

type fixtureLink struct {
	responses  map[string]string
	commands   []string
	readBuffer *strings.Reader
	writeError error
	pending    string
}

func (s *fixtureLink) Write(_ context.Context, data []byte) (int, error) {
	if s.writeError != nil {
		return 1, s.writeError
	}
	data = data[:min(len(data), 3)]
	s.pending += string(data)
	if strings.HasSuffix(s.pending, "\n") {
		s.commands = append(s.commands, s.pending)
		s.readBuffer = strings.NewReader(s.responses[s.pending])
		s.pending = ""
	}
	return len(data), nil
}

func (s *fixtureLink) Read(_ context.Context, bytes []byte) (int, error) {
	return s.readBuffer.Read(bytes)
}

func fixture() *fixtureLink {
	return &fixtureLink{responses: map[string]string{"help\n": observedHelp, "status\n": observedStatus}}
}

func TestInspectRequiresCompleteObservedHelpAndStatus(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		help     string
		status   string
		commands []string
		ok       bool
	}{
		{"real help and status without echo", observedHelp, observedStatus, []string{"help\n", "status\n"}, true},
		{"slot 0 briefly active", observedHelp, slot0Active, []string{"help\n", "status\n"}, true},
		{"wrong controller", "reset <n> | status\r\n", observedStatus, []string{"help\n"}, false},
		{"incomplete help", strings.TrimRight(observedHelp, "\r\n"), observedStatus, []string{"help\n"}, false},
		{"partial status", observedHelp, "b0=0 b1=0\n", []string{"help\n", "status\n"}, false},
		{"stale status before request", observedHelp + observedStatus, "", []string{"help\n", "status\n"}, false},
		{"noise beyond bound", strings.Repeat("x", readLimit) + "\n" + observedHelp, observedStatus, []string{"help\n"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link := &fixtureLink{responses: map[string]string{"help\n": tc.help, "status\n": tc.status}}
			controller, err := Inspect(ctx, link)
			if (err == nil) != tc.ok || (controller != nil) != tc.ok || !slices.Equal(link.commands, tc.commands) {
				t.Fatalf("commands %q, controller present %v, error %v", link.commands, controller != nil, err)
			}
		})
	}
}

func TestControllerUsesZeroBasedSlotsAndFixedPowerDuration(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		action  string
		slot    int
		command string
	}{
		{"reset", 0, "reset 0"},
		{"reset", 3, "reset 3"},
		{"enter-download", 0, "fastboot 0"},
		{"enter-download", 3, "fastboot 3"},
		{"power-on", 0, "power 0 3"},
		{"power-off", 0, "power 0 8"},
		{"wake", 0, "power 0 1"},
		{"wake", 1, ""},
		{"power-on", 1, ""},
		{"power-off", 3, ""},
		{"reset", 4, ""},
		{"enter-download", -1, ""},
		{"reset\nstatus", 0, ""},
	} {
		if Supports(tc.action, tc.slot) != (tc.command != "") {
			t.Fatalf("supports %s on %d disagrees with wire grammar", tc.action, tc.slot)
		}
		link := fixture()
		controller, err := Inspect(ctx, link)
		if err != nil {
			t.Fatal(err)
		}
		if tc.command == "" {
			if outcome, err := controller.Send(ctx, tc.action, tc.slot); outcome != NotIssued || err == nil || len(link.commands) != 2 {
				t.Fatalf("unsupported action reached the port: %s %q %v", outcome, link.commands, err)
			}
			continue
		}
		link.responses[tc.command+"\n"] = "ok: " + tc.command + "\r\n"
		outcome, err := controller.Send(ctx, tc.action, tc.slot)
		if outcome != Acknowledged || err != nil || !slices.Equal(link.commands, []string{"help\n", "status\n", tc.command + "\n"}) {
			t.Fatalf("action %s slot %d: %s, commands %q, error %v", tc.action, tc.slot, outcome, link.commands, err)
		}
	}
}

func TestCommandEchoAndMissingOrWrongAcknowledgementsAreOnlyWritten(t *testing.T) {
	const action = "fastboot 0\n"
	ctx := context.Background()
	// A PCB1 slot pulse describes activity only. It cannot confirm a command or power state.
	for _, reply := range []string{
		"", action, "ok: fastboot 1\r\n", "ok: fastboot 0", "[I] ok: fastboot 0\n", "err: refused\r\n",
		observedStatus + slot0Active + observedStatus,
	} {
		link := fixture()
		// Even an exact acknowledgement read before dispatch cannot confirm it.
		link.responses["status\n"] += "ok: fastboot 0\r\n"
		link.responses[action] = reply
		controller, err := Inspect(ctx, link)
		if err != nil {
			t.Fatal(err)
		}
		if outcome, err := controller.Send(ctx, "enter-download", 0); outcome != Written || err == nil {
			t.Fatalf("reply %q was confused with an acknowledgement: %s %v", reply, outcome, err)
		}
		if outcome, err := controller.Send(ctx, "enter-download", 0); outcome != Unknown || err == nil || len(link.commands) != 3 {
			t.Fatalf("uncertain action was retried: %s %q %v", outcome, link.commands, err)
		}
	}
}

func TestDispatchDistinguishesCancellationBeforeWriteFromInterruptedWrite(t *testing.T) {
	ctx := context.Background()
	link := fixture()
	controller, err := Inspect(ctx, link)
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if outcome, err := controller.Send(canceled, "power-off", 0); outcome != NotIssued || !errors.Is(err, context.Canceled) {
		t.Fatalf("before write: %s %v", outcome, err)
	}
	link.writeError = io.ErrClosedPipe
	if outcome, err := controller.Send(ctx, "power-off", 0); outcome != Unknown || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("interrupted write: %s %v", outcome, err)
	}
}
