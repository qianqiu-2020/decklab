//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
)

type FlashObservation = flashObservation
type FlashQuery = flashObservationRequest
type FlashRow = flashObservationRow
type FlashReply = flashObservationReply
type FlashProbe = flashProbeRequest
type ProbeResult = flashProbeReply
type ControlDownload = controlDownloadRequest
type DownloadResult = controlDownloadReply
type WorkerCapacity = workerCapacity

func (r *LocalRegistry) Flash(ctx context.Context, q FlashQuery) (FlashReply, error) {
	return useLocal(ctx, r, q.Action == "snapshot", func(c context.Context, db *sql.Conn) (FlashReply, error) { return observeFlashRegistry(c, db, q) })
}
func (r *LocalRegistry) Probe(ctx context.Context, q FlashProbe) (ProbeResult, error) {
	return useLocal(ctx, r, q.Action != "holds" && q.Action != "sequence-match", func(c context.Context, db *sql.Conn) (ProbeResult, error) { return flashProbeJournal(c, db, q) })
}
func (r *LocalRegistry) Download(ctx context.Context, q ControlDownload) (DownloadResult, error) {
	return useLocal(ctx, r, true, func(c context.Context, db *sql.Conn) (DownloadResult, error) { return controlDownloadJournal(c, db, q) })
}

// Use exactly the selector that was hashed by previous collectors. Additional
// executor metadata must not change the identity of an attachment.
func ObserveUSB(candidate map[string]any) (FlashObservation, error) {
	var observed FlashObservation
	source, _ := candidate["device"].(map[string]any)
	filtered := map[string]any{"port_path": source["port_path"]}
	for _, key := range []string{"vendor_id", "product_id", "usb_address", "usb_serial"} {
		if v, ok := source[key]; ok && (key != "usb_serial" || v != nil && v != "") {
			filtered[key] = v
		}
	}
	raw, e := canonicalInput(filtered)
	if e != nil {
		return observed, &QueueFailure{502, "flashing discovery returned an invalid USB selector"}
	}
	observed.Selector = string(raw)
	observed.Mode, _ = candidate["mode"].(string)
	if observed.Mode == "" {
		observed.Mode = "unknown"
	}
	if b, e := json.Marshal(candidate["usb_link_speed"]); e == nil {
		if speed, e := strconv.Atoi(string(b)); e == nil && speed >= 1 && speed <= 6 {
			observed.LinkSpeed = &speed
		}
	}
	_, e = normalizeObservedFlashDevice(observed)
	return observed, e
}

var flashSerialPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{3,99}$`)

func StrongFlashSerial(candidate map[string]any) string {
	serial, _ := candidate["serial"].(string)
	id, _ := candidate["identity"].(map[string]any)
	source := candidate["serial_source"]
	if candidate["strong_serial"] != true || id["serialno"] != serial || !flashSerialPattern.MatchString(serial) ||
		source != "fastboot" && source != "eeprom" || source == "eeprom" && id["eeprom-serial"] != serial {
		return ""
	}
	return sequenceBoardSerial(serial)
}
