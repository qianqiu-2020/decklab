package stationdriver

import (
	"bufio"
	"encoding/json"
	"io"
	"slices"
)

// Binding contains only a configured target. It is never decoded directly
// from an API request.
type Binding struct {
	Driver                           string
	Actions                          []string
	Serial, Controller, Port, Action string
	Slot                             int
}

// Exchange validates a driver's full description before entering the issue
// transition. The supervisor owns the pipes, deadline and process cleanup.
func (b Binding) Exchange(stdin io.Writer, stdout io.Reader, issue func() error, report func(int, int) error) (string, error) {
	input := bufio.NewReaderSize(stdout, maxFrame)
	send := func(id, method string, params object) error {
		data, e := json.Marshal(object{"jsonrpc": "2.0", "method": method, "id": id, "params": params})
		if e != nil || len(data)+1 > maxFrame {
			return errFrame
		}
		if id == "execute" {
			if e = issue(); e != nil {
				return e
			}
		}
		data = append(data, '\n')
		if n, e := stdin.Write(data); e != nil || n != len(data) {
			return errDriver
		}
		return nil
	}
	if e := send("describe", "driver.describe", object{"protocol": 1}); e != nil {
		return "", e
	}
	msg, e := frame(input)
	reply, ok := result(msg, "describe")
	actions, valid := description(reply)
	if e != nil || !ok || !valid || reply["id"] != b.Driver || len(actions) != len(b.Actions) || !slices.Contains(actions, b.Action) {
		return "", errFrame
	}
	for _, a := range b.Actions {
		if !slices.Contains(actions, a) {
			return "", errFrame
		}
	}
	if e = send("execute", "control.execute", object{"protocol": 1, "serial": b.Serial, "controller": b.Controller, "slot": b.Slot, "port": b.Port, "action": b.Action}); e != nil {
		return "", e
	}
	prev, total := int64(-1), int64(0)
	for i := range maxProgress + 1 {
		msg, e = frame(input)
		if e != nil {
			return "", errFrame
		}
		if receipt, ok := result(msg, "execute"); ok {
			if !acknowledged(receipt) {
				return "", errFrame
			}
			id, _ := receipt["receipt_id"].(string)
			return id, nil
		}
		done, n, valid := progress(msg, prev, total)
		if !valid || i == maxProgress {
			return "", errFrame
		}
		if e = report(int(done), int(n)); e != nil {
			return "", e
		}
		prev, total = done, n
	}
	return "", errFrame
}
