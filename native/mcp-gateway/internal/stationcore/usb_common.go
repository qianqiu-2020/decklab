//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"context"
	"encoding/json"
	"runtime"
	"strings"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationusb"
)

// Presence is display evidence only. This lookup never starts an active
// flash scan or changes which target a task can use.
type usbPresence struct {
	Path                 string
	Verified             bool
	Selector             object
	Mode                 string
	Seen                 float64
	Connection           string
	Evidence             object
	SpeedMbps            float64
	Ambiguous, Connected bool
}

func usbFlashPath(selector object) string {
	raw, _ := selector["port_path"].([]any)
	if len(raw) < 2 || len(raw) > 16 {
		return ""
	}
	fields := make([]string, len(raw))
	for i, p := range raw {
		n, ok := p.(json.Number)
		value, e := n.Int64()
		if !ok || e != nil || value < 1 || value > 65535 {
			return ""
		}
		fields[i] = n.String()
	}
	return fields[0] + "-" + strings.Join(fields[1:], ".")
}

func (s *Station) usbFlashPresence(ctx context.Context) map[string]usbPresence {
	return s.flashPresence(ctx, nil)
}

func (s *Station) flashPresence(ctx context.Context, snap *usbSnapshot) map[string]usbPresence {
	if s.registry == nil {
		return nil
	}
	reply, e := s.registry.Flash(ctx, stationtask.FlashQuery{Action: "presence"})
	if e != nil || reply.Targets == nil {
		return nil
	}
	var device func(string) (stationusb.Instance, float64)
	if snap != nil {
		device = snap.inspect
	} else if runtime.GOOS == "linux" {
		device = stationusb.Device
	}
	result := snap.observations(*reply.Targets, epoch(), device)
	for serial, p := range result {
		if !p.Verified || p.Connection == "" {
			continue
		}
		// A UART-only proof belongs to a particular connection. A board can
		// go offline during download, but a retired or replaced connection
		// must never lend its proof to a new attachment.
		known, err := s.registry.DisplayIdentity(ctx, serial, p.Connection)
		v, viewErr := s.selectView("", serial, "")
		if err != nil || !known || viewErr != nil || v.live() && v.connection() != p.Connection {
			p.Verified = false
			p.SpeedMbps = 0
			result[serial] = p
		}
	}
	return result
}

func usbObservations(rows []flashRow, now float64, device func(string) (stationusb.Instance, float64)) map[string]usbPresence {
	return (*usbSnapshot)(nil).observations(rows, now, device)
}

func (snap *usbSnapshot) observations(rows []flashRow, now float64, device func(string) (stationusb.Instance, float64)) map[string]usbPresence {
	out := map[string]usbPresence{}
	for _, row := range rows {
		doc, e := usbDoc(row)
		if e != nil || text(doc, "superseded_by") != "" {
			continue
		}
		serial := serialOf(row)
		link := child(doc, "uart_link")
		if link["state"] == "linked" && serial == "" {
			serial = text(link, "serial")
		}
		if serial == "" || link["state"] == "ambiguous" || link["state"] == "mismatch" {
			continue
		}
		selector := child(doc, "device")
		path := usbFlashPath(selector)
		connected := row.Present && row.Seen <= now && now-row.Seen <= 15
		p := usbPresence{Path: path, Mode: cmp.Or(text(doc, "mode"), text(doc, "scan_mode"), "unknown"), Seen: row.Seen, Selector: selector, Connected: connected, Verified: connected}
		if snap != nil && (!snap.matchSession(path, text(selector, "usb_instance")) || device == nil) {
			p.Verified = false
		}
		if p.Verified && device != nil && path != "" {
			generation, speed := device(path)
			p.Verified = generation.Known()
			for k, v := range map[string]uint64{"usb_address": generation.Address, "vendor_id": generation.Vendor, "product_id": generation.Product} {
				if _, ok := selector[k]; (ok || snap != nil) && usbNumber(selector, k) != int(v) {
					p.Verified = false
				}
			}
			if p.Verified {
				p.SpeedMbps = speed
			}
		}
		if p.Verified && serialOf(row) == "" {
			p.Connection = text(link, "connection_id")
			if p.Connection == "" {
				p.Verified = false
				p.SpeedMbps = 0
			}
		}
		p.Evidence = serialProof(row, doc, p.Verified)
		old, exists := out[serial]
		switch {
		case old.Ambiguous:
			continue
		case old.Verified && p.Verified:
			out[serial] = usbPresence{Ambiguous: true, Connected: true, Seen: max(old.Seen, p.Seen), Mode: old.Mode}
		case !exists || p.Verified && !old.Verified || p.Verified == old.Verified && p.Seen > old.Seen:
			out[serial] = p
		}
	}
	return out
}

func usbBinding(snapshot object, kind, state string) object {
	row := object{"kind": kind, "state": state, "key": snapshot["key"], "label": snapshot["label"], "serial": snapshot["serial"]}
	if snapshot["management_mode"] == "port" {
		row["management_mode"], row["connection_id"] = "port", snapshot["connection_id"]
	}
	if kind == "serial" {
		row["device"] = snapshot["dev"]
		if label := text(snapshot, "attachment_label"); label != "" {
			row["label"] = label
		}
	}
	return row
}
