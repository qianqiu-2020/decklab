package stationapi

import (
	"context"
	"errors"
	"strings"
	"unicode"
)

func matchingConnection(reply Object, request, kind, connection string) bool {
	r, e := readReceipt(reply, request)
	if e != nil || r.task["kind"] != kind || r.task["actor"] != "web" || connection == "" {
		return false
	}
	targets, _ := r.task["targets"].([]any)
	if len(targets) != 1 {
		return false
	}
	target, _ := targets[0].(Object)
	return target["connection_id"] == connection
}

func (s *Session) confirmArchive(ctx context.Context, a Attachment, args Object) (Object, error) {
	request, task, serial := str(args, "request_id"), str(args, "task_id"), str(args, "serial")
	reason := strings.TrimSpace(str(args, "reason"))
	if s.actor != "web" || a.Serial != "" || args["confirmed"] != true || !receiptID.MatchString(task) || !requestID.MatchString(request) || serial == "" || len(reason) == 0 || len(reason) > 2048 || strings.IndexFunc(reason, unicode.IsControl) >= 0 || a.Connection == "" || args["connection_id"] != a.Connection {
		return nil, errors.New("Confirm the reviewed archive, pending connection and original identify task, with a reason")
	}
	reply, e := s.Get(ctx, a, "/api/task", Object{"id": task})
	if e != nil {
		return nil, e
	}
	prior := obj(reply, "task")
	result := obj(prior, "result")
	offer := obj(result, "identity_confirmation")
	if prior["id"] != task || prior["kind"] != "identify" || prior["state"] != "failed" || prior["actor"] != "web" || result["code"] != "identity-confirmation-required" || offer["connection_id"] != a.Connection || offer["serial"] != serial || str(offer, "nonce") == "" {
		return nil, failure("stale-identity-offer", "The original identify task does not offer this archive on this connection")
	}
	out, e := s.Submit(ctx, a, "identify", request, Object{"association": Object{"nonce": offer["nonce"], "serial": serial, "reason": reason}})
	if e != nil {
		return nil, e
	}
	if !matchingConnection(out, request, "identify", a.Connection) {
		return nil, unconfirmed(request, str(obj(out, "task"), "id"), errReceipt)
	}
	return out, nil
}

func (s *Session) reconnectSerial(ctx context.Context, a Attachment, args Object) (Object, error) {
	request := str(args, "request_id")
	if s.actor != "web" || a.Connection == "" || args["connection_id"] != a.Connection || args["confirmed"] != true || !requestID.MatchString(request) {
		return nil, errors.New("Confirm the serial interruption and supply the current connection_id and request_id")
	}
	caps, f := s.read(ctx, "/api/capabilities", nil)
	if f != nil {
		return nil, f
	}
	if obj(caps, "features")["serial_reconnect_task"] != true {
		return nil, failure("unsupported-contract", "This collector does not support a durable serial reconnect task")
	}
	out, e := s.Post(ctx, a, "/api/rescue", Object{"serial": a.Serial, "mode": "rebind", "request_id": request})
	if e != nil && (!errors.As(e, &f) || !f.Attempted || f.Rejected || f.Status >= 300 && f.Status < 400) {
		return nil, e
	}
	if e == nil && matchingConnection(out, request, "serial-rescue", a.Connection) {
		return out, nil
	}
	// The helper may have already disconnected the adapter. Never POST again.
	out, e = s.Original(ctx, a, request)
	if e != nil {
		return nil, unconfirmed(request, "", e)
	}
	if !matchingConnection(out, request, "serial-rescue", a.Connection) {
		return nil, unconfirmed(request, str(obj(out, "task"), "id"), errReceipt)
	}
	return out, nil
}
