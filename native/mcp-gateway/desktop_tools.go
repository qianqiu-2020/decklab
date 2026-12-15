package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func desktopResult(ctx context.Context, s *stationapi.Session, name string, raw json.RawMessage) *mcp.CallToolResult {
	args, err := stationapi.Decode(raw)
	if err != nil {
		return toolError("Invalid desktop tool arguments")
	}
	data, err := s.Desktop(ctx, name, args)
	if err != nil {
		var f *stationapi.Failure
		if errors.As(err, &f) && f.Detail["details"] != nil {
			msg, _ := json.Marshal(f.Detail["details"])
			return toolFailure(fmt.Errorf("%w %s", err, msg))
		}
		return toolFailure(err)
	}
	if name != "capture_desktop" && name != "watch_desktop" && name != "desktop_input" {
		return stationResult(data)
	}
	return desktopImageResult(data)
}

func desktopImageResult(data stationapi.Object) *mcp.CallToolResult {
	image, _ := data["png_base64"].(string)
	delete(data, "png_base64")
	meta, err := json.Marshal(data)
	if err != nil || len(meta)+len(image) > 12<<20 {
		return toolError("Invalid or oversized desktop result")
	}
	result := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(meta)}}}
	if image != "" {
		pixels, err := base64.StdEncoding.DecodeString(image)
		if err != nil || len(pixels) > 8<<20 {
			return toolError("Invalid desktop image")
		}
		result.Content = append(result.Content, &mcp.ImageContent{MIMEType: "image/png", Data: pixels})
	}
	return result
}
