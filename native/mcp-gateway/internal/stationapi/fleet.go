package stationapi

import (
	"context"
	"errors"
)

func fleetTool(name string) bool {
	switch name {
	case "get_fleet_station", "enroll_fleet_station", "configure_fleet_sharing", "unenroll_fleet_station":
		return true
	}
	return false
}

// Station registration uses the owner's original authorization. Never add
// the current attachment, a task actor, or a board lease to these requests.
func (s *Session) fleet(ctx context.Context, name string, args Object) (Object, error) {
	var m Object
	switch name {
	case "get_fleet_station":
	case "enroll_fleet_station":
		m = pick(args, "center_url", "name", "registration_code")
		m["action"] = "enroll"
	case "configure_fleet_sharing":
		m = pick(args, "revision", "paused", "share_all", "shared_serials")
		if args["maintenance_serials"] != nil {
			m["maintenance_serials"] = args["maintenance_serials"]
		}
		m["action"] = "configure"
	case "unenroll_fleet_station":
		m = Object{"action": "unenroll", "revision": args["revision"]}
	default:
		return nil, errors.New("unknown fleet tool")
	}
	response, _, err := s.exchange(ctx, "/api/fleet-node", nil, m)
	if err != nil {
		return nil, err
	}
	return response, nil
}
