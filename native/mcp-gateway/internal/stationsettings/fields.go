// Package stationsettings implements settings shared by the local Web service and collector.
package stationsettings

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationrelease"
)

type Object = map[string]any

// Keep field ordering stable for existing settings pages and previews.
var fields = []struct{ name, fallback string }{
	{"BASE", ""}, {"STATIC", ""}, {"SOCKET", ""}, {"HANDOFF", ""}, {"BY_PATH", "/dev/serial/by-path"},
	{"RESCUE_BIN", "/usr/local/sbin/decklab-rescue.sh"}, {"PORT", "8898"}, {"HTTPS_PORT", "8443"},
	{"HTTPS_CERT_MODE", "auto"}, {"HTTPS_CERT", ""}, {"HTTPS_KEY", ""}, {"HTTPS_LISTEN_ADDRESSES", ""},
	{"BIND", "127.0.0.1"}, {"PUBLIC_ORIGIN", ""}, {"AUTH_TOKEN", ""}, {"AGENT_TOKENS_FILE", ""},
	{"TRUST_LOOPBACK", "0"}, {"MCP_ENABLED", "1"}, {"MCP_ALLOWED_HOSTS", ""},
	{"BAUD", "115200"}, {"DATA_BITS", "8"}, {"PARITY", "N"}, {"STOP_BITS", "1"}, {"FLOW_CONTROL", "none"}, {"NEWLINE", "auto"},
	{"SERIAL_EXCLUDE_PORTS", ""},
	{"SSH_USER", "root"}, {"SSH_PASSWORD", "bianbu"}, {"CONSOLE_USER", ""}, {"CONSOLE_PASSWORD", ""},
	{"PROBE", "linux"}, {"PROBE_COMMAND", ""}, {"AUTO_CONFIGURE_SSH", "1"},
	{"PROFILES", ""}, {"HARDWARE", ""}, {"FLASH", ""}, {"DESKTOP", ""}, {"FLASH_EXECUTOR", ""}, {"FLASH_LOADERS", ""},
	{"IMAGE_RAPIDGZIP", "0"}, {"FLASH_K3_USB_SPEED", "auto"}, {"FLASH_USB2_PORTS", ""},
	{"LOG_RETENTION_DAYS", "0"}, {"LOG_RETENTION_KEEP_MARKED", "1"}, {"DISK_MIN_FREE_MB", "1024"},
	{"IMAGE_INTERNAL_BROWSE", ""}, {"IMAGE_INTERNAL_DOWNLOAD", ""},
	{"DISK_MIN_FREE_PERCENT", "5"}, {"TRANSFER_MAX_FILES", "128"}, {"TRANSFER_MAX_FILE_BYTES", "8589934592"},
	{"TRANSFER_MAX_TOTAL_BYTES", "34359738368"}, {"TRANSFER_MIN_FREE_BYTES", "268435456"},
	{"TRANSFER_IDLE_SECONDS", "3600"}, {"TRANSFER_RETENTION_SECONDS", "604800"},
	{"UI_LANGUAGE", "auto"}, {"SCROLLBACK", "262144"}, {"SSH_LIMIT", "8"}, {"SSH_IDLE", "1800"}, {"SHARE_SECONDS", "86400"},
}

var choices = map[string][]string{
	"PARITY": {"N", "E", "O"}, "DATA_BITS": {"5", "6", "7", "8"}, "STOP_BITS": {"1", "2"},
	"FLOW_CONTROL": {"none", "rtscts", "xonxoff"}, "NEWLINE": {"auto", "cr", "lf", "crlf"},
	"PROBE": {"linux", "custom", "manual"}, "MCP_ENABLED": {"0", "1"}, "TRUST_LOOPBACK": {"0", "1"},
	"LOG_RETENTION_KEEP_MARKED": {"0", "1"}, "AUTO_CONFIGURE_SSH": {"0", "1", "false", "true"},
	"IMAGE_RAPIDGZIP": {"0", "1"}, "FLASH_K3_USB_SPEED": {"auto", "usb2"}, "UI_LANGUAGE": {"auto", "en", "zh-CN"},
	"HTTPS_CERT_MODE": {"auto", "center-issued", "provided", "self-signed"},
}

func set(keys string) map[string]bool {
	out := map[string]bool{}
	for _, k := range strings.Fields(keys) {
		out[k] = true
	}
	return out
}

var (
	live    = set("FLASH_K3_USB_SPEED FLASH_USB2_PORTS IMAGE_RAPIDGZIP")
	secret  = set("AUTH_TOKEN SSH_PASSWORD CONSOLE_PASSWORD")
	paths   = set("BASE STATIC SOCKET HANDOFF BY_PATH RESCUE_BIN AGENT_TOKENS_FILE PROFILES HARDWARE FLASH DESKTOP FLASH_EXECUTOR FLASH_LOADERS HTTPS_CERT HTTPS_KEY")
	control = set("PORT HTTPS_PORT BIND PUBLIC_ORIGIN AUTH_TOKEN AGENT_TOKENS_FILE TRUST_LOOPBACK HTTPS_CERT_MODE HTTPS_CERT HTTPS_KEY HTTPS_LISTEN_ADDRESSES MCP_ENABLED MCP_ALLOWED_HOSTS STATIC UI_LANGUAGE SHARE_SECONDS")
	docs    = []string{"agent_tokens", "desktop", "flash", "hardware", "profiles"}
)

func startup(base string) map[string]string {
	values := map[string]string{"BASE": base, "STATIC": base}
	if runtime.GOOS == "darwin" {
		values["BY_PATH"] = "/dev"
		values["RESCUE_BIN"] = ""
	} else if runtime.GOOS == "windows" {
		values["BY_PATH"] = "Windows COM"
		values["RESCUE_BIN"] = ""
	}
	if exe, err := os.Executable(); runtime.GOOS != "windows" && err == nil {
		// Ubuntu and macOS ship these next to the executable. Both station processes
		// apply them before explicit environment overrides, including empty ones.
		if address := stationrelease.StationDefaults(filepath.Dir(exe))["DECKLAB_IMAGE_INTERNAL_BROWSE"]; address != "" {
			values["IMAGE_INTERNAL_BROWSE"] = address
		}
	}
	for _, f := range fields {
		if v, ok := os.LookupEnv("DECKLAB_" + f.name); ok && f.name != "BASE" {
			values[f.name] = v
		}
	}
	return values
}

func (s *Service) effective(snapshot *stationconfig.Snapshot) map[string]string {
	// Resolve only the fields this version supports. A saved setting cannot
	// extend the list of fields accepted by the settings API.
	env := make(map[string]string, len(fields))
	saved := stationconfig.ObjectAt(snapshot.Saved, "environment")
	for _, f := range fields {
		if value, ok := saved[f.name].(string); ok {
			env[f.name] = value
			continue
		}
		if value, ok := s.defaults[f.name]; ok {
			env[f.name] = value
			continue
		}
		switch f.name {
		case "SOCKET":
			env[f.name] = filepath.Join(env["BASE"], "decklab.sock")
		case "HANDOFF":
			env[f.name] = filepath.Join(env["BASE"], "collector-handoff.json")
		case "CONSOLE_PASSWORD":
			env[f.name] = env["SSH_PASSWORD"]
		case "CONSOLE_USER":
			env[f.name] = env["SSH_USER"]
		case "AUTO_CONFIGURE_SSH":
			if env["PROBE"] == "linux" {
				env[f.name] = "1"
			} else {
				env[f.name] = "0"
			}
		default:
			env[f.name] = f.fallback
		}
	}
	return env
}
func documentAllowed(key string) bool { return slices.Contains(docs, key) }
func metadata(name string) Object {
	restart := "collector"
	switch {
	case live[name]:
		restart = "live"
	case name == "BASE" || name == "SOCKET":
		restart = "both"
	case control[name]:
		restart = "control"
	}
	return Object{"name": name, "restart": restart, "path": paths[name], "choices": choices[name], "secret": secret[name]}
}
