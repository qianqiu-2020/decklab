package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// downloadPorts is the single routing decision for a bound board without
// a live console. A re-enumeration hint is usable only after a live scan.
// A second distinct port is enough to refuse the operation. The returned
// port narrows the enumeration and is never proof of board identity.
func downloadPorts(ctx context.Context, db interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, serial string, liveScan bool) ([][]int, error) {
	rows, err := db.QueryContext(ctx, `WITH targets AS (
		SELECT coalesce(json_extract(document,'$.endpoint'),'') AS endpoint,
			coalesce(serial,'') AS board, coalesce(json_extract(document,'$.last_verified_serial'),'') AS hint,
			present FROM flash_targets WHERE coalesce(json_extract(document,'$.superseded_by'),'')=''
		)
		SELECT endpoint FROM targets WHERE typeof(endpoint)='text' AND length(endpoint) BETWEEN 3 AND 65
		GROUP BY endpoint
		HAVING max(board=?1 OR (?2 AND present=1 AND board='' AND hint=?1))
			AND NOT max(board NOT IN ('',?1) OR hint NOT IN ('',?1))
		ORDER BY endpoint`, serial, liveScan)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ports := [][]int{}
	for rows.Next() {
		var endpoint string
		if err := rows.Scan(&endpoint); err != nil {
			return nil, err
		}
		path, valid := parseDownloadPort(endpoint)
		if valid {
			ports = append(ports, path)
			if len(ports) == 2 {
				break
			}
		}
	}
	return ports, rows.Err()
}

func parseDownloadPort(endpoint string) ([]int, bool) {
	parts := strings.Split(endpoint, ".")
	if len(parts) < 2 || len(parts) > 16 {
		return nil, false
	}
	path := make([]int, len(parts))
	for i, part := range parts {
		hop, err := strconv.Atoi(part)
		if err != nil || strconv.Itoa(hop) != part || hop < 1 || hop > 65535 || i > 0 && hop > 255 {
			return nil, false
		}
		path[i] = hop
	}
	return path, true
}

// Recheck uniqueness in the transaction that prepares the command. A
// second route may have appeared since the page or MCP requested the plan.
func knownDownloadPort(ctx context.Context, tx *sql.Tx, serial, endpoint string) (bool, error) {
	ports, err := downloadPorts(ctx, tx, serial, true)
	if err != nil || len(ports) != 1 {
		return false, err
	}
	path, valid := parseDownloadPort(endpoint)
	return valid && slices.Equal(ports[0], path), nil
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

// usbOnlyDownloadReaderRequest is the deterministic request ID of the EEPROM
// child that belongs to one USB-only download. Go recomputes it, so a caller
// cannot attach a reader to another task's discarded candidate.
func usbOnlyDownloadReaderRequest(parent string) string {
	return "usb-download-eeprom-" + parent
}

// usbOnlyDownloadParent reports whether id is a task whose binding was
// prepared with usb_only. The identification batch and slot tasks never set
// that field, so the EEPROM admission keeps their branches unchanged.
func usbOnlyDownloadParent(ctx context.Context, tx *sql.Tx, id string) (bool, error) {
	var usbOnly bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks t JOIN flash_details d ON d.task_id=t.id
		WHERE t.id=? AND t.kind=? AND json_extract(d.document,'$.usb_only')=1)`, id, controlDownloadKind).Scan(&usbOnly)
	return usbOnly, err
}

type pendingUSBOnlyDownload struct {
	ID, ClientID, Serial string
	Binding              boardTaskBinding
}

// readUSBOnlyDownloadParent reads a running USB-only download that is waiting
// for its loader. The BootROM candidate must already be discarded: the child
// takes the known port only after the parent released it.
func readUSBOnlyDownloadParent(ctx context.Context, tx *sql.Tx, id string) (pendingUSBOnlyDownload, error) {
	parent := pendingUSBOnlyDownload{ID: id}
	var state, document string
	err := tx.QueryRowContext(ctx, `SELECT t.state,t.client_id,x.serial,d.document
		FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
		WHERE t.kind=? AND t.id=? AND t.actor='web' AND t.cancel_requested=0`, controlDownloadKind, id).
		Scan(&state, &parent.ClientID, &parent.Serial, &document)
	if errors.Is(err, sql.ErrNoRows) {
		return parent, controlDownloadStale
	}
	if err != nil {
		return parent, err
	}
	binding := &parent.Binding
	if state != "running" || json.Unmarshal([]byte(document), binding) != nil ||
		!binding.valid(parent.Serial, controlDownloadKind) || !binding.USBOnly || !binding.ResolveDownload ||
		binding.ControlCleanupFailed || binding.Download == nil {
		return parent, controlDownloadStale
	}
	download := binding.Download
	if !download.USBOnly || download.IssuedAt == 0 || download.Candidate != nil || download.Published || download.Stopped {
		return parent, controlDownloadStale
	}
	return parent, nil
}

// prepareUSBOnlyDownloadEEPROM admits the USB-only parent's EEPROM child. The
// parent keeps board:<serial>; the child only reserves the discarded BootROM
// target and the known port while it loads the RAM loader and reads the
// EEPROM. An older owner does not know this branch, so the collector checks
// the usb_only_download capability before it starts the parent at all.
func prepareUSBOnlyDownloadEEPROM(ctx context.Context, tx *sql.Tx, req flashPrepareRequest) error {
	parent, err := readUSBOnlyDownloadParent(ctx, tx, req.ParentTaskID)
	if err != nil {
		return err
	}
	if parent.ClientID != req.ClientID || req.RequestID != usbOnlyDownloadReaderRequest(parent.ID) {
		return controlDownloadStale
	}
	download := parent.Binding.Download
	if download.Reader != "" {
		return controlDownloadStale
	}
	discarded := false
	for _, attachment := range download.Baseline {
		if attachment.TargetID == req.TargetID && attachment.Generation == req.Generation {
			discarded = true
			break
		}
	}
	if !discarded {
		return controlDownloadStale
	}
	row, _, endpoint, _, err := readFlashEEPROMTarget(ctx, tx, req.TargetID)
	if err != nil || row.Generation != req.Generation || endpoint != download.KnownPort {
		return controlDownloadStale
	}
	download.Reader = req.TaskID
	if err := saveControlDownload(ctx, tx, parent.ID, *download); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.usb_download.reader',?) WHERE id=?`,
		req.TaskID, parent.ID)
	return err
}

// finishUSBOnlyDownloadEEPROM verifies the child's serial against the parent's
// board in the parent transaction. A mismatch fails the child read rather
// than letting the parent publish a loader that belongs to another board.
func finishUSBOnlyDownloadEEPROM(ctx context.Context, tx *sql.Tx, d flashEEPROMBinding, serial string) error {
	parent, err := readUSBOnlyDownloadParent(ctx, tx, d.Parent)
	if err != nil {
		return err
	}
	download := parent.Binding.Download
	if download.Reader != d.Attempt {
		return controlDownloadStale
	}
	if serial != parent.Serial {
		return controlDownloadIdentity
	}
	download.Reader = ""
	if err := saveControlDownload(ctx, tx, parent.ID, *download); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE tasks SET result=json_set(result,'$.usb_download.serial',?) WHERE id=?`,
		serial, parent.ID)
	return err
}
