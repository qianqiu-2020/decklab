package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
)

// knownDownloadPort reports whether endpoint is the flashing port last
// verified for serial. The attachment is "known" when the current flash_targets
// row for that endpoint either names serial directly, or carries
// last_verified_serial = serial (a re-enumeration hint after the board
// moved to BootROM). A row that names a different board after a switch or
// rotation is not a known port for serial.
//
// The known port only narrows candidates of a USB-only download; it is
// never accepted as identity proof.
func knownDownloadPort(ctx context.Context, tx *sql.Tx, serial, endpoint string) (bool, error) {
	var mine, other bool
	err := tx.QueryRowContext(ctx, `SELECT
		coalesce(max(f.serial=?1 OR (coalesce(f.serial,'')='' AND json_extract(f.document,'$.last_verified_serial')=?1)),0),
		coalesce(max((coalesce(f.serial,'') NOT IN ('',?1))
			OR (coalesce(json_extract(f.document,'$.last_verified_serial'),'') NOT IN ('',?1))),0)
		FROM flash_targets f WHERE json_extract(f.document,'$.endpoint')=?2
		AND coalesce(json_extract(f.document,'$.superseded_by'),'')=''`, serial, endpoint).Scan(&mine, &other)
	return mine && !other, err
}

var controlDownloadUnknownPort = &QueueFailure{409, "USB-only download needs a flashing port verified for this board"}

// prepareUSBOnlyDownload records the baseline of a USB-only controlled
// download. The known port filters new enumerations but no flash-usb:local:
// hold is taken here, so a child EEPROM task that boots a RAM loader from
// BootROM can claim the port when it needs it.
func prepareUSBOnlyDownload(ctx context.Context, tx *sql.Tx, req controlDownloadRequest, serial string) error {
	if len(req.Ports) != 1 {
		return controlDownloadInvalid
	}
	selector, err := json.Marshal(map[string][]int{"port_path": req.Ports[0]})
	if err != nil {
		return err
	}
	observation, err := normalizeObservedFlashDevice(flashObservation{Selector: string(selector)})
	if err != nil {
		return controlDownloadInvalid
	}
	known, err := knownDownloadPort(ctx, tx, serial, observation.Endpoint)
	if err != nil {
		return err
	}
	if !known {
		return controlDownloadUnknownPort
	}
	if err := flashEndpointAvailable(ctx, tx, observation.Endpoint, req.TaskID); err != nil {
		if errors.Is(err, flashPrepareBusy) {
			return controlDownloadHeld
		}
		return err
	}
	baseline, err := controlDownloadBaseline(ctx, tx, serial, []string{observation.Endpoint})
	if err != nil {
		return err
	}
	// The receipt names the known port from the start, so a reviewer can
	// tell a candidate filter miss from a failed identity proof.
	if _, err := tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.usb_only',json('true'),'$.known_port',?)
		WHERE id=?`, observation.Endpoint, req.TaskID); err != nil {
		return err
	}
	return saveControlDownload(ctx, tx, req.TaskID, controlDownloadBinding{
		Ports:     []string{},
		Baseline:  baseline,
		USBOnly:   true,
		KnownPort: observation.Endpoint,
	})
}

// validateUSBOnlyBoard checks that the board is registered and has no identity
// conflicts. This replaces the console connection check used by a normal
// controlled download, whose board may have no online serial port.
func validateUSBOnlyBoard(ctx context.Context, tx *sql.Tx, serial string) error {
	return validateControlAttachment(ctx, tx, serial, "", true)
}
