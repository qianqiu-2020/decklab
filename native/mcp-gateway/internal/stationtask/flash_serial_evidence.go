package stationtask

import (
	"encoding/json"
	"strings"
)

// The attachment can be known even if its serial was never read. Only pass
// fresh probe output here, never the identity in a saved target document.
type serialEvidence struct {
	Generation  string            `json:"target_generation"`
	Serial      string            `json:"serial"`
	Source      string            `json:"source"`
	Verified    bool              `json:"verified"`
	Proof       string            `json:"attachment_proof"`
	BoardSource string            `json:"board_source,omitempty"`
	Previous    string            `json:"previous_source,omitempty"`
	Checks      map[string]string `json:"checks"`
}

func observedSerial(serial, generation string, probe flashPreviewTarget, held, allowDescriptor bool) *serialEvidence {
	e := &serialEvidence{Serial: serial, Generation: generation, Source: "none", Proof: "none", Checks: map[string]string{
		"fastboot_serialno": "unknown", "eeprom": "unknown", "usb_descriptor": "unknown",
	}}
	if held {
		e.Proof = "port-hold"
	}
	if serial == "" {
		return e
	}
	e.Source = "board-binding"
	if (probe.Mode != "loader" && probe.Mode != "fastboot") || sequenceBoardSerial(serial) == "" {
		return e
	}
	reported, eeprom := sequenceBoardSerial(probe.Identity.Serial), sequenceBoardSerial(probe.Identity.EEPROM)
	if reported != "" && reported != serial || eeprom != "" && eeprom != serial {
		return e
	}
	if probe.Identity.Serial == serial {
		e.Source, e.Checks["fastboot_serialno"] = "fastboot-serialno", "matched"
	}
	if probe.Identity.EEPROM == serial {
		e.Source, e.Checks["eeprom"] = "eeprom", "matched"
	}
	if allowDescriptor && descriptorMatches(probe, serial) {
		e.Checks["usb_descriptor"] = "matched"
		if e.Source == "board-binding" {
			e.Source = "usb-descriptor"
		}
	}
	if e.Source != "board-binding" {
		e.Verified, e.Proof = true, e.Source
	}
	return e
}

func descriptorMatches(probe flashPreviewTarget, serial string) bool {
	var device flashUSBSelector
	return json.Unmarshal(probe.Device, &device) == nil && device.USBSerial != nil && *device.USBSerial != "" && strings.EqualFold(*device.USBSerial, serial)
}

// A later operation inherits a binding, not a new hardware reading.
func selectedSerial(serial string, row flashObservationRow) *serialEvidence {
	e := observedSerial(serial, row.Generation, flashPreviewTarget{}, false, false)
	var saved struct {
		Evidence *serialEvidence `json:"serial_evidence"`
		Mode     string          `json:"mode"`
	}
	if serial != "" && json.Unmarshal(row.Document, &saved) == nil && saved.Evidence != nil &&
		saved.Evidence.Serial == serial && saved.Evidence.Generation == row.Generation {
		previous := saved.Evidence
		if previous.Source == "board-binding" {
			e.BoardSource = previous.BoardSource
			e.Previous = previous.Previous
			if previous.Proof == "port-hold" {
				e.Proof = previous.Proof
			}
		} else if (saved.Mode == "loader" || saved.Mode == "fastboot") && previous.Verified {
			switch previous.Source {
			case "eeprom", "fastboot-serialno", "usb-descriptor":
				e.Previous = previous.Source
			}
		}
	}
	return e
}
