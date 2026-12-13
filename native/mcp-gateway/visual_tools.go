package main

import (
	"context"
	"decklab/mcp-gateway/internal/stationapi"
	"encoding/json"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func visualResult(ctx context.Context, s *stationapi.Session, name string, raw json.RawMessage) *mcp.CallToolResult {
	args, err := stationapi.Decode(raw)
	if err != nil {
		return toolError("Invalid graphical test arguments")
	}
	data, err := s.Visual(ctx, name, args)
	if err != nil {
		return toolError(err.Error())
	}
	if name == "get_visual_case_replay" || name == "get_board_visual_test" {
		return desktopImageResult(data)
	}
	return stationResult(data)
}
