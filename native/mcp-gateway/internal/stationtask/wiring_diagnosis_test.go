//go:build decklab_registry_slice

package stationtask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
)

// baseEvidence builds minimal valid evidence with controller, executor, and UART
// all present so a specific step can be exercised from a known passing baseline.
func baseEvidence(mode string) wiringDiagnosisEvidence {
	return wiringDiagnosisEvidence{
		Version: 1,
		Mode:    mode,
		Controller: &wiringController{
			Provider:     "esphome-board",
			Key:          "ctrl-1",
			ConnectionID: "conn-ctrl",
			Identity:     "unit-1",
			Present:      true,
			Transport:    "serial",
		},
		Executor: &wiringExecutor{
			Available:      true,
			EEPROMIdentity: mode == wiringDiagnosisModeIdentity,
			Capabilities:   []string{"ram_boot"},
		},
		UART: &wiringUART{
			wiringPort: wiringPort{
				ConnectionID: "conn-uart",
				Dev:          "/dev/ttyUSB0",
				ByPath:       "/dev/serial/by-path/pci-0000:00:14.0-usb-0:1:1.0-port0",
				Serial:       "",
			},
			Collecting: true,
		},
	}
}

func identityEvidence() wiringDiagnosisEvidence {
	e := baseEvidence(wiringDiagnosisModeIdentity)
	e.Control = &wiringControl{Result: "acknowledged"}
	e.BootOutput = []wiringBootOutput{{
		wiringPort: wiringPort{ConnectionID: "conn-uart", Dev: "/dev/ttyUSB0"},
		Marker:     "bootrom", ElapsedMS: 400,
	}}
	e.NewUSB = []wiringNewUSB{{
		TargetID: "aabbccddeeff001122334455", TargetGeneration: "aabbccddeeff001122334456",
		Endpoint: "2-3.1", Mode: "bootrom", Serial: "",
	}}
	e.Loader = &wiringLoader{Prepared: true, Mode: "loader"}
	e.Echo = &wiringEcho{Sent: true, Status: "unique",
		Consoles: []wiringPort{{ConnectionID: "conn-uart", Dev: "/dev/ttyUSB0"}}}
	e.Identity = &wiringIdentity{Status: "confirmed", Serial: "BOARD-001", Source: "eeprom"}
	e.Binding = &wiringBinding{Status: "bound"}
	return e
}

func TestWiringClassifierTableCoverage(t *testing.T) {
	type row struct {
		name     string
		patch    func(e *wiringDiagnosisEvidence)
		wantCode string
	}
	rows := []row{
		{"ok-identity", nil, "ok"},
		{"ready-preflight", func(e *wiringDiagnosisEvidence) {
			e.Control = nil
			e.BootOutput = nil
			e.NewUSB = nil
			e.Loader = nil
			e.Echo = nil
			e.Identity = nil
			e.Binding = nil
		}, "ready"},
		{"ready-pair-only", func(e *wiringDiagnosisEvidence) {
			e.Mode = wiringDiagnosisModePairOnly
			e.Executor.EEPROMIdentity = false
			e.Control = nil
			e.BootOutput = nil
			e.NewUSB = nil
			e.Loader = nil
			e.Echo = nil
			e.Identity = nil
			e.Binding = nil
		}, "ready-pair-only"},
		{"pair-only-pending-serial", func(e *wiringDiagnosisEvidence) {
			e.Mode = wiringDiagnosisModePairOnly
			e.Executor.EEPROMIdentity = false
			e.Identity = &wiringIdentity{Status: "pending"}
			e.Binding = &wiringBinding{Status: "not-requested"}
		}, "pair-only-pending-serial"},
		{"controller-offline", func(e *wiringDiagnosisEvidence) {
			e.Controller.Present = false
		}, "controller-offline"},
		{"executor-unavailable", func(e *wiringDiagnosisEvidence) {
			e.Executor.Available = false
		}, "executor-unavailable"},
		{"executor-no-eeprom", func(e *wiringDiagnosisEvidence) {
			e.Executor.EEPROMIdentity = false
		}, "executor-unavailable"},
		{"uart-not-collected", func(e *wiringDiagnosisEvidence) {
			e.UART.Collecting = false
		}, "uart-not-collected"},
		{"uart-already-identified", func(e *wiringDiagnosisEvidence) {
			e.UART.Serial = "BOARD-XYZ"
		}, "uart-already-identified"},
		{"controller-not-acknowledged", func(e *wiringDiagnosisEvidence) {
			e.Control = &wiringControl{Result: "not-acknowledged"}
		}, "controller-not-acknowledged"},
		{"no-boot-output", func(e *wiringDiagnosisEvidence) {
			e.BootOutput = []wiringBootOutput{}
			e.NewUSB = []wiringNewUSB{}
		}, "no-boot-output"},
		{"boot-output-unmarked", func(e *wiringDiagnosisEvidence) {
			e.BootOutput = []wiringBootOutput{{
				wiringPort: wiringPort{ConnectionID: "conn-uart", Dev: "/dev/ttyUSB0"},
				Marker:     "", ElapsedMS: 400,
			}}
			e.NewUSB = nil
		}, "boot-output-unmarked"},
		{"no-new-usb", func(e *wiringDiagnosisEvidence) {
			e.NewUSB = []wiringNewUSB{}
		}, "no-new-usb"},
		{"ambiguous-new-usb", func(e *wiringDiagnosisEvidence) {
			e.NewUSB = append(e.NewUSB, wiringNewUSB{
				TargetID: "aabbccddeeff001122334457", TargetGeneration: "aabbccddeeff001122334458",
				Endpoint: "2-3.2", Mode: "bootrom",
			})
		}, "ambiguous-new-usb"},
		{"loader-unavailable", func(e *wiringDiagnosisEvidence) {
			e.Loader = &wiringLoader{Prepared: false, Reason: "unavailable"}
		}, "loader-unavailable"},
		{"loader-prepare-failed", func(e *wiringDiagnosisEvidence) {
			e.Loader = &wiringLoader{Prepared: false, Reason: "prepare-failed"}
		}, "loader-prepare-failed"},
		{"uart-not-wired", func(e *wiringDiagnosisEvidence) {
			e.Echo = &wiringEcho{Sent: true, Status: "none", Consoles: []wiringPort{}}
		}, "uart-not-wired"},
		{"uart-ambiguous", func(e *wiringDiagnosisEvidence) {
			e.Echo = &wiringEcho{Sent: true, Status: "ambiguous", Consoles: []wiringPort{}}
		}, "uart-ambiguous"},
		{"echo-from-other-uart", func(e *wiringDiagnosisEvidence) {
			e.Echo = &wiringEcho{Sent: true, Status: "other",
				Consoles: []wiringPort{{ConnectionID: "conn-uart2", Dev: "/dev/ttyUSB1", Serial: "OTHER-001"}}}
		}, "echo-from-other-uart"},
		{"eeprom-empty", func(e *wiringDiagnosisEvidence) {
			e.Identity = &wiringIdentity{Status: "empty"}
		}, "eeprom-empty"},
		{"eeprom-placeholder", func(e *wiringDiagnosisEvidence) {
			e.Identity = &wiringIdentity{Status: "placeholder"}
		}, "eeprom-placeholder"},
		{"eeprom-i2c-failure", func(e *wiringDiagnosisEvidence) {
			e.Identity = &wiringIdentity{Status: "unreadable", Reason: "eeprom-corrupt"}
		}, "eeprom-i2c-failure"},
		{"eeprom-conflict", func(e *wiringDiagnosisEvidence) {
			e.Identity = &wiringIdentity{Status: "conflict"}
		}, "eeprom-conflict"},
		{"serial-mismatch", func(e *wiringDiagnosisEvidence) {
			e.Identity = &wiringIdentity{Status: "mismatch"}
		}, "serial-mismatch"},
		// Without a preselected UART the unique echo decides; zero and
		// several echoes keep their codes.
		{"any-uart-unique", func(e *wiringDiagnosisEvidence) { e.AnyUART, e.UART = true, nil }, "ok"},
		{"any-uart-none", func(e *wiringDiagnosisEvidence) {
			e.AnyUART, e.UART = true, nil
			e.Echo = &wiringEcho{Sent: true, Status: "none", Consoles: []wiringPort{}}
		}, "uart-not-wired"},
		{"any-uart-ambiguous", func(e *wiringDiagnosisEvidence) {
			e.AnyUART, e.UART = true, nil
			e.Echo = &wiringEcho{Sent: true, Status: "ambiguous", Consoles: []wiringPort{}}
		}, "uart-ambiguous"},
		{"any-uart-eeprom-empty", func(e *wiringDiagnosisEvidence) {
			e.AnyUART, e.UART = true, nil
			e.Identity = &wiringIdentity{Status: "empty"}
		}, "eeprom-empty"},
		// The unique echo's console was busy or bind-uart was refused: no
		// identity was read, so this is never an EEPROM bus fault.
		{"any-uart-claim-failed", func(e *wiringDiagnosisEvidence) {
			e.AnyUART, e.UART, e.Identity = true, nil, nil
			e.Binding, e.Error = &wiringBinding{Status: "failed"}, "回显串口正在使用，请结束后重试"
		}, "unknown"},
		// A verification may pass on the USB serial alone; another serial fails.
		{"verify-usb-serial", func(e *wiringDiagnosisEvidence) {
			e.Mode, e.AnyUART, e.UART = wiringDiagnosisModeVerify, true, nil
			e.Echo = &wiringEcho{Sent: true, Status: "none", Consoles: []wiringPort{}}
			e.Binding = &wiringBinding{Status: "not-requested"}
		}, "ok"},
		{"verify-mismatch", func(e *wiringDiagnosisEvidence) {
			e.Mode, e.AnyUART, e.UART = wiringDiagnosisModeVerify, true, nil
			e.Echo = &wiringEcho{Sent: true, Status: "none", Consoles: []wiringPort{}}
			e.Identity = &wiringIdentity{Status: "mismatch"}
		}, "serial-mismatch"},
		{"verify-other-uart", func(e *wiringDiagnosisEvidence) {
			e.Mode, e.AnyUART, e.UART = wiringDiagnosisModeVerify, true, nil
			e.Echo = &wiringEcho{Sent: true, Status: "other",
				Consoles: []wiringPort{{ConnectionID: "conn-uart2", Dev: "/dev/ttyUSB1", Serial: "OTHER-001"}}}
		}, "echo-from-other-uart"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			e := identityEvidence()
			if row.patch != nil {
				row.patch(&e)
			}
			d, err := classifyWiringDiagnosis(e)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if d.Code != row.wantCode {
				t.Errorf("code = %q, want %q", d.Code, row.wantCode)
			}
		})
	}
}

func TestWiringPendingBindingRequiresCompleteProbe(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		change     func(*wiringDiagnosisEvidence)
	}{
		{"cancelled", "cancelled", func(e *wiringDiagnosisEvidence) { e.Error = "cancelled" }},
		{"error", "unknown", func(e *wiringDiagnosisEvidence) { e.Error = "probe stopped" }},
		{"missing loader", "unknown", func(e *wiringDiagnosisEvidence) { e.Loader = nil }},
		{"missing echo", "unknown", func(e *wiringDiagnosisEvidence) { e.Echo.Consoles = nil }},
		{"not sent", "unknown", func(e *wiringDiagnosisEvidence) { e.Echo.Sent = false }},
		{"missing serial", "unknown", func(e *wiringDiagnosisEvidence) { e.Identity.Serial = "" }},
		{"warning", "boot-output-unmarked", func(e *wiringDiagnosisEvidence) { e.BootOutput[0].Marker = "" }},
		{"binding failed", "unknown", func(e *wiringDiagnosisEvidence) { e.Binding = &wiringBinding{Status: "failed"} }},
		{"verification", "unknown", func(e *wiringDiagnosisEvidence) { e.Mode = "verify" }},
	} {
		e := identityEvidence()
		e.AnyUART, e.UART, e.Binding = true, nil, nil
		tc.change(&e)
		d, err := classifyWiringDiagnosis(e)
		if err != nil || d.Code != tc.want {
			t.Errorf("%s: got %+v %v, want %s", tc.name, d, err, tc.want)
		}
		if !e.Echo.Sent && d.UARTPort != "" {
			t.Errorf("unsent echo supplied a port: %s", d.UARTPort)
		}
	}
}

func TestWiringVerifyAndAnyUARTEvidenceShape(t *testing.T) {
	for name, patch := range map[string]func(e *wiringDiagnosisEvidence){
		"verify needs any_uart":            func(e *wiringDiagnosisEvidence) { e.Mode = wiringDiagnosisModeVerify },
		"any_uart has no preselected UART": func(e *wiringDiagnosisEvidence) { e.AnyUART = true },
		"unknown mode":                     func(e *wiringDiagnosisEvidence) { e.Mode = "rebind" },
	} {
		e := identityEvidence()
		patch(&e)
		if _, err := classifyWiringDiagnosis(e); err == nil {
			t.Errorf("%s: invalid evidence was classified", name)
		}
	}
}

func TestWiringFirstFailureWins(t *testing.T) {
	// controller-offline must win over uart-not-collected.
	e := identityEvidence()
	e.Controller.Present = false
	e.UART.Collecting = false
	d, err := classifyWiringDiagnosis(e)
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != "controller-offline" {
		t.Errorf("code = %q, want controller-offline", d.Code)
	}
	// All steps after the first failure must be "skip".
	sawFail := false
	for _, check := range d.Checks {
		if check.Status == "fail" {
			if sawFail {
				t.Errorf("step %q is fail but an earlier step already failed", check.Step)
			}
			sawFail = true
		} else if sawFail && check.Status != "skip" {
			t.Errorf("step %q after failure is %q, want skip", check.Step, check.Status)
		}
	}
	if !sawFail {
		t.Error("expected at least one fail step")
	}
}

func TestWiringPendingPreflight(t *testing.T) {
	// A preflight with controller+executor+uart but no control evidence yet.
	e := baseEvidence(wiringDiagnosisModeIdentity)
	d, err := classifyWiringDiagnosis(e)
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != "ready" {
		t.Errorf("code = %q, want ready", d.Code)
	}
	// controller and control-step: controller=ok, control=pending, rest=pending.
	for i, check := range d.Checks {
		switch check.Step {
		case "controller":
			if check.Status != "ok" {
				t.Errorf("step %q = %q, want ok", check.Step, check.Status)
			}
		default:
			if i == 0 {
				continue
			}
			if check.Status != "pending" {
				t.Errorf("step %q = %q, want pending", check.Step, check.Status)
			}
		}
	}
}

func TestWiringEvidenceSizeLimits(t *testing.T) {
	// Over-limit boot_output.
	e := identityEvidence()
	for i := 0; i < maxWiringBootOutputs+1; i++ {
		e.BootOutput = append(e.BootOutput, wiringBootOutput{
			wiringPort: wiringPort{ConnectionID: "c", Dev: "/dev/ttyUSB0"},
			Marker:     "linux",
		})
	}
	if e.valid() {
		t.Error("expected valid() = false with too many boot_output entries")
	}
}

func TestWiringUnknownFieldsRejected(t *testing.T) {
	raw := []byte(`{"version":1,"mode":"identity","unknown_key":"value"}`)
	_, err := decodeWiringEvidence(raw)
	if err == nil {
		t.Error("expected error for unknown field")
	}
}

func TestWiringEvidenceTooLarge(t *testing.T) {
	// A single very long string in a path field should be caught by valid().
	e := baseEvidence(wiringDiagnosisModeIdentity)
	e.UART.ByPath = strings.Repeat("a", maxWiringPathBytes+1)
	if e.valid() {
		t.Error("expected valid() = false with oversized by_path")
	}
}

func TestWiringDecodeEvidenceRaw(t *testing.T) {
	e := identityEvidence()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeWiringEvidence(raw)
	if err != nil {
		t.Fatalf("decodeWiringEvidence: %v", err)
	}
	if got.Version != e.Version || got.Mode != e.Mode || got.Controller == nil || !got.Controller.Present {
		t.Error("decoded evidence does not match input")
	}
}

func TestWiringDiagnosisRoundTrip(t *testing.T) {
	e := identityEvidence()
	d, err := classifyWiringDiagnosis(e)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decodeWiringDiagnosis(raw)
	if !ok {
		t.Fatal("decodeWiringDiagnosis returned false")
	}
	if got.Code != d.Code || got.Severity != d.Severity || got.Version != d.Version {
		t.Errorf("round-trip mismatch: got %+v, want %+v", got, d)
	}
}

func TestWiringRotationCarriedOnEchoFromOtherUART(t *testing.T) {
	e := identityEvidence()
	e.Echo = &wiringEcho{Sent: true, Status: "other",
		Consoles: []wiringPort{{ConnectionID: "c2", Dev: "/dev/ttyUSB1", Serial: "OTHER-99"}}}
	d, err := classifyWiringDiagnosis(e)
	if err != nil {
		t.Fatal(err)
	}
	if d.Code != "echo-from-other-uart" {
		t.Errorf("code = %q, want echo-from-other-uart", d.Code)
	}
	if d.Rotation == nil || d.Rotation.FromSerial != "OTHER-99" {
		t.Errorf("rotation = %+v, want FromSerial=OTHER-99", d.Rotation)
	}
}

func TestWiringDiagnoseRequest(t *testing.T) {
	e := identityEvidence()
	raw, _ := json.Marshal(e)
	req := wiringDiagnosisRequest{Action: "classify", Evidence: raw}
	d, err := diagnoseWiringRequest(nil, req)
	if err != nil {
		t.Fatalf("diagnoseWiringRequest: %v", err)
	}
	if d.Code != "ok" {
		t.Errorf("code = %q, want ok", d.Code)
	}
}

func TestWiringDiagnoseRequestBadAction(t *testing.T) {
	e := identityEvidence()
	raw, _ := json.Marshal(e)
	req := wiringDiagnosisRequest{Action: "unknown", Evidence: raw}
	_, err := diagnoseWiringRequest(nil, req)
	if err == nil {
		t.Error("expected error for unknown action")
	}
}

func TestWiringControlResultAcceptsDiagnosis(t *testing.T) {
	e := identityEvidence()
	d, _ := classifyWiringDiagnosis(e)
	diagRaw, _ := json.Marshal(d)
	receipt := controlReceipt{
		Provider: "esphome-board", Controller: "unit-1", Acknowledged: true,
		Transport: "serial", Observation: "not-checked",
	}
	slot := 2
	receipt.Slot = &slot
	receiptRaw, _ := json.Marshal(receipt)
	raw, _ := json.Marshal(map[string]json.RawMessage{
		"control":        receiptRaw,
		"control_result": json.RawMessage(`"acknowledged"`),
		"diagnosis":      diagRaw,
	})
	result, ok := readControlResult(raw)
	if !ok {
		t.Fatal("readControlResult rejected result with valid diagnosis")
	}
	if result.Diagnosis == nil {
		t.Error("diagnosis was dropped from result")
	}
}

func TestWiringControlResultRejectsOversizedDiagnosis(t *testing.T) {
	// Each field is within its own limit, but the whole diagnosis is about
	// 5000 bytes and exceeds maxWiringDiagnosisBytes.
	d, err := classifyWiringDiagnosis(identityEvidence())
	if err != nil {
		t.Fatal(err)
	}
	d.UARTPort, d.USBPath = strings.Repeat("u", 2500), strings.Repeat("p", 2500)
	diagRaw, _ := json.Marshal(d)
	if len(diagRaw) <= maxWiringDiagnosisBytes {
		t.Fatalf("fixture diagnosis is only %d bytes", len(diagRaw))
	}
	if d.valid() {
		t.Error("oversized diagnosis passed valid()")
	}
	slot := 2
	receiptRaw, _ := json.Marshal(controlReceipt{Provider: "esphome-board", Controller: "unit-1", Acknowledged: true,
		Transport: "serial", Observation: "not-checked", Slot: &slot})
	raw, _ := json.Marshal(map[string]json.RawMessage{
		"control":        receiptRaw,
		"control_result": json.RawMessage(`"acknowledged"`),
		"diagnosis":      diagRaw,
	})
	if _, ok := readControlResult(raw); ok {
		t.Error("readControlResult accepted an oversized diagnosis")
	}
	// An unknown diagnosis field is rejected as well.
	unknown := strings.Replace(string(mustJSON(t, identityDiagnosis(t))), `"version":1`, `"version":1,"extra":true`, 1)
	raw, _ = json.Marshal(map[string]json.RawMessage{
		"control":        receiptRaw,
		"control_result": json.RawMessage(`"acknowledged"`),
		"diagnosis":      json.RawMessage(unknown),
	})
	if _, ok := readControlResult(raw); ok {
		t.Error("readControlResult accepted a diagnosis with an unknown field")
	}
}

func identityDiagnosis(t *testing.T) wiringDiagnosis {
	t.Helper()
	d, err := classifyWiringDiagnosis(identityEvidence())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mustJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestValidControlPhaseAcceptsNewStages(t *testing.T) {
	for _, phase := range []string{
		"observing-boot-output", "checking-new-usb", "checking-uart-echo",
		"pairing-usb-uart", "classifying-wiring", "wiring-paired-pending-serial", "wiring-identified",
	} {
		if !validControlPhase(phase) {
			t.Errorf("validControlPhase(%q) = false, want true", phase)
		}
	}
}

func TestValidControlPhaseRejectsUnknown(t *testing.T) {
	if validControlPhase("not-a-real-phase") {
		t.Error("validControlPhase(unknown) = true, want false")
	}
}

func TestWiringCodesCoverCancelledUnknownAndSeverity(t *testing.T) {
	cancelled := identityEvidence()
	cancelled.Loader, cancelled.Echo, cancelled.Identity, cancelled.Binding = nil, nil, nil, nil
	cancelled.Error = "cancelled"
	unknown := cancelled
	unknown.Error = "registry rejected the reader"
	for evidence, want := range map[*wiringDiagnosisEvidence]string{&cancelled: "cancelled", &unknown: "unknown"} {
		d, err := classifyWiringDiagnosis(*evidence)
		if err != nil || d.Code != want || d.Severity != "error" || d.Step != "" {
			t.Fatalf("unfinished chain: %+v %v, want %s", d, err, want)
		}
	}
	for code, severity := range wiringDiagnosisCodes {
		if severity != "ok" && severity != "warning" && severity != "error" {
			t.Fatalf("code %s has severity %q", code, severity)
		}
		if len(wiringDiagnosisActions[code]) > maxWiringActions {
			t.Fatalf("code %s has too many actions", code)
		}
	}
	for _, code := range []string{"ok", "ready", "ready-pair-only"} {
		if wiringDiagnosisCodes[code] != "ok" {
			t.Fatalf("%s is not an ok code", code)
		}
	}
	for _, code := range []string{"pair-only-pending-serial", "boot-output-unmarked", "echo-from-other-uart"} {
		if wiringDiagnosisCodes[code] != "warning" {
			t.Fatalf("%s is not a warning code", code)
		}
	}
}

func TestWiringSilentBootROMAndRejectedCandidates(t *testing.T) {
	// A silent BootROM is still proven by the single accepted enumeration.
	e := identityEvidence()
	e.BootOutput = []wiringBootOutput{}
	e.NewUSB = append([]wiringNewUSB{{TargetID: "aabbccddeeff001122334400", TargetGeneration: "aabbccddeeff001122334401",
		Endpoint: "2-3.1", Mode: "loader", AppearedBeforeAck: true, Rejected: "vanished-before-reset"}}, e.NewUSB...)
	d, err := classifyWiringDiagnosis(e)
	if err != nil || d.Code != "ok" || d.Checks[2].Status != "warn" || d.Checks[2].Code != "no-boot-output" ||
		d.TargetID != "aabbccddeeff001122334455" || d.USBPath != "2-3.1" {
		t.Fatalf("silent BootROM with one accepted target: %+v %v", d, err)
	}
	// Only rejected candidates mean no usable enumeration.
	e.NewUSB = e.NewUSB[:1]
	e.BootOutput = []wiringBootOutput{{wiringPort: wiringPort{Dev: "/dev/ttyUSB0"}, Marker: "spl", ElapsedMS: 900}}
	if d, err = classifyWiringDiagnosis(e); err != nil || d.Code != "no-new-usb" || d.Step != "usb" {
		t.Fatalf("rejected candidate counted as new USB: %+v %v", d, err)
	}
}

func TestWiringEvidenceBoundaries(t *testing.T) {
	cases := map[string]func(e *wiringDiagnosisEvidence){
		"five new USB targets": func(e *wiringDiagnosisEvidence) {
			for len(e.NewUSB) <= maxWiringNewUSB {
				e.NewUSB = append(e.NewUSB, e.NewUSB[0])
			}
		},
		"control character": func(e *wiringDiagnosisEvidence) { e.UART.Dev = "/dev/tty\nUSB0" },
		"long reason":       func(e *wiringDiagnosisEvidence) { e.Identity.Reason = strings.Repeat("r", maxWiringReasonBytes+1) },
		"long serial":       func(e *wiringDiagnosisEvidence) { e.Identity.Serial = strings.Repeat("s", maxWiringSerialBytes+1) },
		"unknown state":     func(e *wiringDiagnosisEvidence) { e.Echo.Status = "maybe" },
		"unknown marker":    func(e *wiringDiagnosisEvidence) { e.BootOutput[0].Marker = "kernel" },
		"wrong version":     func(e *wiringDiagnosisEvidence) { e.Version = 2 },
		"negative elapsed":  func(e *wiringDiagnosisEvidence) { e.BootOutput[0].ElapsedMS = -1 },
		"prepared reason":   func(e *wiringDiagnosisEvidence) { e.Loader.Reason = "prepare-failed" },
	}
	for name, patch := range cases {
		e := identityEvidence()
		patch(&e)
		if _, err := classifyWiringDiagnosis(e); err == nil {
			t.Errorf("%s: invalid evidence was classified", name)
		}
		raw, _ := json.Marshal(e)
		if _, err := decodeWiringEvidence(raw); err == nil {
			t.Errorf("%s: invalid evidence was decoded", name)
		}
	}
	raw := mustJSON(t, identityEvidence())
	padded := append([]byte(nil), raw[:len(raw)-1]...)
	padded = append(padded, []byte(`,"error":"`+strings.Repeat("e", maxWiringEvidenceBytes)+`"}`)...)
	if _, err := decodeWiringEvidence(padded); err == nil {
		t.Error("evidence over 16 KiB was decoded")
	}
	duplicate := strings.Replace(string(raw), `"version":1`, `"version":1,"version":1`, 1)
	if _, err := decodeWiringEvidence([]byte(duplicate)); err == nil {
		t.Error("evidence with a duplicate key was decoded")
	}
	if _, err := decodeWiringEvidence(append(append([]byte(nil), raw...), raw...)); err == nil {
		t.Error("two evidence documents were decoded as one")
	}
}

func TestWiringDiagnosisRegistryOperation(t *testing.T) {
	evidence := mustJSON(t, identityEvidence())
	frame := `{"version":1,"sequence":1,"operation":"wiring-diagnosis","action":"classify","evidence":` + string(evidence) + "}\n"
	direct := identityDiagnosis(t)
	for _, board := range []*boardRegistryHandlers{{diagnoseWiring: diagnoseWiringRequest}, nil} {
		var output bytes.Buffer
		err := serveRegistryWithRuntime(t.Context(), strings.NewReader(frame), &output,
			func(context.Context, ReceiptQuery) ReceiptReply {
				t.Fatal("wiring diagnosis reached the receipt query handler")
				return ReceiptReply{}
			}, nil, nil, board, nil)
		if err != nil {
			t.Fatal(err)
		}
		var reply struct {
			Status    int              `json:"status"`
			Diagnosis *wiringDiagnosis `json:"diagnosis"`
		}
		if err := json.Unmarshal(output.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if board == nil {
			if reply.Status != 400 || reply.Diagnosis != nil {
				t.Fatalf("registry without board handlers answered a diagnosis: %s", &output)
			}
			continue
		}
		if reply.Status != 200 || reply.Diagnosis == nil || !reflect.DeepEqual(*reply.Diagnosis, direct) {
			t.Fatalf("registry diagnosis differs from the classifier: %s", &output)
		}
	}
	// Frames over the operation limit end the session before classification.
	large := `{"version":1,"sequence":1,"operation":"wiring-diagnosis","action":"classify","evidence":{"error":"` +
		strings.Repeat("e", maxWiringRequestBytes) + `"}}` + "\n"
	var output bytes.Buffer
	err := serveRegistryWithRuntime(t.Context(), strings.NewReader(large), &output, nil, nil, nil,
		&boardRegistryHandlers{diagnoseWiring: func(context.Context, wiringDiagnosisRequest) (wiringDiagnosis, error) {
			t.Fatal("oversized frame reached the classifier")
			return wiringDiagnosis{}, nil
		}}, nil)
	if !errors.Is(err, errRegistryFrame) || output.Len() != 0 {
		t.Fatalf("oversized wiring request was not rejected: %v %s", err, &output)
	}
}

// The classifier never touches the database, so a request deadline must be
// answered like the other reads: a 503 reply and the session keeps serving.
func TestWiringDiagnosisDeadlineKeepsRegistrySession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		evidence := string(mustJSON(t, identityEvidence()))
		input := `{"version":1,"sequence":1,"operation":"wiring-diagnosis","action":"classify","evidence":` + evidence + "}\n" +
			`{"version":1,"sequence":2,"operation":"wiring-diagnosis","action":"classify","evidence":` + evidence + "}\n"
		calls := 0
		board := &boardRegistryHandlers{diagnoseWiring: func(ctx context.Context, req wiringDiagnosisRequest) (wiringDiagnosis, error) {
			calls++
			if calls == 1 {
				<-ctx.Done()
				return wiringDiagnosis{}, ctx.Err()
			}
			return diagnoseWiringRequest(ctx, req)
		}}
		var output bytes.Buffer
		err := serveRegistryWithRuntime(t.Context(), strings.NewReader(input), &output, nil, nil, nil, board, nil)
		if err != nil || calls != 2 {
			t.Fatalf("diagnosis deadline ended the registry session: calls=%d, err=%v", calls, err)
		}
		decoder := json.NewDecoder(&output)
		var timedOut, next registryReply
		if err := decoder.Decode(&timedOut); err != nil || timedOut.Sequence != 1 || timedOut.Status != 503 ||
			timedOut.Detail != "wiring diagnosis timed out" || timedOut.Diagnosis != nil {
			t.Fatalf("unexpected diagnosis timeout reply: %+v, %v", timedOut, err)
		}
		if err := decoder.Decode(&next); err != nil || next.Sequence != 2 || next.Status != 200 || next.Diagnosis == nil {
			t.Fatalf("unexpected reply after the timeout: %+v, %v", next, err)
		}
		if decoder.Decode(new(registryReply)) != io.EOF {
			t.Fatal("unexpected trailing reply")
		}
	})
}

func TestWiringControlNotSent(t *testing.T) {
	e := baseEvidence(wiringDiagnosisModeIdentity)
	e.Control = &wiringControl{Result: "not-sent"}
	d, err := classifyWiringDiagnosis(e)
	if err != nil || d.Code != "control-not-sent" || d.Step != "control" || d.Severity != "error" ||
		!reflect.DeepEqual(d.Actions, []string{"check-board-status", "check-task-receipt"}) ||
		d.Checks[0].Status != "ok" || d.Checks[1].Status != "fail" || d.Checks[1].Code != d.Code || !d.valid() {
		t.Fatalf("wrong refusal: %+v %v", d, err)
	}
	for _, check := range d.Checks[2:] {
		if check.Status != "skip" {
			t.Fatalf("unexpected evidence after refusal: %+v", check)
		}
	}
	d.Code = "unregistered-control-code"
	if _, ok := decodeWiringDiagnosis(mustJSON(t, d)); ok {
		t.Fatal("accepted an unregistered diagnosis")
	}
	for _, result := range []string{"written", "not-acknowledged", "unknown", "not-sent"} {
		e.Control = &wiringControl{Result: result, SerialWritten: result == "not-sent"}
		got, err := classifyWiringDiagnosis(e)
		if err != nil || got.Code != "controller-not-acknowledged" {
			t.Fatalf("lost dispatch evidence for %s: %+v %v", result, got, err)
		}
	}
}
