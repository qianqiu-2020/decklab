package stationapi

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"
)

func settingsTool(name string) bool {
	switch name {
	case "get_station_settings", "preview_station_settings", "save_station_settings", "activate_station_settings", "export_station_settings", "get_station_diagnostics":
		return true
	}
	return false
}

// Use the owner's original authorization for each request. Settings are not
// board commands and do not accept an injected actor or lease.
func (s *Session) settings(ctx context.Context, name string, args Object) (Object, error) {
	if name == "get_station_diagnostics" {
		return s.stationDiagnostics(ctx)
	}
	target := textOr(args, "target", "web")
	if target != "web" && target != "backend" {
		return nil, errors.New("Invalid settings target")
	}
	var body Object
	switch name {
	case "get_station_settings":
	case "export_station_settings":
		body = Object{"action": "export", "include_secrets": false}
	default:
		if str(args, "revision") == "" {
			return nil, errors.New("Read the current settings revision before editing")
		}
		body = Object{"action": strings.TrimSuffix(name, "_station_settings"), "revision": args["revision"]}
		if name != "activate_station_settings" {
			if obj(args, "configuration") == nil {
				return nil, errors.New("Expected a configuration object")
			}
			body["configuration"] = args["configuration"]
		}
	}
	doc, _, e := s.exchange(ctx, "/api/settings", url.Values{"target": {target}}, body)
	if e != nil {
		return nil, e
	}
	if name != "export_station_settings" {
		return doc, nil
	}
	if obj(doc, "configuration") == nil {
		return nil, errors.New("Invalid settings export")
	}
	result := Object{"format": "decklab-settings", "version": 1, "configuration": doc["configuration"]}
	if args["include_preferences"] == true {
		prefs, e := s.read(ctx, "/api/device-preferences", nil)
		if e != nil {
			return nil, e
		}
		if obj(prefs, "configuration") == nil {
			return nil, errors.New("Invalid preferences export")
		}
		result["preferences"] = prefs["configuration"]
	}
	return result, nil
}

func (s *Session) stationDiagnostics(ctx context.Context) (Object, error) {
	failures := Object{}
	read := func(name, path string) (Object, error) {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		data, e := s.read(call, path, nil)
		if e == nil {
			return data, nil
		}
		if e.Status == 401 || e.Status == 403 || ctx.Err() != nil {
			return nil, e
		}
		var status any
		if e.Status != 0 {
			status = e.Status
		}
		failures[name] = Object{"http_status": status}
		return Object{}, nil
	}
	health, e := read("web", "/healthz")
	if e != nil {
		return nil, e
	}
	web := pick(health, "version", "backend_transport")
	if failures["web"] == nil {
		listeners := obj(health, "listeners")
		web["listeners"] = Object{"http_port": listeners["http_port"], "https": pick(obj(listeners, "https"), "state", "port", "certificate", "phase")}
	}
	collector, e := read("collector", "/api/health")
	if e != nil {
		return nil, e
	}
	summary := pick(collector, "version", "started", "uptime", "registry_owner", "online", "pending", "offline", "logging_ok")
	if storage := obj(collector, "storage"); storage != nil {
		summary["storage"] = pick(storage, "free", "total")
	}
	if logs := list(collector, "log_errors"); logs != nil {
		summary["log_error_count"] = len(logs)
	}
	report, e := read("summary", "/api/diagnostics")
	if e != nil {
		return nil, e
	}
	report["web"], report["collector_health"], report["read_errors"] = web, summary, failures
	return report, nil
}
