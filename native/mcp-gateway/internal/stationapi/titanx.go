package stationapi

import (
	"context"
	"errors"
)

func TitanXTool(name string) bool {
	switch name {
	case "get_titanx_station", "add_titanx_board", "set_titanx_board_participation":
		return true
	}
	return false
}
func (s *Session) TitanX(ctx context.Context, name string, args Object) (Object, error) {
	// The embedded Web handler rechecks the actual grant and station
	// revision. Never forward a configuration or credentials for a delegate.
	if s.actor != "web" && s.actor != "decklab-mcp" {
		return nil, errOwner
	}
	var body Object
	write := false
	switch name {
	case "get_titanx_station":
		body = Object{"action": "titanx-status"}
	default:
		if !TitanXTool(name) {
			return nil, errors.New("Unknown TitanX tool")
		}
		if !revisionHash.MatchString(str(args, "revision")) {
			return nil, errors.New("Use the station revision returned by get_titanx_station")
		}
		write = true
		body = Object{"action": "titanx-maintain"}
		switch name {
		case "add_titanx_board":
			for key := range args {
				switch key {
				case "node_id", "serial", "slot", "revision":
				default:
					return nil, errors.New("Unsupported personal board setting")
				}
			}
			body = pick(args, "node_id", "serial", "slot")
			body["action"] = "titanx-add-board"
		case "set_titanx_board_participation":
			if args["operation"] != "pause" && args["operation"] != "resume" {
				return nil, errors.New("Choose pause or resume")
			}
			body = pick(args, "operation", "slot", "serial")
			body["action"] = "titanx-maintain"
		}
		body["revision"] = args["revision"]
	}
	out, e := s.Post(ctx, Attachment{}, "/api/settings", body)
	if write && e != nil {
		var f *Failure
		if !errors.As(e, &f) || f.Status == 0 || f.Status == 408 || f.Status >= 500 {
			return nil, &Failure{Message: "TitanX change could not be confirmed. Read get_titanx_station and inspect the requested change before submitting again.", Detail: Object{"code": "titanx-change-unconfirmed"}, Attempted: true}
		}
	}
	if component := obj(out, "component"); component != nil {
		component["local_install"] = false
		delete(component, "error")
	}
	return out, e
}
