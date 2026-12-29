// Package stationapi describes operations on a station independently of its
// HTTP and MCP presentation. It never widens the caller's device directory.
package stationapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"

	"golang.org/x/text/cases"
)

// Object retains exact sequence numbers, offsets and counters in API responses.
type Object = map[string]any

func Decode(data []byte) (Object, error) {
	if !json.Valid(data) {
		return nil, errors.New("invalid response from station")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var result Object
	if dec.Decode(&result) != nil || result == nil {
		return nil, errors.New("invalid response from station")
	}
	return result, nil
}

var compactFields = []string{
	"key", "serial", "label", "connection_id", "dev", "state", "alive", "busy", "operation",
	"input_owner", "channel_owners", "hostname", "attachment_label", "flash_connected", "flash_mode", "flash_mode_current",
	"serial_evidence", "identity_error", "needs_provisioning", "port_alias", "port_addressable", "management_mode",
	"registry_degraded", "port_candidate",
}

func fields(row Object, names []string) Object {
	out := make(Object, len(names))
	for _, key := range names {
		if v, ok := row[key]; ok {
			out[key] = v
		}
	}
	return out
}

// An active capture and a recent host-side poll do not verify the receiver.
// Keep normal pages compact and only carry the current attachment's warning.
func copySerialWarning(out, row Object) {
	if kind := str(obj(row, "serial_conflict"), "kind"); kind != "" {
		out["serial_conflict"] = Object{"kind": kind}
	}
	if health := SerialWarnings(row); len(health) > 0 {
		out["serial_health"] = health
	}
}

// SerialWarnings only exposes current observations, never the status probe
// history or the display cursor used to dismiss an out-of-date Web hint.
func SerialWarnings(row Object) Object {
	if row["alive"] != true {
		return nil
	}
	h := obj(row, "serial_health")
	warnings := fields(h, []string{"no_rx_since"})
	switch h["wiring_hint"] {
	case "no-output", "reset-silent", "no-response", "garbled":
		warnings["wiring_hint"] = h["wiring_hint"]
	}
	return warnings
}

func compactDevice(row Object) Object {
	out := fields(row, compactFields)
	copySerialWarning(out, row)
	if links, ok := row["links"].(Object); ok {
		states := Object{}
		for name, v := range links {
			if link, ok := v.(Object); ok {
				state, found := link["state"]
				if !found {
					state = ""
				}
				states[name] = state
			}
		}
		out["links"] = states
	}
	return out
}

type DirectoryOptions struct {
	Device  string `json:"device"`
	Compact bool   `json:"compact"`
}

// Directory projects a directory already filtered to the authenticated grant.
// Listing an ambiguous alias deliberately returns all live matches. It does not
// imply that any of them can be selected for a command.
func Directory(result Object, opts DirectoryOptions) (Object, error) {
	if opts.Device == "" && !opts.Compact {
		return result, nil
	}
	rows, ok := result["devices"].([]any)
	if !ok && result["devices"] != nil {
		return nil, errors.New("invalid station device list")
	}
	out := make([]any, 0, len(rows))
	prefix, alias, found := strings.Cut(opts.Device, ":")
	byAlias := found && strings.EqualFold(prefix, "port")
	var fold cases.Caser
	if byAlias {
		fold = cases.Fold()
		alias = fold.String(strings.TrimSpace(alias))
	}
	for _, item := range rows {
		row, ok := item.(Object)
		if !ok {
			continue
		}
		if byAlias {
			port, _ := row["by_path"].(string)
			name, _ := row["port_alias"].(string)
			if alias == "" || row["alive"] != true || port == "" || fold.String(name) != alias {
				continue
			}
		} else if opts.Device != "" && row["key"] != opts.Device && row["serial"] != opts.Device && row["connection_id"] != opts.Device {
			continue
		}
		if opts.Compact {
			row = compactDevice(row)
		}
		out = append(out, row)
	}
	projected := Object{"server_time": result["server_time"]}
	if opts.Compact {
		if degraded, ok := result["registry_degraded"].(bool); ok {
			projected["registry_degraded"] = degraded
		}
	} else {
		projected = make(Object, len(result))
		for k, v := range result {
			projected[k] = v
		}
	}
	projected["devices"] = out
	return projected, nil
}
