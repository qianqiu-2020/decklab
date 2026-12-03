package stationlease

import "testing"

func TestTerminalControllerTransitions(t *testing.T) {
	agent := terminalController{Actor: "device-agent/fixture"}
	browser := terminalController{Actor: "web", Client: "page-a"}
	observer := terminalController{Actor: "web", Client: "page-b"}
	unnamed := terminalController{Actor: "web"}
	current, stale := int64(5), int64(4)
	for _, tt := range []struct {
		name string
		req  terminalControlRequest
		want string
	}{
		{"initial", terminalControlRequest{Action: "control", Target: browser}, "change"},
		{"existing controller", terminalControlRequest{Action: "control", Target: browser, Current: &browser}, "keep"},
		{"observer", terminalControlRequest{Action: "control", Target: observer, Current: &browser}, "denied"},
		{"remember agent", terminalControlRequest{Action: "control", Target: browser, Current: &agent, Takeover: true}, "remember-current"},
		{"unnamed web owner", terminalControlRequest{Action: "control", Target: browser, Current: &unnamed, Takeover: true}, "change"},
		{"reclaim", terminalControlRequest{Action: "control", Target: agent, Current: &browser, ReturnTo: &agent, Takeover: true}, "clear-return"},
		{"intervening takeover", terminalControlRequest{Action: "control", Target: observer, Current: &browser, ReturnTo: &agent, Takeover: true}, "change"},
		{"stale takeover", terminalControlRequest{Action: "control", Target: observer, Current: &browser, Takeover: true, Revision: current, Expected: &stale}, "denied"},
		{"release", terminalControlRequest{Action: "release", Target: browser, Current: &browser, Revision: current, Expected: &current}, "release"},
		{"closed release", terminalControlRequest{Action: "release", Target: browser, Current: &browser, Revision: current, Expected: &current, Closed: true}, "denied"},
		{"release without revision", terminalControlRequest{Action: "release", Target: browser, Current: &browser, Revision: current}, "denied"},
		{"observer release", terminalControlRequest{Action: "release", Target: observer, Current: &browser, Revision: current, Expected: &current}, "denied"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := terminalControl(tt.req); err != nil || got != tt.want {
				t.Fatalf("terminal control = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}
