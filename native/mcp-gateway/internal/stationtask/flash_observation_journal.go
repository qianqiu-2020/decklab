package stationtask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/strictjson"
)

const maxFlashObservations = 128

type flashObservation struct {
	Selector  string `json:"selector"`
	Mode      string `json:"mode"`
	LinkSpeed *int   `json:"link_speed"`
}

type flashUSBSelector struct {
	PortPath    []int   `json:"port_path"`
	VendorID    *int    `json:"vendor_id"`
	ProductID   *int    `json:"product_id"`
	USBAddress  *int    `json:"usb_address"`
	USBSerial   *string `json:"usb_serial"`
	USBInstance string  `json:"usb_instance,omitempty"`
}

type flashObservationRequest struct {
	Action         string             `json:"action"`
	Observed       []flashObservation `json:"observed"`
	TargetID       string             `json:"target_id"`
	Generation     *string            `json:"generation"`
	RequirePresent bool               `json:"require_present"`
	BoardSerial    string             `json:"board_serial,omitempty"`
	LiveScan       bool               `json:"live_scan,omitempty"`
}

type flashObservationRow struct {
	ID         string          `json:"id"`
	Generation string          `json:"generation"`
	Serial     *string         `json:"serial"`
	Document   json.RawMessage `json:"document"`
	Seen       float64         `json:"seen"`
	Present    bool            `json:"present"`
}

type flashObservationReply struct {
	DownloadPorts *[][]int               `json:"download_ports,omitempty"`
	Seen          *[]string              `json:"seen,omitempty"`
	Target        *flashObservationRow   `json:"target,omitempty"`
	Targets       *[]flashObservationRow `json:"targets,omitempty"`
}

const flashObservedColumns = "f.id,f.generation,f.serial,f.document,f.seen,f.present"

func (row *flashObservationRow) scan(source interface{ Scan(...any) error }) error {
	var encoded string
	if err := source.Scan(&row.ID, &row.Generation, &row.Serial, &encoded, &row.Seen, &row.Present); err != nil {
		return err
	}
	row.Document = json.RawMessage(encoded)
	if !json.Valid(row.Document) {
		return errors.New("invalid stored flash target metadata")
	}
	return nil
}

func normalizeObservedFlashDevice(found flashObservation) (stationflash.Observation, error) {
	invalid := &QueueFailure{502, "flashing discovery returned an invalid USB selector"}
	if len(found.Selector) > 2048 || len(found.Mode) > 80 ||
		(found.LinkSpeed != nil && (*found.LinkSpeed < 1 || *found.LinkSpeed > 6)) {
		return stationflash.Observation{}, invalid
	}
	raw, err := strictjson.Decode([]byte(found.Selector))
	fields, ok := raw.(map[string]any)
	if err != nil || !ok {
		return stationflash.Observation{}, invalid
	}
	decoder := json.NewDecoder(strings.NewReader(found.Selector))
	decoder.DisallowUnknownFields()
	var usb flashUSBSelector
	if decoder.Decode(&usb) != nil || len(usb.PortPath) < 2 || len(usb.PortPath) > 16 {
		return stationflash.Observation{}, invalid
	}
	parts := make([]string, len(usb.PortPath))
	for index, hop := range usb.PortPath {
		if hop < 1 || (index == 0 && hop > 65535) || (index > 0 && hop > 255) {
			return stationflash.Observation{}, invalid
		}
		parts[index] = strconv.Itoa(hop)
	}
	for _, field := range []struct {
		name  string
		value *int
		upper int
	}{
		{"vendor_id", usb.VendorID, 65535},
		{"product_id", usb.ProductID, 65535},
		{"usb_address", usb.USBAddress, 127},
	} {
		if _, exists := fields[field.name]; exists && (field.value == nil || *field.value < 1 || *field.value > field.upper) {
			return stationflash.Observation{}, invalid
		}
	}
	if _, exists := fields["usb_serial"]; exists && (usb.USBSerial == nil || *usb.USBSerial == "" ||
		len(*usb.USBSerial) > 128 || strings.ContainsFunc(*usb.USBSerial, func(char rune) bool { return char < 32 })) {
		return stationflash.Observation{}, invalid
	}
	if _, exists := fields["usb_instance"]; exists {
		if usb.USBAddress == nil || len(usb.USBInstance) != 16 || usb.USBInstance == "0000000000000000" ||
			strings.Trim(usb.USBInstance, "0123456789abcdef") != "" {
			return stationflash.Observation{}, invalid
		}
	}
	// Hash the connector's exact legacy canonical JSON bytes. Re-encoding
	// them in Go can change the fingerprint for a Unicode USB serial.
	fingerprint := sha256.Sum256([]byte(found.Selector))
	return stationflash.Observation{
		Endpoint: strings.Join(parts, "."), Fingerprint: hex.EncodeToString(fingerprint[:]),
	}, nil
}

func existingFlashesForSnapshot(ctx context.Context, tx *sql.Tx, endpoints []any) (
	map[string]flashObservationRow, []stationflash.StoredTarget, error) {
	rowsByPort := make(map[string]flashObservationRow, len(endpoints))
	stored := make([]stationflash.StoredTarget, 0, len(endpoints))
	if len(endpoints) == 0 {
		return rowsByPort, stored, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(endpoints)), ",")
	rows, err := tx.QueryContext(ctx, "SELECT "+flashObservedColumns+
		" FROM flash_targets f WHERE json_extract(f.document,'$.endpoint') IN ("+placeholders+") ORDER BY f.rowid", endpoints...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var row flashObservationRow
		if err := row.scan(rows); err != nil {
			return nil, nil, err
		}
		var attachment struct {
			stationflash.Observation
			SupersededBy string `json:"superseded_by"`
		}
		if err := json.Unmarshal(row.Document, &attachment); err != nil {
			return nil, nil, err
		}
		if _, exists := rowsByPort[attachment.Endpoint]; exists || attachment.SupersededBy != "" {
			continue
		}
		rowsByPort[attachment.Endpoint] = row
		stored = append(stored, stationflash.StoredTarget{Observation: attachment.Observation,
			ID: row.ID, Generation: row.Generation, Present: row.Present})
	}
	return rowsByPort, stored, rows.Err()
}

func flashSnapshotDocument(candidate flashObservation, found stationflash.Observation, old flashObservationRow, reuse bool) ([]byte, error) {
	document := map[string]any{}
	var previous map[string]json.RawMessage
	if old.Document != nil {
		if err := json.Unmarshal(old.Document, &previous); err != nil || previous == nil {
			return nil, errors.New("invalid stored flash target document")
		}
	}
	if reuse {
		for key, value := range previous {
			document[key] = value
		}
		// A snapshot reuses the selector, never the probe's verification.
		if old.Serial != nil && previous["serial_evidence"] != nil {
			document["serial_evidence"] = selectedSerial(*old.Serial, old)
		}
		if candidate.Mode == "bootrom" && string(previous["mode"]) != `"bootrom"` {
			for _, key := range []string{"identity", "profile", "inspection", "modes", "preparable", "chip"} {
				delete(document, key)
			}
			// A bound BootROM mode permits a serial-less probe even on older
			// readers. Enumeration alone is only a display hint.
			delete(document, "mode")
			document["scan_mode"], document["supported"] = "bootrom", false
			document["reason"] = "select this USB device to read its flashing capabilities"
		} else if (candidate.Mode == "loader" || candidate.Mode == "fastboot") && string(previous["supported"]) != "true" {
			delete(document, "scan_mode")
			document["mode"] = candidate.Mode
		}
	} else {
		document = map[string]any{
			"endpoint": found.Endpoint, "fingerprint": found.Fingerprint, "device": json.RawMessage(candidate.Selector),
			"mode": candidate.Mode, "supported": false,
			"reason": "select this USB device to read its flashing capabilities",
		}
		// This is a routing hint only. The new attachment has no verified serial.
		if old.Serial != nil && *old.Serial != "" {
			document["last_verified_serial"] = *old.Serial
		} else if value := previous["last_verified_serial"]; len(value) != 0 {
			document["last_verified_serial"] = value
		}
	}
	document["usb_link_speed"] = candidate.LinkSpeed
	return json.Marshal(document)
}

func commitFlashSnapshot(ctx context.Context, db *sql.Conn, observed []flashObservation) (flashObservationReply, error) {
	if observed == nil || len(observed) > maxFlashObservations {
		return flashObservationReply{}, &QueueFailure{502, "flashing discovery returned an invalid device list"}
	}
	found := make([]stationflash.Observation, 0, len(observed))
	endpoints := make([]any, 0, len(observed))
	for _, candidate := range observed {
		normalized, err := normalizeObservedFlashDevice(candidate)
		if err != nil {
			return flashObservationReply{}, err
		}
		found = append(found, normalized)
		endpoints = append(endpoints, normalized.Endpoint)
	}
	return desktopTransaction(ctx, db, func(tx *sql.Tx) (flashObservationReply, error) {
		existing, stored, err := existingFlashesForSnapshot(ctx, tx, endpoints)
		if err != nil {
			return flashObservationReply{}, err
		}
		attachments, err := stationflash.Plan(stationflash.Snapshot{Observed: found, Stored: stored})
		if errors.Is(err, stationflash.ErrDuplicateSelector) {
			return flashObservationReply{}, &QueueFailure{409, err.Error()}
		}
		if err != nil {
			return flashObservationReply{}, &QueueFailure{502, "invalid flashing discovery attachment plan"}
		}
		now := desktopJournalTime()
		seen := make([]string, 0, len(attachments))
		seenArgs := make([]any, 0, len(attachments))
		ids := make(map[string]bool, len(attachments))
		generations := make(map[string]bool, len(attachments))
		for index, entry := range attachments {
			port := found[index]
			old, known := existing[port.Endpoint]
			if ids[entry.ID] || generations[entry.Generation] || (known && old.Generation == entry.Generation && !entry.Reuse) {
				return flashObservationReply{}, &QueueFailure{502, "flashing discovery attachment plan conflicts with stored identity"}
			}
			ids[entry.ID], generations[entry.Generation] = true, true
			var serial *string
			if entry.Reuse {
				serial = old.Serial
			}
			document, err := flashSnapshotDocument(observed[index], port, old, entry.Reuse)
			if err != nil {
				return flashObservationReply{}, err
			}
			if err := saveObservedFlashTarget(ctx, tx, entry, known, serial, string(document), now); err != nil {
				return flashObservationReply{}, err
			}
			seen, seenArgs = append(seen, entry.ID), append(seenArgs, entry.ID)
		}
		query := "UPDATE flash_targets SET present=0 WHERE present<>0"
		if len(seenArgs) > 0 {
			query += " AND id NOT IN (" + strings.TrimSuffix(strings.Repeat("?,", len(seenArgs)), ",") + ")"
		}
		if _, err := tx.ExecContext(ctx, query, seenArgs...); err != nil {
			return flashObservationReply{}, err
		}
		return flashObservationReply{Seen: &seen}, nil
	})
}

func saveObservedFlashTarget(ctx context.Context, tx *sql.Tx, entry stationflash.Attachment, known bool,
	serial *string, document string, now float64) error {
	if known {
		_, err := tx.ExecContext(ctx, `UPDATE flash_targets SET generation=?,serial=?,document=?,seen=?,present=1
			WHERE id=?`, entry.Generation, serial, document, now, entry.ID)
		return err
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO flash_targets(id,generation,serial,document,seen,present)
		VALUES(?,?,?,?,?,1) ON CONFLICT(id) DO NOTHING`, entry.ID, entry.Generation, serial, document, now)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return &QueueFailure{502, "flashing discovery attachment plan conflicts with stored identity"}
	}
	return nil
}

func readFlashTarget(ctx context.Context, db *sql.Conn, req flashObservationRequest) (flashObservationReply, error) {
	absent := &QueueFailure{404, "USB flash target not found"}
	if !taskReceiptID.MatchString(req.TargetID) {
		return flashObservationReply{}, absent
	}
	var row flashObservationRow
	err := row.scan(db.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", req.TargetID))
	if errors.Is(err, sql.ErrNoRows) {
		return flashObservationReply{}, absent
	}
	if err != nil {
		return flashObservationReply{}, err
	}
	if (req.Generation != nil && row.Generation != *req.Generation) || (req.RequirePresent && !row.Present) {
		return flashObservationReply{}, &QueueFailure{409, "USB flash connection changed; detect the device again"}
	}
	return flashObservationReply{Target: &row}, nil
}

func readFlashObservations(ctx context.Context, db journalReader, presence bool) (flashObservationReply, error) {
	// Preserve offline targets that can still be acted on in task history.
	query := "SELECT " + flashObservedColumns + ` FROM flash_targets f
		WHERE EXISTS (SELECT 1 FROM task_flash_targets x JOIN tasks t ON t.id=x.task_id WHERE x.target_id=f.id
		AND (t.state IN ('queued','running') OR EXISTS (SELECT 1 FROM flash_resource_holds h WHERE h.task_id=t.id)))
		ORDER BY id`
	if presence {
		// Presence only needs known boards and their verified link metadata,
		// with conflicting or superseded identities excluded.
		query = `WITH visible AS (
			SELECT id,generation,serial,document,seen,present,coalesce(nullif(serial,''),CASE
				WHEN json_extract(document,'$.uart_link.state')='linked'
				THEN json_extract(document,'$.uart_link.serial') END) AS board
			FROM flash_targets WHERE coalesce(json_extract(document,'$.superseded_by'),'')=''
		)
		SELECT f.id,f.generation,f.serial,json_object('device',json_extract(f.document,'$.device'),
			'mode',coalesce(json_extract(f.document,'$.mode'),json_extract(f.document,'$.scan_mode'),'unknown'),
			'endpoint',coalesce(json_extract(f.document,'$.endpoint'),''),
			'serial_evidence',json_extract(f.document,'$.serial_evidence'),
			'uart_link',json_extract(f.document,'$.uart_link')),f.seen,f.present
		FROM visible f WHERE f.board IS NOT NULL
			AND NOT EXISTS(SELECT 1 FROM identity_conflicts c WHERE c.serial=f.board)`
	}
	rows, err := db.QueryContext(ctx, query)
	if err != nil {
		return flashObservationReply{}, err
	}
	defer rows.Close()
	targets := []flashObservationRow{}
	var total int
	for rows.Next() {
		var row flashObservationRow
		if err := row.scan(rows); err != nil {
			return flashObservationReply{}, err
		}
		total += len(row.Document) + len(row.ID) + len(row.Generation) + 160
		if total > MaxReceiptBytes {
			return flashObservationReply{}, &QueueFailure{413, "USB flash target response too large"}
		}
		targets = append(targets, row)
	}
	return flashObservationReply{Targets: &targets}, rows.Err()
}

func observeFlashRegistry(ctx context.Context, db *sql.Conn, req flashObservationRequest) (flashObservationReply, error) {
	if req.Action != "download-ports" && (req.BoardSerial != "" || req.LiveScan) {
		return flashObservationReply{}, &QueueFailure{400, "invalid USB flash target request"}
	}
	switch req.Action {
	case "download-ports":
		if req.BoardSerial == "" || len(req.BoardSerial) > 100 || req.Observed != nil || req.TargetID != "" ||
			req.Generation != nil || req.RequirePresent {
			return flashObservationReply{}, &QueueFailure{400, "invalid USB download port request"}
		}
		ports, err := downloadPorts(ctx, db, req.BoardSerial, req.LiveScan)
		return flashObservationReply{DownloadPorts: &ports}, err
	case "snapshot":
		return commitFlashSnapshot(ctx, db, req.Observed)
	case "get":
		return readFlashTarget(ctx, db, req)
	case "recoverable", "presence":
		return readFlashObservations(ctx, db, req.Action == "presence")
	default:
		return flashObservationReply{}, &QueueFailure{400, "invalid USB flash target request"}
	}
}
