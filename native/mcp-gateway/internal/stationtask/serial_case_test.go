package stationtask

import (
	"encoding/json"
	"testing"
)

func TestSerialCaseReceiptKeepsObservedSteps(t *testing.T) {
	start, finish, exit, code, found := 20.5, 21.0, 0, uint8(0), true
	report := &SerialCaseReport{
		ID: "shell-0123456789abcdef01234567", Revision: 2, Name: "console", Timeout: 30,
		Steps: []SerialCaseStep{{Command: "echo ready", Expected: "ready"}, {Command: "echo done"}},
	}
	value := serialBoardReceipt{LocalCase: report, State: "checking"}
	if !report.valid(value) {
		t.Fatal("initial receipt rejected")
	}
	first, second := &report.Steps[0], &report.Steps[1]
	first.Started, first.Finished, first.Exit, first.Stdout, first.Matched = &start, &finish, &exit, "ready", &found
	value.State = "running"
	if !report.valid(value) {
		t.Fatal("valid intermediate receipt rejected")
	}
	saved, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	value.State, value.ExitCode = "exited", &code
	if report.valid(value) {
		t.Fatal("a passing first command cannot finish a two-step case")
	}
	second.Started, second.Finished, second.Exit = &finish, &finish, &exit
	if !report.valid(value) || !sameSerialCase(saved, report) {
		t.Fatal("the same case may append a new step outcome")
	}
	for name, mutate := range map[string]func(*SerialCaseReport){
		"revision":       func(s *SerialCaseReport) { s.Revision++ },
		"command":        func(s *SerialCaseReport) { s.Steps[1].Command = "echo changed" },
		"expectation":    func(s *SerialCaseReport) { s.Steps[1].Expected = "done" },
		"output":         func(s *SerialCaseReport) { s.Steps[0].Stdout = "ready again" },
		"remove outcome": func(s *SerialCaseReport) { s.Steps[0].Exit = nil },
	} {
		t.Run(name, func(t *testing.T) {
			changed := *report
			changed.Steps = append([]SerialCaseStep(nil), report.Steps...)
			mutate(&changed)
			if sameSerialCase(saved, &changed) {
				t.Fatal("accepted a changed case or prior result")
			}
		})
	}
	found = false
	first.Stdout = "missing"
	if report.valid(value) {
		t.Fatal("advanced after the first expectation failed")
	}
	*second = SerialCaseStep{Command: "echo done"}
	if !report.valid(value) || first.Passed() {
		t.Fatal("a zero exit with missing expected text must retain its failure")
	}
}
