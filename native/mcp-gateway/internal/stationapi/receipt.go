package stationapi

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
)

var (
	requestID   = regexp.MustCompile(`^[A-Za-z0-9_-]{8,100}$`)
	receiptID   = regexp.MustCompile(`^[0-9a-f]{24}$`)
	slotKey     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,100}/[0-4]$`)
	errReceipt  = errors.New("Invalid task receipt or request identity")
	errDownload = errors.New("Download receipt does not match the original operation")
	errOwner    = errors.New("forbidden: Owner tools require the configured owner Bearer over HTTPS")
)

type receipt struct {
	task               Object
	id, state, outcome string
}

func readReceipt(reply Object, request string) (receipt, error) {
	task := obj(reply, "task")
	r := receipt{task, str(task, "id"), str(task, "state"), str(task, "outcome")}
	if r.id == "" || task["request_id"] != request {
		return receipt{}, errReceipt
	}
	if _, ok := task["cancel_requested"].(bool); !ok && has(task, "cancel_requested") {
		return receipt{}, errReceipt
	}
	switch r.state {
	case "queued", "running", "completed", "failed", "cancelled", "interrupted":
	default:
		return receipt{}, errReceipt
	}
	switch r.outcome {
	case "not-issued", "issued", "acknowledged", "observed", "verified":
	default:
		r.outcome = "unknown"
	}
	return r, nil
}

func (r receipt) active() bool                   { return r.state == "queued" || r.state == "running" }
func optional(m Object, k string, want any) bool { return !has(m, k) || m[k] == want }
func oneBoard(task Object, serial string) bool {
	targets := list(task, "board_targets")
	return len(targets) == 1 && targets[0] == serial
}

func absent(v any) bool {
	switch value := v.(type) {
	case nil:
		return true
	case string:
		return value == ""
	case bool:
		return !value
	case Object:
		return len(value) == 0
	case []any:
		return len(value) == 0
	}
	return false
}

type downloadCheck struct {
	request, serial, caller, actor string
	binding                        *binding
}

// Match the immutable admission independently of any request alias returned
// by the lookup. The only permitted move is from the virtual slot to its UART.
func (c downloadCheck) match(reply Object, previous string) (receipt, error) {
	r, err := readReceipt(reply, c.request)
	if err != nil {
		return receipt{}, err
	}
	task := r.task
	flash, targets, data := obj(task, "flash"), list(task, "targets"), obj(task, "result")
	if !receiptID.MatchString(r.id) || previous != "" && r.id != previous ||
		task["actor"] != c.actor || task["client_id"] != c.caller || task["kind"] != "hardware-enter-download" ||
		task["result"] != nil && data == nil || flash["request_id"] != c.request || flash["attempt_id"] != c.request ||
		len(targets) != 1 || has(task, "board_targets") && !oneBoard(task, c.serial) ||
		!optional(data, "serial", c.serial) || !optional(data, "action", "enter-download") ||
		!absent(flash["identify_batch"]) {
		return receipt{}, errDownload
	}
	target, ok := targets[0].(Object)
	if !ok || !optional(target, "resolved_serial", c.serial) {
		return receipt{}, errDownload
	}
	if c.binding != nil {
		if !c.slotMatches(target, flash, data) {
			return receipt{}, errDownload
		}
	} else {
		d := obj(flash, "control_download")
		if target["serial"] != c.serial || target["connection_id"] != "" || !oneBoard(task, c.serial) ||
			flash["usb_only"] != true || flash["resolve_flash_target"] != true || !absent(flash["slot_control"]) ||
			!optional(data, "usb_only", true) || has(flash, "control_download") && d == nil ||
			len(d) > 0 && (d["usb_only"] != true || str(d, "known_port") != str(data, "known_port") ||
				d["known_port"] != nil && str(d, "known_port") == "") {
			return receipt{}, errDownload
		}
	}
	return r, nil
}

func (c downloadCheck) slotMatches(target, flash, data Object) bool {
	b := c.binding
	slot, evidence := obj(flash, "slot_control"), obj(flash, "slot_evidence")
	link := str(target, "connection_id")
	number := json.Number(strconv.Itoa(b.number))
	if slot["slot_digest"] != b.digest || slot["prior_serial"] != b.serial || slot["controller"] != b.controller ||
		slot["slot_number"] != number || slot["verify"] != true || slot["any_uart"] != true ||
		!absent(slot["provider"]) || !absent(flash["usb_only"]) || !absent(flash["resolve_flash_target"]) ||
		!absent(flash["control_download"]) || target["serial"] != "" || !receiptID.MatchString(link) ||
		has(flash, "slot_evidence") && evidence == nil || !optional(evidence, "uart_connection_id", link) ||
		has(evidence, "uart_connection_id") && target["resolved_serial"] != c.serial {
		return false
	}
	if data["diagnosis"] != nil {
		diag := obj(data, "diagnosis")
		if diag["mode"] != "verify" || diag["serial"] != nil && diag["serial"] != "" && diag["serial"] != c.serial {
			return false
		}
	}
	if data["control"] != nil {
		control := obj(data, "control")
		if control["provider"] != "home-assistant" || control["controller"] != b.controller || control["slot"] != number {
			return false
		}
	}
	return true
}

// A completed operation alone cannot authorize a target. Cross-check the
// generation published by the registry and the original observation.
func (c downloadCheck) publication(task Object) Object {
	data, flash := obj(task, "result"), obj(task, "flash")
	target := obj(data, "flash_target")
	id, gen := str(target, "target_id"), str(target, "target_generation")
	refs := list(task, "flash_targets")
	if target["serial"] != c.serial || !oneBoard(task, c.serial) || !receiptID.MatchString(id) || !receiptID.MatchString(gen) ||
		len(refs) != 1 || data["control_result"] != "acknowledged" {
		return nil
	}
	ref, _ := refs[0].(Object)
	if len(ref) != 2 || ref["target_id"] != id || ref["generation"] != gen {
		return nil
	}
	var candidate Object
	var port string
	if c.binding != nil {
		evidence := obj(flash, "slot_evidence")
		candidate = obj(evidence, "usb")
		port = str(data, "flash_usb")
		method := "usb-serial"
		if str(evidence, "uart_connection_id") != "" {
			method = "uart-echo"
		}
		if data["uart_connection_id"] != evidence["uart_connection_id"] || data["serial"] != c.serial ||
			data["verified_by"] != method || len(obj(data, "control")) == 0 || str(evidence, "reader") == "" ||
			data["identity_task_id"] != str(evidence, "reader") {
			return nil
		}
	} else {
		d := obj(flash, "control_download")
		candidate = obj(d, "candidate")
		port = str(data, "known_port")
		proof := obj(data, "serial_evidence")
		if data["usb_only"] != true || d["published"] != true || data["serial_evidence"] != nil && (proof["serial"] != c.serial || proof["verified"] != true || proof["source"] != "eeprom" ||
			proof["target_generation"] != gen) {
			return nil
		}
	}
	if port == "" || candidate["endpoint"] != port || candidate["target_id"] != id || candidate["target_generation"] != gen {
		return nil
	}
	return Object{"target_id": id, "target_generation": gen, "serial": c.serial}
}
