package stationtask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

// Wiring diagnosis for slot identification.
//
// The collector gathers normalised evidence while it identifies a board at a
// control slot: whether the controller was present and acknowledged, which
// serial ports printed boot output, which new USB targets appeared, whether
// the loader came up, where the link echo returned and what the EEPROM said.
// classifyWiringDiagnosis turns that evidence into one stable code. It never
// reads the database and never parses executor error text; the collector maps
// those to the enumerated states below before it sends the evidence.

const (
	wiringDiagnosisVersion      = 1
	maxWiringEvidenceBytes      = 16 << 10
	maxWiringDiagnosisBytes     = 4096
	maxWiringRequestBytes       = 16 << 10
	maxWiringBootOutputs        = 8
	maxWiringNewUSB             = 4
	maxWiringEchoConsoles       = 8
	maxWiringCapabilities       = 16
	maxWiringActions            = 6
	maxWiringPathBytes          = 4096
	maxWiringReasonBytes        = 512
	maxWiringSerialBytes        = 100
	maxWiringIdentifierBytes    = 256
	maxWiringBootElapsedMillis  = 10 * 60 * 1000
	wiringDiagnosisStepCount    = 8
	wiringDiagnosisModeIdentity = "identity"
	wiringDiagnosisModePairOnly = "pair-only"
	// verify resets an already bound slot. The bound board's own UART is
	// expected to answer, and the identity is never bound again.
	wiringDiagnosisModeVerify = "verify"
)

func validWiringMode(mode string) bool {
	return wiringEnum(mode, wiringDiagnosisModeIdentity, wiringDiagnosisModePairOnly, wiringDiagnosisModeVerify)
}

// The fixed classification order. The first failing step decides the code.
var wiringDiagnosisSteps = [wiringDiagnosisStepCount]string{
	"controller", "control", "boot-output", "usb", "loader", "echo", "identity", "binding",
}

// Stable diagnosis codes. Clients rely on these; only add new ones.
var wiringDiagnosisCodes = map[string]string{
	"ok": "ok", "ready": "ok", "ready-pair-only": "ok",
	"pair-only-pending-serial": "warning", "boot-output-unmarked": "warning", "echo-from-other-uart": "warning",
	"control-not-sent": "error", "controller-offline": "error", "controller-not-acknowledged": "error", "no-boot-output": "error",
	"no-new-usb": "error", "ambiguous-new-usb": "error", "loader-unavailable": "error",
	"loader-prepare-failed": "error", "uart-not-wired": "error", "uart-not-collected": "error",
	"uart-ambiguous": "error", "serial-mismatch": "error", "eeprom-empty": "error",
	"eeprom-placeholder": "error", "eeprom-i2c-failure": "error", "eeprom-conflict": "error",
	"executor-unavailable": "error", "uart-already-identified": "error", "cancelled": "error", "unknown": "error",
}

// Codes a passing or warning step may report in its check row.
var wiringCheckCodes = map[string]bool{
	"": true, "controller-online": true, "controller-acknowledged": true, "boot-output-observed": true,
	"usb-enumerated": true, "loader-ready": true, "uart-echo-matched": true, "identity-confirmed": true,
	"identity-pending": true, "binding-requested": true, "binding-done": true, "binding-not-requested": true,
	"loader-not-required": true,
}

var wiringDiagnosisActions = map[string][]string{
	"control-not-sent":            {"check-board-status", "check-task-receipt"},
	"controller-offline":          {"check-controller-usb"},
	"controller-not-acknowledged": {"check-controller-usb", "retry"},
	"no-boot-output":              {"check-reset-wire", "check-uart-cable"},
	"no-new-usb":                  {"check-usb-cable", "check-reset-wire"},
	"ambiguous-new-usb":           {"identify-one-board"},
	"loader-unavailable":          {"check-executor", "check-usb-cable"},
	"loader-prepare-failed":       {"check-executor", "check-usb-cable"},
	"uart-not-wired":              {"check-uart-cable", "check-uart-tx-rx"},
	"uart-not-collected":          {"start-uart-collection"},
	"uart-ambiguous":              {"check-uart-cable"},
	"echo-from-other-uart":        {"select-echoing-uart"},
	"serial-mismatch":             {"check-uart-cable", "check-board-identity"},
	"eeprom-empty":                {"initialise-eeprom"},
	"eeprom-placeholder":          {"initialise-eeprom"},
	"eeprom-i2c-failure":          {"check-eeprom-bus"},
	"eeprom-conflict":             {"resolve-serial-conflict"},
	"executor-unavailable":        {"install-executor"},
	"uart-already-identified":     {"select-pending-uart"},
	"unknown":                     {"check-task-receipt"},
}

var errWiringEvidence = errors.New("invalid wiring evidence")
var errWiringDiagnosis = errors.New("invalid wiring diagnosis")

type wiringController struct {
	Provider     string `json:"provider"`
	Key          string `json:"key"`
	ConnectionID string `json:"connection_id"`
	Identity     string `json:"identity"`
	Present      bool   `json:"present"`
	Transport    string `json:"transport"`
}

type wiringExecutor struct {
	Available      bool     `json:"available"`
	EEPROMIdentity bool     `json:"eeprom_identity"`
	Capabilities   []string `json:"capabilities"`
}

type wiringPort struct {
	ConnectionID string `json:"connection_id"`
	Dev          string `json:"dev"`
	ByPath       string `json:"by_path"`
	Serial       string `json:"serial"`
}

type wiringUART struct {
	wiringPort
	Collecting bool `json:"collecting"`
}

type wiringControl struct {
	Result        string `json:"result"`
	SerialWritten bool   `json:"serial_written"`
}

type wiringBootOutput struct {
	wiringPort
	Marker    string `json:"marker"`
	ElapsedMS int64  `json:"elapsed_ms"`
}

type wiringNewUSB struct {
	TargetID          string `json:"target_id"`
	TargetGeneration  string `json:"target_generation"`
	Endpoint          string `json:"endpoint"`
	Mode              string `json:"mode"`
	Serial            string `json:"serial"`
	AppearedBeforeAck bool   `json:"appeared_before_ack"`
	Rejected          string `json:"rejected"`
}

type wiringLoader struct {
	Prepared bool   `json:"prepared"`
	Mode     string `json:"mode"`
	Reason   string `json:"reason"`
}

type wiringEcho struct {
	Sent     bool         `json:"sent"`
	Status   string       `json:"status"`
	Consoles []wiringPort `json:"consoles"`
}

type wiringIdentity struct {
	Status string `json:"status"`
	Serial string `json:"serial"`
	Source string `json:"source"`
	Reason string `json:"reason"`
}

type wiringBinding struct {
	Status string `json:"status"`
}

type wiringDiagnosisEvidence struct {
	Version    int                `json:"version"`
	Mode       string             `json:"mode"`
	Controller *wiringController  `json:"controller"`
	Executor   *wiringExecutor    `json:"executor"`
	UART       *wiringUART        `json:"uart"`
	Control    *wiringControl     `json:"control"`
	BootOutput []wiringBootOutput `json:"boot_output"`
	NewUSB     []wiringNewUSB     `json:"new_usb"`
	Loader     *wiringLoader      `json:"loader"`
	Echo       *wiringEcho        `json:"echo"`
	Identity   *wiringIdentity    `json:"identity"`
	Binding    *wiringBinding     `json:"binding"`
	Error      string             `json:"error"`
	// AnyUART: no UART was preselected. The UART that uniquely echoes the
	// link nonce is the target; zero or several echoes fail.
	AnyUART bool `json:"any_uart,omitempty"`
}

type wiringDiagnosisCheck struct {
	Step   string `json:"step"`
	Status string `json:"status"`
	Code   string `json:"code"`
}

type wiringRotation struct {
	FromSerial string `json:"from_serial"`
}

type wiringDiagnosis struct {
	Version          int                    `json:"version"`
	Code             string                 `json:"code"`
	Severity         string                 `json:"severity"`
	Step             string                 `json:"step"`
	Mode             string                 `json:"mode"`
	IdentityStatus   string                 `json:"identity_status"`
	Serial           string                 `json:"serial"`
	UARTPort         string                 `json:"uart_port"`
	USBPath          string                 `json:"usb_path"`
	TargetID         string                 `json:"target_id"`
	TargetGeneration string                 `json:"target_generation"`
	Checks           []wiringDiagnosisCheck `json:"checks"`
	Actions          []string               `json:"actions"`
	Rotation         *wiringRotation        `json:"rotation"`
}

func wiringText(value string, limit int) bool {
	return len(value) <= limit && utf8.ValidString(value) && !strings.ContainsFunc(value, unicode.IsControl)
}

func wiringEnum(value string, allowed ...string) bool {
	return slices.Contains(allowed, value)
}

func (p wiringPort) valid() bool {
	return wiringText(p.ConnectionID, maxWiringIdentifierBytes) && wiringText(p.Dev, maxWiringPathBytes) &&
		wiringText(p.ByPath, maxWiringPathBytes) && wiringText(p.Serial, maxWiringSerialBytes)
}

func (e wiringDiagnosisEvidence) valid() bool {
	if e.Version != wiringDiagnosisVersion || !validWiringMode(e.Mode) ||
		e.Mode == wiringDiagnosisModeVerify && !e.AnyUART || e.AnyUART && e.UART != nil ||
		!wiringText(e.Error, maxWiringReasonBytes) || len(e.BootOutput) > maxWiringBootOutputs ||
		len(e.NewUSB) > maxWiringNewUSB {
		return false
	}
	if c := e.Controller; c != nil && (!wiringText(c.Provider, maxWiringIdentifierBytes) ||
		!wiringText(c.Key, maxWiringIdentifierBytes) || !wiringText(c.ConnectionID, maxWiringIdentifierBytes) ||
		!wiringText(c.Identity, maxWiringIdentifierBytes) || !wiringEnum(c.Transport, "", "serial", "home-assistant")) {
		return false
	}
	if x := e.Executor; x != nil {
		if len(x.Capabilities) > maxWiringCapabilities {
			return false
		}
		for _, capability := range x.Capabilities {
			if capability == "" || !wiringText(capability, 64) {
				return false
			}
		}
	}
	if e.UART != nil && !e.UART.wiringPort.valid() {
		return false
	}
	if c := e.Control; c != nil && !wiringEnum(c.Result, "acknowledged", "written", "not-acknowledged", "not-sent", "unknown") {
		return false
	}
	for _, out := range e.BootOutput {
		if !out.wiringPort.valid() || !wiringEnum(out.Marker, "", "bootrom", "spl", "uboot-download", "linux") ||
			out.ElapsedMS < 0 || out.ElapsedMS > maxWiringBootElapsedMillis {
			return false
		}
	}
	for _, usb := range e.NewUSB {
		if !wiringText(usb.TargetID, maxWiringIdentifierBytes) || !wiringText(usb.TargetGeneration, maxWiringIdentifierBytes) ||
			!wiringText(usb.Endpoint, maxWiringPathBytes) || !wiringEnum(usb.Mode, "", "bootrom", "loader", "unknown") ||
			!wiringText(usb.Serial, maxWiringSerialBytes) || !wiringText(usb.Rejected, maxWiringReasonBytes) {
			return false
		}
	}
	if l := e.Loader; l != nil && (!wiringEnum(l.Mode, "", "bootrom", "loader", "unknown") ||
		!wiringEnum(l.Reason, "", "prepare-failed", "unavailable") || l.Prepared && l.Reason != "") {
		return false
	}
	if echo := e.Echo; echo != nil {
		if !wiringEnum(echo.Status, "unique", "other", "ambiguous", "none", "not-sent") ||
			len(echo.Consoles) > maxWiringEchoConsoles || echo.Status == "not-sent" && echo.Sent {
			return false
		}
		for _, console := range echo.Consoles {
			if !console.valid() {
				return false
			}
		}
	}
	if id := e.Identity; id != nil && (!wiringEnum(id.Status, "confirmed", "pending", "empty", "placeholder",
		"unreadable", "conflict", "mismatch", "not-read") || !wiringText(id.Serial, maxWiringSerialBytes) ||
		!wiringEnum(id.Source, "", "eeprom") || !wiringText(id.Reason, maxWiringReasonBytes)) {
		return false
	}
	if b := e.Binding; b != nil && !wiringEnum(b.Status, "not-requested", "requested", "bound", "failed") {
		return false
	}
	return true
}

// decodeWiringEvidence accepts one bounded evidence document with canonical,
// non-duplicate and known fields only.
func decodeWiringEvidence(raw []byte) (wiringDiagnosisEvidence, error) {
	var evidence wiringDiagnosisEvidence
	if len(raw) == 0 || len(raw) > maxWiringEvidenceBytes || !utf8.Valid(raw) {
		return evidence, errWiringEvidence
	}
	if _, err := strictjson.Decode(raw); err != nil {
		return evidence, errWiringEvidence
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&evidence) != nil || decoder.More() || !evidence.valid() {
		return evidence, errWiringEvidence
	}
	return evidence, nil
}

type wiringStep struct {
	status, code, failure string
}

func wiringOK(code string) wiringStep   { return wiringStep{status: "ok", code: code} }
func wiringWarn(code string) wiringStep { return wiringStep{status: "warn", code: code} }
func wiringFail(code string) wiringStep { return wiringStep{status: "fail", code: code, failure: code} }
func wiringPending() wiringStep         { return wiringStep{status: "pending"} }
func (s wiringStep) decided() bool      { return s.status == "ok" || s.status == "warn" }

func (e wiringDiagnosisEvidence) acceptedUSB() []wiringNewUSB {
	var accepted []wiringNewUSB
	for _, usb := range e.NewUSB {
		if usb.Rejected == "" {
			accepted = append(accepted, usb)
		}
	}
	return accepted
}

func (e wiringDiagnosisEvidence) controllerStep() wiringStep {
	switch {
	case e.Controller == nil || !e.Controller.Present:
		return wiringFail("controller-offline")
	case e.Executor == nil || !e.Executor.Available ||
		e.Mode != wiringDiagnosisModePairOnly && !e.Executor.EEPROMIdentity:
		return wiringFail("executor-unavailable")
	case e.AnyUART:
		// No UART was preselected; the echo step decides which one answered.
	case e.UART != nil && e.UART.Serial != "":
		return wiringFail("uart-already-identified")
	case e.UART == nil || !e.UART.Collecting:
		return wiringFail("uart-not-collected")
	}
	return wiringOK("controller-online")
}

func (e wiringDiagnosisEvidence) controlStep() wiringStep {
	if e.Control == nil {
		return wiringPending()
	}
	if e.Control.Result == "not-sent" && !e.Control.SerialWritten {
		return wiringFail("control-not-sent")
	}
	if e.Control.Result != "acknowledged" {
		return wiringFail("controller-not-acknowledged")
	}
	return wiringOK("controller-acknowledged")
}

// A silent BootROM is normal, so missing boot output only fails when no new
// USB device proves the reset either.
func (e wiringDiagnosisEvidence) bootOutputStep() wiringStep {
	if e.BootOutput == nil {
		return wiringPending()
	}
	for _, out := range e.BootOutput {
		if out.Marker != "" {
			return wiringOK("boot-output-observed")
		}
	}
	if len(e.BootOutput) > 0 {
		return wiringWarn("boot-output-unmarked")
	}
	if e.NewUSB == nil {
		return wiringPending()
	}
	if len(e.acceptedUSB()) > 0 {
		return wiringWarn("no-boot-output")
	}
	return wiringFail("no-boot-output")
}

func (e wiringDiagnosisEvidence) usbStep() wiringStep {
	if e.NewUSB == nil {
		return wiringPending()
	}
	switch accepted := e.acceptedUSB(); len(accepted) {
	case 0:
		return wiringFail("no-new-usb")
	case 1:
		return wiringOK("usb-enumerated")
	default:
		return wiringFail("ambiguous-new-usb")
	}
}

func (e wiringDiagnosisEvidence) loaderStep() wiringStep {
	if e.Mode == wiringDiagnosisModePairOnly {
		// Pair-only identification never loads a RAM loader: the download
		// protocol echoes the nonce directly and no EEPROM is read.
		return wiringOK("loader-not-required")
	}
	switch {
	case e.Loader == nil:
		return wiringPending()
	case e.Loader.Prepared:
		return wiringOK("loader-ready")
	case e.Loader.Reason == "prepare-failed":
		return wiringFail("loader-prepare-failed")
	}
	return wiringFail("loader-unavailable")
}

func (e wiringDiagnosisEvidence) echoStep() wiringStep {
	if e.Echo == nil {
		return wiringPending()
	}
	switch e.Echo.Status {
	case "unique":
		return wiringOK("uart-echo-matched")
	case "other":
		return wiringFail("echo-from-other-uart")
	case "ambiguous":
		return wiringFail("uart-ambiguous")
	case "not-sent":
		return wiringFail("loader-unavailable")
	}
	if e.Mode == wiringDiagnosisModeVerify {
		// A verification may pass without any echo when the USB side reads
		// the bound board's own serial; the identity step decides.
		return wiringWarn("uart-not-wired")
	}
	if !e.AnyUART && (e.UART == nil || !e.UART.Collecting) {
		return wiringFail("uart-not-collected")
	}
	return wiringFail("uart-not-wired")
}

func (e wiringDiagnosisEvidence) identityStep() wiringStep {
	if e.Identity == nil {
		return wiringPending()
	}
	switch e.Identity.Status {
	case "confirmed":
		return wiringOK("identity-confirmed")
	case "pending":
		if e.Mode == wiringDiagnosisModePairOnly {
			return wiringWarn("identity-pending")
		}
		return wiringPending()
	case "empty":
		return wiringFail("eeprom-empty")
	case "placeholder":
		return wiringFail("eeprom-placeholder")
	case "unreadable":
		return wiringFail("eeprom-i2c-failure")
	case "conflict":
		return wiringFail("eeprom-conflict")
	case "mismatch":
		return wiringFail("serial-mismatch")
	}
	return wiringPending()
}

func (e wiringDiagnosisEvidence) bindingStep() wiringStep {
	if e.Binding == nil {
		return wiringPending()
	}
	switch e.Binding.Status {
	case "bound":
		return wiringOK("binding-done")
	case "requested":
		return wiringOK("binding-requested")
	case "not-requested":
		return wiringOK("binding-not-requested")
	}
	return wiringFail("unknown")
}

// classifyWiringDiagnosis is pure: the same evidence always yields the same
// diagnosis. Steps after the first failure are "skip"; steps without evidence
// yet are "pending".
func classifyWiringDiagnosis(e wiringDiagnosisEvidence) (wiringDiagnosis, error) {
	if !e.valid() {
		return wiringDiagnosis{}, errWiringEvidence
	}
	results := [wiringDiagnosisStepCount]wiringStep{
		e.controllerStep(), e.controlStep(), e.bootOutputStep(), e.usbStep(),
		e.loaderStep(), e.echoStep(), e.identityStep(), e.bindingStep(),
	}
	d := wiringDiagnosis{Version: wiringDiagnosisVersion, Mode: e.Mode, Checks: make([]wiringDiagnosisCheck, 0, wiringDiagnosisStepCount),
		Actions: []string{}, IdentityStatus: "not-read"}
	failed, complete, passed := -1, true, 0
	for index, step := range results {
		check := wiringDiagnosisCheck{Step: wiringDiagnosisSteps[index], Status: step.status, Code: step.code}
		if failed >= 0 {
			check.Status, check.Code = "skip", ""
		} else if step.status == "fail" {
			failed = index
		} else if !step.decided() {
			complete = false
		} else if step.status == "ok" {
			passed++
		}
		d.Checks = append(d.Checks, check)
	}
	switch {
	case failed >= 0:
		d.Code, d.Step = results[failed].failure, wiringDiagnosisSteps[failed]
	case complete && e.Mode == wiringDiagnosisModePairOnly:
		d.Code = "pair-only-pending-serial"
	case complete:
		d.Code = "ok"
	case e.Control == nil && e.Error == "":
		d.Code = "ready"
		if e.Mode == wiringDiagnosisModePairOnly {
			d.Code = "ready-pair-only"
		}
	case e.Error == "cancelled":
		d.Code = "cancelled"
	case e.Error == "" && e.Mode == wiringDiagnosisModeIdentity && e.AnyUART &&
		e.Binding == nil && passed == wiringDiagnosisStepCount-1 &&
		e.Identity != nil && e.Identity.Serial != "" && e.Echo != nil && e.Echo.Sent && len(e.Echo.Consoles) == 1:
		// Batch pass one stops here by design. Keep binding pending until
		// pass two supplies its own evidence. Ready does not imply a save.
		d.Code = "ready"
	default:
		// An unfinished chain reports its first warning, such as boot output
		// without a known banner, before falling back to "unknown".
		d.Code = "unknown"
		for _, step := range results {
			if step.status == "warn" && wiringDiagnosisCodes[step.code] == "warning" {
				d.Code = step.code
				break
			}
		}
	}
	d.Severity = wiringDiagnosisCodes[d.Code]
	d.Actions = append(d.Actions, wiringDiagnosisActions[d.Code]...)
	if e.UART != nil {
		d.UARTPort = e.UART.Dev
	}
	if d.UARTPort == "" && e.Echo != nil && e.Echo.Sent && e.Echo.Status == "unique" && len(e.Echo.Consoles) == 1 {
		d.UARTPort = e.Echo.Consoles[0].Dev
	}
	if accepted := e.acceptedUSB(); len(accepted) == 1 {
		d.USBPath, d.TargetID, d.TargetGeneration = accepted[0].Endpoint, accepted[0].TargetID, accepted[0].TargetGeneration
	}
	if e.Identity != nil {
		d.IdentityStatus = e.Identity.Status
		if e.Identity.Status == "confirmed" {
			d.Serial = e.Identity.Serial
		}
	}
	if d.Code == "echo-from-other-uart" && len(e.Echo.Consoles) == 1 && e.Echo.Consoles[0].Serial != "" {
		d.Rotation = &wiringRotation{FromSerial: e.Echo.Consoles[0].Serial}
	}
	if !d.valid() {
		return wiringDiagnosis{}, errWiringDiagnosis
	}
	return d, nil
}

func (d wiringDiagnosis) valid() bool {
	severity, known := wiringDiagnosisCodes[d.Code]
	if d.Version != wiringDiagnosisVersion || !known || d.Severity != severity ||
		!validWiringMode(d.Mode) ||
		d.Step != "" && !slices.Contains(wiringDiagnosisSteps[:], d.Step) ||
		!wiringEnum(d.IdentityStatus, "confirmed", "pending", "empty", "placeholder", "unreadable", "conflict",
			"mismatch", "not-read") ||
		!wiringText(d.Serial, maxWiringSerialBytes) || !wiringText(d.UARTPort, maxWiringPathBytes) ||
		!wiringText(d.USBPath, maxWiringPathBytes) || !wiringText(d.TargetID, maxWiringIdentifierBytes) ||
		!wiringText(d.TargetGeneration, maxWiringIdentifierBytes) ||
		len(d.Checks) != wiringDiagnosisStepCount || d.Actions == nil || len(d.Actions) > maxWiringActions ||
		d.Rotation != nil && (d.Rotation.FromSerial == "" || !wiringText(d.Rotation.FromSerial, maxWiringSerialBytes)) {
		return false
	}
	for index, check := range d.Checks {
		// The journal fences dispatch by the top-level code. A check
		// cannot assert a refusal independently of that decision.
		if (check.Code == "control-not-sent") != (d.Code == "control-not-sent" && check.Step == "control") ||
			check.Code == "control-not-sent" && (d.Step != "control" || check.Status != "fail") {
			return false
		}
		if check.Step != wiringDiagnosisSteps[index] || !wiringEnum(check.Status, "ok", "warn", "fail", "skip", "pending") ||
			!wiringCheckCodes[check.Code] && wiringDiagnosisCodes[check.Code] == "" ||
			check.Status == "fail" && check.Code == "" || (check.Status == "skip" || check.Status == "pending") && check.Code != "" {
			return false
		}
	}
	for _, action := range d.Actions {
		if action == "" || !wiringText(action, 64) {
			return false
		}
	}
	encoded, err := json.Marshal(d)
	return err == nil && len(encoded) <= maxWiringDiagnosisBytes
}

// decodeWiringDiagnosis reads a diagnosis that a collector stored in a task
// result. It applies the same limits as classification.
func decodeWiringDiagnosis(raw json.RawMessage) (*wiringDiagnosis, bool) {
	if len(raw) == 0 || len(raw) > maxWiringDiagnosisBytes {
		return nil, false
	}
	if _, err := strictjson.Decode(raw); err != nil {
		return nil, false
	}
	var d wiringDiagnosis
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&d) != nil || decoder.More() || !d.valid() {
		return nil, false
	}
	return &d, true
}

type wiringDiagnosisRequest struct {
	Action   string          `json:"action"`
	Evidence json.RawMessage `json:"evidence"`
}

// diagnoseWiringRequest serves the private "wiring-diagnosis" operation. It is
// read-only and does not touch the registry database.
func diagnoseWiringRequest(_ context.Context, req wiringDiagnosisRequest) (wiringDiagnosis, error) {
	invalid := &QueueFailure{400, "invalid wiring evidence"}
	if req.Action != "classify" {
		return wiringDiagnosis{}, invalid
	}
	evidence, err := decodeWiringEvidence(req.Evidence)
	if err != nil {
		return wiringDiagnosis{}, invalid
	}
	diagnosis, err := classifyWiringDiagnosis(evidence)
	if err != nil {
		return wiringDiagnosis{}, &QueueFailure{413, "wiring diagnosis too large"}
	}
	return diagnosis, nil
}
