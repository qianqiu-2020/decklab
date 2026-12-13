package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"decklab/mcp-gateway/internal/stationapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestDesktopNativeImageContent(t *testing.T) {
	var raw bytes.Buffer
	if e := png.Encode(&raw, image.NewRGBA(image.Rect(0, 0, 8, 4))); e != nil {
		t.Fatal(e)
	}
	payload := base64.StdEncoding.EncodeToString(raw.Bytes())
	server := stationapi.InProcess(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing authorization")
		}
		enc := json.NewEncoder(w)
		if r.URL.Path == "/api/devices" {
			enc.Encode(stationapi.Object{"devices": []stationapi.Object{{"key": "demo", "connection_id": "example", "serial": "BOARD", "alive": true}}})
			return
		}
		if r.URL.Path != "/api/desktop/frame" || r.URL.Query().Get("serial") != "BOARD" {
			t.Error("unexpected capture selector")
		}
		enc.Encode(stationapi.Object{"frame": stationapi.Object{"id": "original", "width": 8, "height": 4}, "png_base64": payload})
	}))
	result := desktopResult(t.Context(), server.Session("Bearer fixture", "web", "test"), "capture_desktop", json.RawMessage(`{"device":"demo","sid":"desktop-example"}`))
	if result.IsError || len(result.Content) != 2 || result.StructuredContent != nil {
		t.Fatal("invalid image response")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	img := result.Content[1].(*mcp.ImageContent)
	if !strings.Contains(text, "original") || strings.Contains(text, payload) || img.MIMEType != "image/png" || !bytes.Equal(img.Data, raw.Bytes()) {
		t.Fatal("desktop screenshot resized or duplicated")
	}
}
