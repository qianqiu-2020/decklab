package stationapi

import (
	"context"
	"errors"
)

func boardPluginTool(name string) bool {
	return name == "list_board_control_plugins" || name == "install_board_control_plugin"
}

func (s *Session) boardPlugins(ctx context.Context, name string, args Object) (Object, error) {
	if s.actor != "web" {
		return nil, errors.New("forbidden: Station owner access required")
	}
	const route = "/api/plugins/board-control"
	if name == "list_board_control_plugins" {
		return s.Get(ctx, Attachment{}, route, nil)
	}
	id := str(args, "plugin_id")
	if name != "install_board_control_plugin" || id != "esphome-board-driver" && id != "modbus-driver" {
		return nil, errors.New("unsupported board control plugin")
	}
	// This endpoint accepts exactly one id. Authentication and client
	// attribution still travel on the session headers.
	reply, _, failure := s.exchange(ctx, route, nil, Object{"id": id})
	if failure != nil {
		return nil, failure
	}
	return reply, nil
}
