package main

import (
	"context"
	"encoding/json"
	"net/http"

	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A station reader returns one authorized API response. It never sees any
// presentation options. Old control processes do not advertise this operation.
func stationQuery(ctx context.Context, b *pipeBridge, h http.Header, name string, args json.RawMessage) *mcp.CallToolResult {
	route := "/api/capabilities"
	if name == "list_devices" {
		route = "/api/devices"
	}
	query, _ := json.Marshal(route)
	var reply struct {
		Data    json.RawMessage `json:"data"`
		IsError bool            `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := b.request(ctx, "station-query", query, h, &reply, maxVisualScreenshotResult); err != nil {
		return toolError(err.Error())
	}
	if reply.IsError && len(reply.Content) > 0 {
		return toolError(reply.Content[0].Text)
	}
	if reply.IsError || len(reply.Data) == 0 {
		return toolError("Invalid station query result")
	}
	if name == "list_devices" {
		var opts stationapi.DirectoryOptions
		if json.Unmarshal(args, &opts) != nil {
			return toolError("Invalid tool arguments")
		}
		if opts.Device != "" || opts.Compact {
			result, err := stationapi.Decode(reply.Data)
			if err != nil {
				return toolError(err.Error())
			}
			result, err = stationapi.Directory(result, opts)
			if err != nil {
				return toolError(err.Error())
			}
			return stationResult(result)
		}
	}
	return stationResult(reply.Data)
}

func stationResult(v any) *mcp.CallToolResult {
	raw, err := json.Marshal(v)
	if err != nil {
		return toolError("Invalid station result")
	}
	// The bridge limit applies to both renditions together, including quotes
	// escaped in the text view, as it does for all legacy tool responses.
	text := string(raw)
	quoted, _ := json.Marshal(text)
	if len(quoted)+len(raw)+64 > maxBridgeResult {
		return toolError("DeckLab control tool result exceeded the service limit")
	}
	return &mcp.CallToolResult{
		StructuredContent: json.RawMessage(raw),
		Content:           []mcp.Content{&mcp.TextContent{Text: text}},
	}
}
