//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"decklab/mcp-gateway/internal/strictjson"
)

type flashRow = stationtask.FlashRow
type flashScan struct {
	mu      sync.Mutex
	pending *enumeration
}
type enumeration struct {
	done chan struct{}
	rows []flashRow
	err  error
}

// Only errors from reading the executor's inventory can fall back to
// retained tasks. A failed snapshot write may already have taken effect.
type inventoryReadError struct{ *stationtask.QueueFailure }

func (e *inventoryReadError) Unwrap() error { return e.QueueFailure }

func inventoryFailure(err error) error {
	if f, ok := err.(*stationtask.QueueFailure); ok && (f.Status == 502 || f.Status == 503 || f.Status == 504) {
		return &inventoryReadError{f}
	}
	return err
}

func flashError(err error) error {
	if err == nil {
		return nil
	}
	var failure *stationflash.Failure
	if errors.As(err, &failure) {
		return problem(failure.Status, failure.Message)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return problem(504, "flashing executor timed out")
	}
	if errors.Is(err, context.Canceled) {
		return problem(409, "task cancelled")
	}
	return problem(503, "bundled flashing executor is unavailable")
}

func (s *Station) usbDevices(ctx context.Context, selected object, nonce string) ([]object, error) {
	if s.degrading() {
		return nil, stationtask.ErrRegistryLost
	}
	if s.config.Flash == nil {
		return nil, problem(503, "bundled flashing executor is unavailable")
	}
	request := object{"version": 1, "probe": selected != nil}
	timeout := 10 * time.Second
	if selected != nil {
		request["device"] = selected
		if nonce != "" {
			request["link_token"] = nonce
		}
		timeout *= 2
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result, e := s.config.Flash(ctx, "discover", request, nil)
	if e != nil {
		var f *stationflash.Failure
		if errors.As(e, &f) && f.CleanupUnknown {
			return nil, f
		}
		return nil, flashError(e)
	}
	devices, ok := result["devices"].([]any)
	if !ok || len(devices) > 128 {
		return nil, problem(502, "flashing discovery returned an invalid device list")
	}
	list := make([]object, len(devices))
	for i, v := range devices {
		if list[i], ok = v.(object); !ok {
			return nil, problem(502, "flashing discovery returned an invalid device")
		}
	}
	return list, ctx.Err()
}

func serialOf(row flashRow) string {
	if row.Serial == nil {
		return ""
	}
	return *row.Serial
}
func usbDoc(row flashRow) (object, error) {
	raw, e := strictjson.Decode(row.Document)
	doc, ok := raw.(object)
	if e != nil || !ok || child(doc, "device") == nil {
		return nil, problem(409, "invalid stored flash target")
	}
	return doc, nil
}

func (s *Station) getFlash(ctx context.Context, id string, gen *string) (flashRow, error) {
	q, e := s.registry.Flash(ctx, stationtask.FlashQuery{Action: "get", TargetID: id, Generation: gen, RequirePresent: true})
	if e != nil {
		return flashRow{}, e
	}
	return *q.Target, nil
}

// Coalesce overlapping directory requests. A task requiring a scan after a
// physical transition always waits out an older scan and takes a fresh one.
func (s *Station) scanFlash(ctx context.Context, fresh bool) ([]flashRow, error) {
	for {
		if e := ctx.Err(); e != nil {
			return nil, e
		}
		s.usb.mu.Lock()
		call := s.usb.pending
		if call == nil {
			call = &enumeration{done: make(chan struct{})}
			s.usb.pending = call
			s.usb.mu.Unlock()
			call.rows, call.err = s.enumerate(ctx)
			s.usb.mu.Lock()
			s.usb.pending = nil
			close(call.done)
			s.usb.mu.Unlock()
			if e, ok := call.err.(*inventoryReadError); fresh && ok {
				return nil, e.Unwrap()
			}
			return call.rows, call.err
		}
		s.usb.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-call.done:
			if !fresh && !errors.Is(call.err, context.Canceled) {
				return call.rows, call.err
			}
		}
	}
}

func (s *Station) enumerate(ctx context.Context) ([]flashRow, error) {
	devices, e := s.usbDevices(ctx, nil, "")
	if e != nil {
		return nil, inventoryFailure(e)
	}
	list := make([]stationtask.FlashObservation, len(devices))
	for i, c := range devices {
		if list[i], e = stationtask.ObserveUSB(c); e != nil {
			return nil, inventoryFailure(e)
		}
	}
	if s.degrading() {
		return nil, stationtask.ErrRegistryLost
	}
	reply, e := s.registry.Flash(ctx, stationtask.FlashQuery{Action: "snapshot", Observed: list})
	if e != nil {
		return nil, e
	}
	ids := *reply.Seen
	slices.Sort(ids)
	rows := make([]flashRow, 0, len(ids))
	for _, id := range ids {
		row, e := s.getFlash(ctx, id, nil)
		if e != nil {
			return nil, e
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s *Station) boardLabel(sn string) string {
	s.mu.RLock()
	b := s.boards[sn]
	s.mu.RUnlock()
	if b == nil {
		return ""
	}
	return b.name()
}

func serialProof(row flashRow, doc object, current bool) object {
	serial := serialOf(row)
	proof := child(doc, "serial_evidence")
	if serial != "" && proof["serial"] == serial && proof["target_generation"] == row.Generation {
		if proof["source"] == "board-binding" && proof["verified"] == false {
			return proof
		}
		if current && (doc["mode"] == "loader" || doc["mode"] == "fastboot") && proof["verified"] == true {
			switch proof["source"] {
			case "eeprom", "fastboot-serialno", "usb-descriptor":
				return proof
			}
		}
	}
	source := "none"
	if serial != "" {
		source = "board-binding"
	}
	return object{"serial": serial, "source": source, "verified": false, "attachment_proof": "none"}
}

func (s *Station) presentFlash(row flashRow, doc object) object {
	mode := text(doc, "mode")
	if mode == "" {
		mode = text(doc, "scan_mode")
	}
	if mode == "" {
		mode = "unknown"
	}
	label := text(doc, "label")
	if label == "" {
		label = "USB " + text(doc, "endpoint")
	}
	id := child(doc, "identity")
	if id == nil {
		id = object{}
	}
	item := object{"id": row.ID, "target_id": row.ID, "generation": row.Generation, "target_generation": row.Generation,
		"serial": serialOf(row), "label": label, "serial_evidence": serialProof(row, doc, row.Present),
		"mode": mode, "usb": doc["device"], "usb_link_speed": nil, "present": row.Present, "supported": doc["supported"] == true,
		"reason": text(doc, "reason"), "diagnostic": text(doc, "diagnostic"), "chip": text(doc, "chip"), "identity": id, "console_link": nil}
	if row.Present {
		item["usb_link_speed"] = doc["usb_link_speed"]
	}
	if link := child(doc, "uart_link"); link != nil {
		public := object{"state": text(link, "state"), "reason": text(link, "reason")}
		for _, p := range []string{"", "usb_"} {
			if serial := text(link, p+"serial"); serial != "" {
				public[p+"serial"], public[p+"label"] = serial, s.boardLabel(serial)
			}
		}
		item["console_link"] = public
	}
	return item
}

func (s *Station) flashFeatures(ctx context.Context) map[string]bool {
	if s.config.FlashFlags != nil && s.config.Flash != nil {
		return s.config.FlashFlags(ctx)
	}
	return nil
}

func flashOptions(r request, t object, features map[string]bool) {
	usb := child(t, "usb")
	known := text(t, "serial") != ""
	present := t["present"] == true && usb["usb_address"] != nil
	eeprom := r.canReadEEPROM(text(t, "serial"), child(t, "serial_evidence"), child(t, "console_link")) && present && usb["vendor_id"] == json.Number("13852") && (features["eeprom_identity"] || features["eeprom_identity_read"])
	t["eeprom_identity_supported"], t["eeprom_identity_write_supported"] = eeprom, r.owner && eeprom && features["eeprom_identity"]
	t["custom_fastboot_sequence"] = (r.owner || r.flashMaintainer && known) && present && features["custom_fastboot_sequence"] && usb["vendor_id"] != nil && usb["product_id"] != nil
	t["stream_flash_extended"], t["k3_usb_speed_supported"] = features["stream_flash_v2"], features["k3_usb_speed"]
}

// The two addresses of a USB socket are hints for choosing which target to
// inspect first. Neither an address nor a former serial establishes identity.
func discoveryHints(item, doc object, ports func(string) ([][]int, error)) {
	if item["present"] != true || text(item, "serial") != "" || item["eeprom_identity_supported"] != true {
		return
	}
	if serial := text(doc, "last_verified_serial"); serial != "" {
		item["last_verified_serial"] = serial
	}
	if path := usbFlashPath(child(item, "usb")); path != "" {
		if pair, err := ports(path); err == nil && len(pair) == 2 {
			item["usb_companion_path"] = pair[1]
		}
	}
}

func (s *Station) discoverFlash(r request) (object, error) {
	if r.connection != "" {
		return nil, problem(403, "USB inspection requires board access")
	}
	var rows []flashRow
	var e error
	result := object{"available": s.config.Flash != nil}
	if s.config.Flash != nil {
		rows, e = s.scanFlash(r.ctx, false)
		if e != nil {
			if _, ok := e.(*inventoryReadError); !ok || !r.owner || r.ctx.Err() != nil || s.degrading() {
				return nil, e
			}
			result["available"] = false
			result["reason"] = "USB discovery is unavailable; retained tasks can still be managed"
		}
	} else {
		result["reason"] = "bundled flashing executor is unavailable"
	}
	old, err := s.registry.Flash(r.ctx, stationtask.FlashQuery{Action: "recoverable"})
	if err != nil {
		return nil, err
	}
	if e != nil && (old.Targets == nil || len(*old.Targets) == 0 || s.degrading()) {
		return nil, e
	}
	var features map[string]bool
	if e == nil {
		features = s.flashFeatures(r.ctx)
	}
	targets := []object{}
	seen := map[string]bool{}
	for i, group := range [][]flashRow{rows, *old.Targets} {
		for _, row := range group {
			if seen[row.ID] {
				continue
			}
			seen[row.ID] = true
			if i == 1 {
				row.Present = false
			}
			doc, e := usbDoc(row)
			if e != nil {
				return nil, e
			}
			item := s.presentFlash(row, doc)
			flashOptions(r, item, features)
			if !row.Present {
				item["supported"], item["reason"] = false, "USB device is offline or unverified; an active or recovery task remains"
			} else {
				discoveryHints(item, doc, stationuart.DownloadPorts)
			}
			targets = append(targets, item)
		}
	}
	result["targets"] = targets
	return result, nil
}
