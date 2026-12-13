package stationsettings

import (
	"encoding/json"
	"math"
	"path/filepath"
	"regexp"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
)

var endpoint = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

func integer(value any, min, max int64) bool {
	n, ok := value.(json.Number)
	if !ok {
		return false
	}
	v, e := n.Int64()
	return e == nil && v >= min && v <= max
}

func safeProfile(value any) bool {
	switch v := value.(type) {
	case Object:
		for k, item := range v {
			switch strings.ReplaceAll(strings.ToLower(k), "-", "_") {
			case "password", "ssh_password", "token", "authorization", "cookie", "client_secret", "private_key":
				return false
			}
			if !safeProfile(item) {
				return false
			}
		}
	case []any:
		for _, item := range v {
			if !safeProfile(item) {
				return false
			}
		}
	}
	return true
}

func validEndpoint(raw any, console bool) bool {
	if raw == nil {
		return true
	}
	m, _ := raw.(Object)
	if !only(m, "provider", "node", "endpoint") || has(m, "node") && m["node"] != "local" {
		return false
	}
	if v, ok := m["endpoint"]; ok {
		id, valid := v.(string)
		if !valid || len(id) > 100 || strings.ContainsRune(id, 0) {
			return false
		}
	}
	if !has(m, "provider") {
		return true
	}
	if console {
		return m["provider"] == "none" || m["provider"] == "decklab-serial" || m["provider"] == "seriald-serial"
	}
	return m["provider"] == "manual"
}

func usbValid(m Object) bool {
	if !only(m, "port_path", "usb_serial", "vendor_id", "product_id", "usb_address") {
		return false
	}
	if has(m, "usb_address") && !integer(m["usb_address"], 1, 127) {
		return false
	}
	for _, k := range []string{"vendor_id", "product_id"} {
		if has(m, k) && !integer(m[k], 0, 65535) {
			return false
		}
	}
	if serial := str(m, "usb_serial"); has(m, "usb_serial") && (serial == "" || len(serial) > 128) {
		return false
	}
	ports, _ := m["port_path"].([]any)
	if len(ports) < 2 || len(ports) > 16 || !integer(ports[0], 1, 65535) {
		return false
	}
	for _, v := range ports[1:] {
		if !integer(v, 1, 255) {
			return false
		}
	}
	return true
}

// Validate only the declarative binding. Never execute argv or access USB
// while editing settings.
func flashValid(doc Object) bool {
	boards := child(doc, "boards")
	if !only(doc, "boards") || has(doc, "boards") && boards == nil {
		return false
	}
	for serial := range boards {
		row := child(boards, serial)
		if serial == "" || len(serial) > 100 || !only(row, "binding_revision", "profile", "profile_data", "control", "console", "flash") || !integer(row["binding_revision"], 1, 1<<53-1) || str(row, "profile") == "" || len(str(row, "profile")) > 100 {
			return false
		}
		if data := child(row, "profile_data"); has(row, "profile_data") && (data == nil || len(stationconfig.ASCIIJSON(data)) > 512<<10 || !safeProfile(data)) {
			return false
		}
		if !validEndpoint(row["control"], false) || !validEndpoint(row["console"], true) {
			return false
		}
		f := child(row, "flash")
		if !only(f, "provider", "node", "endpoint", "argv", "device", "timeout", "allow_agent", "max_expanded_bytes", "max_cache_bytes") || has(f, "provider") && f["provider"] != "goflash" || has(f, "node") && f["node"] != "local" || !endpoint.MatchString(str(f, "endpoint")) || !usbValid(child(f, "device")) {
			return false
		}
		argv, _ := f["argv"].([]any)
		if len(argv) == 0 || len(argv) > 64 {
			return false
		}
		for i, v := range argv {
			arg, ok := v.(string)
			if !ok || len(arg) > 4096 || strings.ContainsRune(arg, 0) || i == 0 && !filepath.IsAbs(arg) {
				return false
			}
		}
		if _, ok := f["allow_agent"].(bool); has(f, "allow_agent") && !ok {
			return false
		}
		if has(f, "timeout") && !integer(f["timeout"], 1, 86400) {
			return false
		}
		sizes := map[string]int64{"max_expanded_bytes": 32 << 30, "max_cache_bytes": 64 << 30}
		for k := range sizes {
			if has(f, k) {
				if !integer(f[k], 1, math.MaxInt64) {
					return false
				}
				sizes[k], _ = f[k].(json.Number).Int64()
			}
		}
		if sizes["max_cache_bytes"] < sizes["max_expanded_bytes"] {
			return false
		}
	}
	return true
}
