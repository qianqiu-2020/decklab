package stationapi

import (
	"context"
)

func updateTool(name string) bool {
	switch name {
	case "check_station_update", "get_station_update_status", "get_desktop_component":
		return true
	}
	return false
}

// The local adapter does not grant the agent access to installer actions.
func (s *Session) update(ctx context.Context, name string, args Object) (Object, error) {
	path := "/api/update-check"
	var q Object
	switch name {
	case "get_station_update_status":
		path = "/api/update-status"
	case "get_desktop_component":
		path = "/api/components/desktop"
		if args["include_package"] != true {
			q = Object{"status": "1"}
		}
	}
	result, e := s.Get(ctx, Attachment{}, path, q)
	if e != nil {
		return nil, e
	}
	if has(result, "local_install") || name == "check_station_update" {
		result["local_install"] = false
	}
	if web := obj(result, "web_component"); web != nil {
		web["can_install"] = false
	}
	delete(obj(result, "update_install_failure"), "error")
	return result, nil
}
