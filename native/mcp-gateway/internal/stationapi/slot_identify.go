package stationapi

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
)

var batchController = regexp.MustCompile(`^[A-Za-z0-9_-]{1,100}$`)

// A new discovery is a new request input. Look for the original task before
// discovering again, and never issue a second reset to recover a missing reply.
func (s *Session) IdentifySlots(ctx context.Context, args Object, batch bool) (Object, error) {
	if s.actor != "web" {
		return nil, errOwner
	}
	id := str(args, "request_id")
	if !requestID.MatchString(id) {
		return nil, errors.New(invalidRequest)
	}
	connection := str(args, "connection_id")
	verify := func(reply Object) (Object, error) {
		r, err := readReceipt(reply, id)
		targets := list(r.task, "targets")
		if err != nil || r.task["kind"] != "hardware-enter-download" || len(targets) != 1 {
			return nil, errReceipt
		}
		target, _ := targets[0].(Object)
		expected := connection
		if batch {
			expected = r.id
		}
		if str(target, "connection_id") != expected || expected == "" {
			return nil, errReceipt
		}
		if batch {
			rows := []Object{}
			for _, raw := range list(obj(r.task, "result"), "slots") {
				row, ok := raw.(Object)
				if !ok {
					continue
				}
				out := Object{}
				for _, k := range []string{"slot", "status", "code", "message", "serial", "port_alias", "port", "usb", "slot_binding", "diagnosis", "blocking_task_id", "restore"} {
					if v, ok := row[k]; ok {
						out[k] = v
					}
				}
				rows = append(rows, out)
			}
			reply["slots"] = rows
		}
		return reply, nil
	}
	lookup := func() (Object, *Failure) { return s.read(ctx, "/api/task", taskQuery("", id, s.actor, "")) }
	path := "/api/control-slots"
	body := Object{"request_id": id}
	if batch {
		path = "/api/identify-batch"
		controller := str(args, "controller")
		slots := list(args, "slots")
		if !batchController.MatchString(controller) || len(slots) < 1 || len(slots) > 4 {
			return nil, errors.New("Select a saved controller and 1 to 4 distinct slots from 0 to 3")
		}
		keys := make([]string, 0, len(slots))
		for _, slot := range slots {
			n, e := integer(Object{"slot": slot}, "slot", -1, 0, 3)
			key := controller + "/" + strconv.Itoa(n)
			if e != nil || slices.Contains(keys, key) {
				return nil, errors.New("Select distinct slot numbers from 0 to 3")
			}
			keys = append(keys, key)
		}
		slices.Sort(keys)
		for k, def := range map[string]bool{"allow_agent": true, "restore_os": false} {
			if v, ok := args[k]; ok {
				b, valid := v.(bool)
				if !valid {
					return nil, fmt.Errorf("%s must be a boolean", k)
				}
				def = b
			}
			body[k] = def
		}
		if prior, f := lookup(); f == nil {
			return verify(prior)
		} else if f.Status != 404 {
			return nil, f
		}
		listed, e := s.ListWiring(ctx, "")
		if e != nil {
			return nil, e
		}
		var rows []Object
		for _, v := range list(listed, "controllers") {
			if row, _ := v.(Object); row["id"] == controller {
				rows = append(rows, row)
			}
		}
		if len(rows) != 1 || rows[0]["credential_saved"] != true || str(rows[0], "origin") == "" {
			return nil, &Failure{Status: 409, Message: "Save this controller and its credential before batch identification", Rejected: true}
		}
		scanned, e := s.ReadWiring(ctx, Object{"controller": controller, "origin": rows[0]["origin"], "revision": listed["revision"]})
		if e != nil {
			return nil, e
		}
		present := map[string]bool{}
		for _, v := range list(scanned, "slots") {
			if row, _ := v.(Object); row["present"] == true {
				present[str(row, "key")] = true
			}
		}
		for _, k := range keys {
			if !present[k] || str(scanned, "scan") == "" {
				return nil, &Failure{Status: 409, Message: "A selected slot is not in the live controller inventory", Rejected: true}
			}
		}
		body["slots"], body["scan"] = keys, scanned["scan"]
		body["revision"] = textOr(scanned, "revision", str(listed, "revision"))
	} else {
		if connection == "" || str(args, "key") == "" || str(args, "revision") == "" {
			return nil, errors.New("Use the pending UART and the current wiring revision")
		}
		for _, k := range []string{"key", "connection_id", "revision", "slot"} {
			body[k] = args[k]
		}
		scan, controller, conn := str(args, "scan"), str(args, "controller_key"), str(args, "controller_connection_id")
		if scan != "" && slotKey.MatchString(str(args, "slot")) && controller == "" && conn == "" && !has(args, "expected_serial") {
			body["action"], body["scan"] = "identify-slot", scan
		} else if n, e := integer(args, "slot", -1, 0, 3); e == nil && n >= 0 && scan == "" && controller != "" && conn != "" {
			body["action"], body["controller_key"], body["controller_connection_id"] = "identify-serial-slot", controller, conn
			if has(args, "expected_serial") {
				if _, ok := args["expected_serial"].(string); !ok {
					return nil, errors.New("expected_serial must match the saved slot assignment")
				}
				body["expected_serial"] = args["expected_serial"]
			}
		} else {
			return nil, errors.New("Use a live scan and slot key or a serial controller and slot number")
		}
	}
	return s.submitSlot(ctx, path, body, verify)
}

// A failed response can arrive after a physical button press. Never submit
// again to obtain a receipt. Only query the original owner and request ID.
func (s *Session) submitSlot(ctx context.Context, path string, body Object, verify func(Object) (Object, error)) (Object, error) {
	id := str(body, "request_id")
	reply, _, f := s.command(ctx, path, body)
	if f != nil && (f.Rejected || !f.Attempted) {
		return nil, f
	}
	if f == nil {
		if out, e := verify(reply); e == nil {
			return out, nil
		}
	}
	reply, f = s.read(ctx, "/api/task", taskQuery("", id, s.actor, ""))
	if f != nil {
		return nil, unconfirmed(id, "", f)
	}
	out, e := verify(reply)
	if e != nil {
		return nil, unconfirmed(id, "", e)
	}
	return out, nil
}
