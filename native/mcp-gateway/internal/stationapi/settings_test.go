package stationapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestSettingsOwnerTools(t *testing.T) {
	var calls int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("lost caller")
		}
		switch r.URL.Path {
		case "/api/settings":
			if r.URL.RawQuery != "" {
				t.Error("unexpected settings target")
			}
			if r.Method == "POST" {
				var body Object
				if json.NewDecoder(r.Body).Decode(&body) != nil || has(body, "actor") || body["action"] == "export" && body["include_secrets"] != false || body["action"] != "export" && body["revision"] != "current" {
					t.Error("invalid settings command")
				}
			}
			json.NewEncoder(w).Encode(Object{"revision": "current", "configuration": Object{"version": 1}})
		case "/api/device-preferences":
			json.NewEncoder(w).Encode(Object{"configuration": Object{"version": 1}})
		case "/healthz":
			json.NewEncoder(w).Encode(Object{"version": "v", "collector_socket": "private", "listeners": Object{"https": Object{"state": "active", "key": "private"}}})
		case "/api/health":
			json.NewEncoder(w).Encode(Object{"storage": Object{"free": 10, "path": "private"}, "log_errors": []string{"private"}})
		case "/api/diagnostics":
			http.Error(w, `{"error":"private"}`, 503)
		default:
			t.Fatal("unexpected request")
		}
	})
	api := InProcess(handler)
	for _, target := range []any{"web", "backend", "", nil} {
		args := Object{"target": target, "revision": "current", "configuration": Object{"version": 1}}
		for _, name := range []string{"get_station_settings", "save_station_settings"} {
			if _, err := api.Session("Bearer fixture", "web", "").Action(t.Context(), Attachment{}, name, args); err == nil || calls != 0 {
				t.Fatal("forwarded targeted settings request")
			}
		}
	}
	for _, name := range []string{"get_station_settings", "preview_station_settings", "save_station_settings", "activate_station_settings", "export_station_settings", "get_station_diagnostics"} {
		before := calls
		args := Object{"revision": "current", "configuration": Object{"large": strings.Repeat("v", 70000)}, "include_preferences": true, "include_secrets": true}
		if !IsAction(name) {
			t.Fatal(name)
		}
		if _, err := api.Session("Bearer fixture", "agent", "").Action(context.Background(), Attachment{}, name, args); err == nil || calls != before {
			t.Fatal("owner required")
		}
		result, e := api.Session("Bearer fixture", "web", "").Action(context.Background(), Attachment{}, name, args)
		if e != nil {
			t.Fatal(name, e)
		}
		if name == "export_station_settings" && (result["format"] != "decklab-settings" || obj(result, "preferences") == nil) {
			t.Fatal("bad export")
		}
		if name == "get_station_diagnostics" {
			raw, _ := json.Marshal(result)
			if strings.Contains(string(raw), "private") || obj(result, "collector_health")["log_error_count"] != 1 || obj(result, "read_errors")["summary"] == nil {
				t.Fatal("unexpected diagnostics")
			}
		}
	}
}
