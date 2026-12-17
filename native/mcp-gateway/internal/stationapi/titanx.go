package stationapi

import (
	"context"
	"errors"
)

func TitanXTool(name string) bool {
	switch name {
	case "get_titanx_station", "list_titanx_labs", "initialize_titanx_station", "add_titanx_board", "set_titanx_board_participation", "configure_titanx_station", "retry_titanx_registration":
		return true
	}
	return false
}
func (s *Session) TitanX(ctx context.Context, name string, args Object) (Object, error) {
	// The embedded Web handler rechecks the actual grant and station
	// revision. Never forward a configuration or credentials for a delegate.
	if s.actor != "web" && (s.actor != "decklab-mcp" || name != "get_titanx_station" && name != "add_titanx_board" && name != "set_titanx_board_participation") {
		return nil, errOwner
	}
	fields := func(keys ...string) Object {
		out := pick(args, keys...)
		for k, v := range out {
			if v == nil {
				delete(out, k)
			}
		}
		return out
	}
	var body Object
	write := false
	switch name {
	case "get_titanx_station":
		body = Object{"action": "titanx-status"}
	case "list_titanx_labs":
		body = fields("api_url", "api_token")
		if len(body) == 0 {
			body["use_saved"] = true
		} else if str(body, "api_url") == "" || str(body, "api_token") == "" {
			return nil, errors.New("Provide both TitanX HTTPS URL and platform token, or omit both to use saved settings")
		}
		body["action"] = "titanx-labs"
	case "initialize_titanx_station":
		config := fields("node_id", "lab_id", "first_com", "slots", "project", "broker", "api_url", "api_token", "accept_dispatch", "projects", "username", "password")
		if config["accept_dispatch"] == nil {
			config["accept_dispatch"] = false
		}
		body = Object{"action": "titanx-initialize", "configuration": config}
		write = true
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
			body = fields("node_id", "lab_id", "serial", "project", "slot", "com")
			body["action"] = "titanx-add-board"
		case "set_titanx_board_participation":
			if args["operation"] != "pause" && args["operation"] != "resume" {
				return nil, errors.New("Choose pause or resume")
			}
			body = fields("operation", "slot", "serial")
			body["action"] = "titanx-maintain"
		case "configure_titanx_station":
			changes := fields("project", "accept_dispatch", "broker", "username", "api_url", "lab_id", "api_token", "password")
			if len(changes) == 0 {
				return nil, errors.New("Supply at least one station setting to change")
			}
			body["operation"], body["connection"] = "connection", changes
		case "retry_titanx_registration":
			body["operation"] = "retry"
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
