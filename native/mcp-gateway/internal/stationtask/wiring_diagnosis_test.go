//go:build decklab_registry_slice

package stationtask

import (
	"encoding/json"
	"strings"
	"testing"
)

// evidenceFor builds minimal valid evidence with controller, executor, and UART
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
