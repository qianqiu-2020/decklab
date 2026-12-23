package stationapi

import (
	"context"
	"errors"
	"strings"
)

// ControlSerialSlot addresses the controller itself, without an implicit
// board lookup, UART association, discovery, or change of wiring.
func (s *Session) ControlSerialSlot(ctx context.Context, args Object) (Object, error) {
	if s.actor != "web" || s.caller == "" {
		return nil, errOwner
	}
	id := str(args, "request_id")
	if !requestID.MatchString(id) {
		return nil, errors.New(invalidRequest)
	}
	body := pick(args, "request_id", "controller_key", "controller_connection_id", "slot", "revision", "command", "expected_serial", "port_connections")
	slot, err := integer(body, "slot", -1, 0, 3)
	command, conn := str(body, "command"), str(body, "controller_connection_id")
	expected, ok := body["expected_serial"].(string)
	port := strings.HasPrefix(expected, "@port:")
	pins := obj(body, "port_connections")
	if err != nil || slot < 0 || !ok || len(body) != len(args) || str(body, "controller_key") == "" ||
		port != has(body, "port_connections") || port && (len(pins) != 1 || str(pins, expected) == "") ||
		conn == "" || str(body, "revision") == "" || command != "reset" && command != "enter-download" {
		return nil, errors.New("Select reset or enter-download and confirm the current serial controller, physical slot and assignment from list_control_slots")
	}
	body["action"] = "control-serial-slot"
	return s.submitSlot(ctx, "/api/control-slots", body, func(reply Object) (Object, error) {
		r, e := readReceipt(reply, id)
		targets := list(r.task, "targets")
		if e != nil || !receiptID.MatchString(r.id) || r.task["actor"] != s.actor || r.task["client_id"] != s.caller ||
			r.task["kind"] != "hardware-"+command || len(targets) != 1 {
			return nil, errReceipt
		}
		target, valid := targets[0].(Object)
		serial := expected
		if port {
			serial = ""
		}
		if !valid || str(target, "serial") != serial || expected == "" && target["connection_id"] != conn ||
			port && target["connection_id"] != pins[expected] ||
			serial != "" && !oneBoard(r.task, serial) || serial == "" && len(list(r.task, "board_targets")) != 0 {
			return nil, errReceipt
		}
		result := obj(r.task, "result")
		control := obj(result, "control")
		if control != nil && (control["slot"] != body["slot"] || control["provider"] != "esphome-board" ||
			control["observation"] != "not-checked" || !optional(control, "transport", "serial")) {
			return nil, errReceipt
		}
		if r.state == "completed" && (r.outcome != "acknowledged" || result["action"] != command ||
			control["transport"] != "serial" || control["acknowledged"] != true || result["control_result"] != "acknowledged") {
			return nil, errReceipt
		}
		return reply, nil
	})
}
