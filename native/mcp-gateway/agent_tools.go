package main

import (
	"context"
	"encoding/json"

	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func agentResult(ctx context.Context, s *stationapi.Session, name string, raw json.RawMessage) *mcp.CallToolResult {
	args, e := stationapi.Decode(raw)
	if e != nil {
		return toolError("Invalid device assistant arguments")
	}
	result, e := s.Agent(ctx, name, args)
	if e != nil {
		return toolError(e.Error())
	}
	if name == "get_device_agent_frame" {
		return desktopImageResult(result)
	}
	return stationResult(result)
}
