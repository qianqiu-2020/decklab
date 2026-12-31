package stationapi

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var (
	channelActions = map[string]string{
		"list_channels": "list", "open_channel": "open", "call_channel": "call",
		"renew_channel": "renew", "close_channel": "close", "get_channel_request": "status",
	}
	channelName  = regexp.MustCompile("^[a-z][a-z0-9_-]{0,47}$")
	channelValue = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$")
)

func ChannelTool(name string) bool { return channelActions[name] != "" }

// The driver declares the actual bounds and enum choices. Reject unsupported
// wire types before sending them, including accidental raw CLI text.
func validChannelParams(params Object) bool {
	if len(params) > 16 {
		return false
	}
	for key, value := range params {
		if !channelName.MatchString(key) {
			return false
		}
		switch x := value.(type) {
		case bool:
		case string:
			if !channelValue.MatchString(x) {
				return false
			}
		case json.Number:
			const limit = 1<<53 - 1
			if n, err := x.Int64(); err != nil || n < -limit || n > limit {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Channel uses the same protocol for CLI and MCP. A probe may have no board
// or UART. Only resolve a device when the caller selected one, and never
// refresh a supplied connection proof or reopen a stale session implicitly.
func (s *Session) Channel(ctx context.Context, name string, args Object) (Object, error) {
	action := channelActions[name]
	request := str(args, "request_id")
	if action == "" {
		return nil, errors.New("Unknown extension channel tool")
	}
	if action != "list" && !requestID.MatchString(request) {
		return nil, errors.New(invalidRequest)
	}
	var a Attachment
	var p Object
	switch action {
	case "list", "open":
		p = fields(args, []string{"channel", "serial", "connection_id"})
		if (action == "open" || has(args, "channel")) && !channelName.MatchString(str(args, "channel")) {
			return nil, errors.New("Supply the channel id from list_channels")
		}
		for _, key := range []string{"device", "serial", "connection_id"} {
			if has(args, key) && (str(args, key) == "" || strings.HasPrefix(str(args, key), "@port:")) {
				return nil, errors.New("Supply a public board selector or a listed connection_id")
			}
		}
		if action == "open" {
			if !revisionHash.MatchString(str(args, "revision")) || !channelValue.MatchString(str(args, "generation")) {
				return nil, errors.New("Use the channel revision and probe generation from list_channels")
			}
			p["revision"], p["generation"] = args["revision"], args["generation"]
		}
		if selector := str(args, "device"); selector != "" {
			var err error
			a, err = s.Select(ctx, selector)
			if err != nil {
				return nil, err
			}
			if err = a.Current(args); err != nil {
				return nil, err
			}
			if a.Row["management_mode"] == "port" {
				if has(args, "serial") || a.Connection == "" || action == "open" && !has(args, "connection_id") {
					return nil, errors.New("For a managed port use its current connection_id without a serial")
				}
				p["connection_id"] = a.Connection
				delete(a.Alias, "serial")
			} else {
				if a.Serial == "" || strings.HasPrefix(a.Serial, "@port:") || !optional(args, "serial", a.Serial) {
					return nil, errors.New("The selected device must match a verified board serial")
				}
				p["serial"] = a.Serial
			}
		}
		if has(p, "connection_id") && !receiptID.MatchString(str(p, "connection_id")) {
			return nil, errors.New("Use the exact connection_id from list_channels")
		}
	case "call", "renew", "close":
		if !receiptID.MatchString(str(args, "session_id")) {
			return nil, errors.New("Use the session_id returned by open_channel")
		}
		p = Object{"session_id": args["session_id"]}
		if action == "call" {
			params := obj(args, "params")
			if !channelName.MatchString(str(args, "operation")) || has(args, "params") && params == nil || !validChannelParams(params) {
				return nil, errors.New("Supply a listed operation and a JSON object of its declared parameters")
			}
			if params == nil {
				params = Object{}
			}
			p["operation"], p["params"] = args["operation"], params
		}
	case "status":
		p = Object{}
	}
	if (action == "open" || action == "renew") && has(args, "ttl") {
		n, err := integer(args, "ttl", 300, 30, 3600)
		if err != nil {
			return nil, err
		}
		p["ttl"] = n
	}
	p["action"] = action
	if action != "list" {
		p["request_id"] = request
	}
	if s.server.cli {
		// Keep distinct CLI actors separate even when using the same owner
		// credential. A later CLI invocation can query its original receipt.
		p["client_id"] = fmt.Sprintf("cli-%x", sha256.Sum256([]byte(s.actor)))
	}
	result, _, f := s.command(ctx, "/api/channels", p)
	if f != nil {
		if action == "list" && (f.Status == 404 || f.Status == 405) {
			return nil, failure("unsupported-channels", "This station does not provide extension channels")
		}
		if action != "list" && action != "status" && f.Attempted && !f.Rejected {
			return nil, channelUnconfirmed(request)
		}
		return nil, f
	}
	if action == "list" {
		if list(result, "channels") == nil {
			return nil, failure("unsupported-channels", "Missing extension channel inventory")
		}
		return a.WithSelection(result), nil
	}
	observed := str(result, "action")
	if result["request_id"] != request || !slices.Contains([]string{"open", "call", "renew", "close"}, observed) ||
		action != "status" && observed != action ||
		!slices.Contains([]string{"running", "completed", "failed", "unknown"}, str(result, "state")) ||
		observed == "open" && result["state"] == "completed" && !receiptID.MatchString(str(result, "session_id")) ||
		has(p, "session_id") && !optional(result, "session_id", p["session_id"]) {
		return nil, channelUnconfirmed(request)
	}
	return a.WithSelection(result), nil
}

func channelUnconfirmed(request string) *Failure {
	return &Failure{Attempted: true, Detail: Object{"code": "channel-unconfirmed", "request_id": request, "outcome": "unknown"},
		Message: "Channel outcome unconfirmed. Inspect the original request with get_channel_request or decklabctl channel-request. Do not repeat the operation."}
}
