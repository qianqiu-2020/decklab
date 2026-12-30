//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"unicode"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

// Missing evidence can be retried on a different enumeration only. A
// positive mismatch is an immediate stop, even at the expected USB port.
type unverified struct{ error }

func (e unverified) Unwrap() error   { return e.error }
func missingUSB(reason string) error { return unverified{problem(409, reason)} }

type probeExpectation struct {
	board      string
	console    string
	descriptor string
	unbound    bool
}
type probeFacts struct {
	doc      object
	strong   string
	selector string
}

func (s *Station) inspectUSB(ctx context.Context, row flashRow, want probeExpectation) (probeFacts, error) {
	doc, e := usbDoc(row)
	if e != nil {
		return probeFacts{}, e
	}
	selected, e := stationtask.ObserveUSB(doc)
	if e != nil {
		return probeFacts{}, e
	}
	nonce := randomID()[:16]
	p := s.echo.begin(nonce)
	defer s.echo.cancel(p)
	devices, e := s.usbDevices(ctx, child(doc, "device"), nonce)
	if e != nil {
		return probeFacts{}, e
	}
	if len(devices) == 0 {
		return probeFacts{}, missingUSB("selected USB flash target is missing or ambiguous")
	}
	if len(devices) != 1 {
		return probeFacts{}, problem(409, "selected USB flash target is missing or ambiguous")
	}
	c := devices[0]
	current, e := stationtask.ObserveUSB(c)
	if e != nil {
		return probeFacts{}, e
	}
	if selected.Selector != current.Selector {
		return probeFacts{}, missingUSB("USB connection changed during capability detection")
	}
	facts := probeFacts{doc: doc, selector: current.Selector, strong: stationtask.StrongFlashSerial(c)}
	expected := serialOf(row)
	if want.unbound {
		expected = facts.strong
	} else if want.board != "" {
		expected = want.board
	}
	identity := object{}
	if v, found := c["identity"]; found {
		raw, ok := v.(object)
		if !ok {
			return probeFacts{}, problem(502, "flashing discovery returned invalid identity metadata")
		}
		maps.Copy(identity, raw)
	}
	preparable := c["preparable"] == true || c["can_prepare_from_image"] == true
	rom := current.Mode == "bootrom" && preparable
	proof := child(doc, "serial_evidence")
	held := expected != "" && serialOf(row) == expected && doc["mode"] == "bootrom" && text(proof, "previous_source") == ""
	if rom {
		switch strings.ToLower(strings.TrimSpace(text(identity, "eeprom-serial"))) {
		case "unknown", "unknow":
			delete(identity, "eeprom-serial")
		}
	}
	const mismatch = "USB probe did not verify the selected board serial"
	eeprom := identity["eeprom-serial"]
	if want.unbound && c["strong_serial"] == true && text(identity, "serialno") != "" && text(identity, "eeprom-serial") != "" && identity["serialno"] != identity["eeprom-serial"] {
		return probeFacts{}, problem(409, mismatch)
	}
	if facts.strong != "" && facts.strong != expected || expected != "" && eeprom != nil && eeprom != "" && eeprom != expected {
		return probeFacts{}, problem(409, mismatch)
	}
	if facts.strong != expected && !(rom && (want.board != "" || held)) || want.board != "" && !rom && eeprom != expected {
		if expected == "" || !strings.EqualFold(want.descriptor, expected) {
			return probeFacts{}, missingUSB(mismatch)
		}
	}
	profile := child(c, "profile")
	if c["profile"] != nil && !stationflash.ValidProfile(profile) {
		return probeFacts{}, problem(502, "flashing discovery returned an invalid board profile")
	}
	// An older echo is not evidence for a later probe on the same path.
	delete(doc, "uart_link")
	var link object
	if c["link_sent"] == true {
		link, e = s.finishEcho(ctx, p, expected)
		if e != nil {
			return probeFacts{}, e
		}
		if link != nil {
			switch link["state"] {
			case "mismatch":
				return probeFacts{}, problem(409, stationflash.ConsoleMismatch)
			case "ambiguous":
				return probeFacts{}, problem(409, stationflash.ConsoleAmbiguous)
			case "pending-bind":
				if !want.unbound {
					return probeFacts{}, problem(409, stationflash.ConsoleUnverified)
				}
			}
			doc["uart_link"] = link
		}
	}
	if want.console != "" {
		const detail = "下载设备没有在原板当前串口连接上返回唯一匹配的识别回显"
		if link == nil {
			return probeFacts{}, missingUSB(detail)
		}
		if link["state"] != "linked" || link["serial"] != expected || link["connection_id"] != want.console {
			return probeFacts{}, problem(409, detail)
		}
	}
	diagnostic := text(c, "diagnostic")
	if v, ok := c["diagnostic"]; ok && v != nil && v != diagnostic {
		return probeFacts{}, problem(502, "flashing discovery returned an invalid diagnostic")
	}
	diagnostic = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, diagnostic)
	label := s.boardLabel(expected)
	if label == "" {
		label = text(identity, "product")
		if label == "" {
			label = text(c, "chip")
		}
		if label == "" {
			label = "USB"
		}
		label += " · " + text(doc, "endpoint")
	}
	modes, _ := c["modes"].([]any)
	if modes == nil {
		modes = []any{}
	}
	delete(doc, "scan_mode")
	maps.Copy(doc, object{"label": label, "identity": identity, "mode": current.Mode, "usb_link_speed": current.LinkSpeed, "chip": text(c, "chip"),
		"profile": profile, "inspection": c["inspection"], "modes": modes, "supported": c["supported"] == true && profile != nil,
		"reason": clipped(text(c, "reason"), 512), "diagnostic": clipped(strings.TrimSpace(diagnostic), 512), "preparable": preparable})
	if _, ok := child(doc, "device")["usb_address"]; !ok {
		doc["supported"], doc["reason"] = false, "USB connection generation is unavailable; reconnect and detect again"
	}
	if _, e := facts.encode(); e != nil {
		return probeFacts{}, e
	}
	return facts, ctx.Err()
}

func (p probeFacts) encode() (json.RawMessage, error) {
	raw, e := json.Marshal(p.doc)
	if e != nil || len(raw) > 768<<10 {
		return nil, problem(502, "USB capability record is too large")
	}
	return raw, nil
}

func confirmedCleanup(e error) bool {
	var f *stationflash.Failure
	return !errors.As(e, &f) || !f.CleanupUnknown
}
