package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"decklab/mcp-gateway/internal/stationflash"
)

type flashPreviewTarget struct {
	Device     json.RawMessage `json:"device"`
	Mode       string          `json:"mode"`
	Supported  bool            `json:"supported"`
	Preparable bool            `json:"preparable"`
	UARTLink   json.RawMessage `json:"uart_link"`
	Profile    struct {
		ID          string          `json:"id"`
		Chip        string          `json:"chip_family"`
		BootROM     json.RawMessage `json:"bootrom_identity"`
		RAMProtocol string          `json:"ram_loader_protocol"`
	} `json:"profile"`
	Identity struct {
		Serial        string `json:"serialno"`
		EEPROM        string `json:"eeprom-serial"`
		LoaderVersion string `json:"version-bootloader"`
	} `json:"identity"`
}

func (d flashPreviewTarget) ready() bool {
	return d.Supported && d.Mode != "bootrom" &&
		(len(d.Profile.BootROM) == 0 || string(d.Profile.BootROM) == "null" || string(d.Profile.BootROM) == "false")
}

func (d flashPreviewTarget) bootROM() bool {
	var identity map[string]json.RawMessage
	return d.Supported && d.Preparable && d.Mode == "bootrom" && d.Profile.ID == "auto-spacemit-gpt-v1" &&
		(d.Profile.Chip == "k1" || d.Profile.Chip == "k3") && json.Unmarshal(d.Profile.BootROM, &identity) == nil && len(identity) != 0
}

func handoffFlashPreview(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	fields map[string]json.RawMessage, client string, now float64) (string, error) {
	prepared, err := stagePreparedLoader(ctx, tx, req, d, client, now)
	if err != nil {
		return "", err
	}
	return prepared.FinalGeneration, saveFlashPreview(ctx, tx, prepared, fields)
}

func stagePreparedLoader(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	client string, now float64) (flashPreviewBinding, error) {
	if !d.BootROM || !d.Issued || d.FinalGeneration != "" || req.Serial != d.Serial || req.Generation != d.Generation ||
		req.TargetID != "" && req.TargetID != d.TargetID {
		return d, flashPreviewStale
	}
	selector := flashObservation{Selector: req.Selector}
	final, err := normalizeObservedFlashDevice(selector)
	if err != nil {
		return d, err
	}
	fingerprint, err := flashExecuteFingerprint(req.Selector)
	if err != nil {
		return d, err
	}
	var usb flashUSBSelector
	if json.Unmarshal([]byte(req.Selector), &usb) != nil ||
		final.Endpoint != d.Endpoint && usb.USBSerial != nil && !strings.EqualFold(*usb.USBSerial, d.Serial) {
		return d, flashPreviewStale
	}
	probe := flashProbeRequest{Actor: req.Actor, ClientID: client, Serial: d.Serial, TargetID: d.TargetID,
		Generation: d.Generation, Proof: req.Proof}
	if err := permitProbeBoard(ctx, tx, probe, now); err != nil {
		return d, err
	}
	var original flashObservationRow
	err = original.scan(tx.QueryRowContext(ctx, "SELECT "+flashObservedColumns+" FROM flash_targets f WHERE f.id=?", d.TargetID))
	if errors.Is(err, sql.ErrNoRows) {
		return d, flashPreviewStale
	}
	if err != nil {
		return d, err
	}
	var document map[string]json.RawMessage
	if json.Unmarshal(original.Document, &document) != nil || document == nil || len(document["superseded_by"]) != 0 {
		return d, flashPreviewStale
	}
	var endpoint string
	currentFingerprint, err := flashExecuteFingerprint(string(document["device"]))
	if err != nil || json.Unmarshal(document["endpoint"], &endpoint) != nil || endpoint != d.Endpoint {
		return d, flashPreviewStale
	}
	// Periodic discovery may already have seen the exact final enumeration
	// on the same port. It cannot substitute a different attached device.
	if original.Generation == d.Generation {
		if currentFingerprint != d.Fingerprint || original.Serial == nil || *original.Serial != d.Serial {
			return d, flashPreviewStale
		}
	} else if final.Endpoint != d.Endpoint || currentFingerprint != fingerprint || !original.Present || original.Seen < d.AdmittedAt ||
		original.Serial != nil && *original.Serial != d.Serial {
		return d, flashPreviewStale
	}
	if err := reserveLoaderEndpoint(ctx, tx, d.holds(), final, now); err != nil {
		return d, err
	}
	planned, err := stationflash.Plan(stationflash.Snapshot{Observed: []stationflash.Observation{final},
		Stored: []stationflash.StoredTarget{{Observation: stationflash.Observation{Endpoint: final.Endpoint},
			ID: d.TargetID, Generation: original.Generation}}})
	if err != nil {
		return d, err
	}
	generation := planned[0].Generation
	if generation == d.Generation || generation == original.Generation {
		return d, flashPreviewStale
	}
	d.FinalEndpoint, d.FinalGeneration, d.FinalFingerprint = final.Endpoint, generation, fingerprint
	document["device"] = json.RawMessage(req.Selector)
	document["endpoint"], _ = json.Marshal(final.Endpoint)
	document["fingerprint"], _ = json.Marshal(final.Fingerprint)
	document["mode"] = json.RawMessage(`"loader"`)
	document["supported"] = json.RawMessage(`false`)
	document["preparable"] = json.RawMessage(`false`)
	document["reason"] = json.RawMessage(`"verifying the prepared USB loader"`)
	delete(document, "usb_link_speed")
	delete(document, "inspection")
	if len(d.UARTLink) > 0 {
		document["uart_link"] = d.UARTLink
	}
	if err := saveFlashPreviewTarget(ctx, tx, d, document, now); err != nil {
		return d, err
	}
	return d, nil
}

func recordFlashPreviewLoader(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	fields map[string]json.RawMessage, client string, now float64) error {
	protocol := ""
	if d.StreamOptions != nil {
		protocol = stationflash.K3RAM
		if d.Chip == "k1" {
			protocol = k1NORWorkspaceProtocol
		}
	}
	prepared, err := publishPreparedLoader(ctx, tx, req, d, client, now, protocol)
	if err != nil {
		return err
	}
	return saveFlashPreview(ctx, tx, prepared, fields)
}

func publishPreparedLoader(ctx context.Context, tx *sql.Tx, req flashPreviewRequest, d flashPreviewBinding,
	client string, now float64, requiredProtocol string) (flashPreviewBinding, error) {
	if !d.BootROM || !d.Issued || d.FinalGeneration == "" || req.Generation != d.FinalGeneration || d.ObservedLoader ||
		req.TargetID != "" && req.TargetID != d.TargetID {
		return d, flashPreviewStale
	}
	if err := checkFlashPreviewAttachment(ctx, tx, req, d, client, now); err != nil {
		return d, err
	}
	var observed flashPreviewTarget
	if !safeFlashExecuteValue(req.Observation) || json.Unmarshal(req.Observation, &observed) != nil ||
		observed.Mode != "loader" || !observed.ready() || observed.Preparable || observed.Profile.ID != "auto-spacemit-gpt-v1" ||
		observed.Profile.Chip != d.Chip ||
		observed.Identity.Serial != d.Serial || observed.Identity.EEPROM != d.Serial {
		return d, flashPreviewStale
	}
	matches := requiredProtocol == "" || observed.Profile.RAMProtocol == requiredProtocol
	if requiredProtocol == k1NORWorkspaceProtocol {
		// Rediscovery identifies both generations by their loader version.
		matches = d.Chip == "k1" && strings.HasSuffix(strings.TrimSpace(observed.Identity.LoaderVersion), "-decklab-k1-nor") &&
			(d.StreamOptions == nil || observed.Profile.RAMProtocol == "")
		if d.StreamOptions != nil {
			d.K1DiskLoader = observed.Identity.LoaderVersion == stationflash.K1DiskVersion
			matches = matches && (d.K1DiskLoader || d.StreamOptions.ActiveSystemOnly())
		}
	}
	if !matches {
		if d.StreamOptions != nil {
			return d, flashStreamPrepareDevice
		}
		return d, flashPreviewStale
	}
	fingerprint, err := flashExecuteFingerprint(string(observed.Device))
	if err != nil || fingerprint != d.FinalFingerprint {
		return d, flashPreviewStale
	}
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT document FROM flash_targets WHERE id=?", d.TargetID).Scan(&raw); err != nil {
		return d, err
	}
	var current, receipt map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &current) != nil || current == nil || json.Unmarshal(req.Observation, &receipt) != nil || receipt == nil {
		return d, flashPreviewInvalid
	}
	// The endpoint and selector come from the passive proof and the task hold.
	// The live probe can contribute capabilities and the checked board identity.
	for _, key := range []string{"identity", "mode", "usb_link_speed", "chip", "profile", "inspection", "modes", "supported",
		"reason", "diagnostic", "preparable", "label", "uart_link"} {
		if value, ok := receipt[key]; ok {
			current[key] = value
		}
	}
	d.ObservedLoader = true
	if err := saveFlashPreviewTarget(ctx, tx, d, current, now); err != nil {
		return d, err
	}
	return d, nil
}

func saveFlashPreviewTarget(ctx context.Context, tx *sql.Tx, d flashPreviewBinding, document map[string]json.RawMessage,
	now float64) error {
	encoded, err := json.Marshal(document)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE flash_targets SET generation=?,serial=?,document=?,seen=?,present=1 WHERE id=?",
		d.FinalGeneration, d.Serial, string(encoded), now, d.TargetID)
	return err
}

// Keep the original endpoint reserved until completion, including recovery.
// Moving the target and reserving the loader must commit together.
func reserveLoaderEndpoint(ctx context.Context, tx *sql.Tx, d flashPrepareDetails, final stationflash.Observation, now float64) error {
	if err := flashEndpointAvailable(ctx, tx, final.Endpoint, d.Attempt); err != nil {
		return err
	}
	if final.Endpoint != d.Endpoint {
		if err := displaceFlashTargets(ctx, tx, d, final); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES(?,?,'active',?)",
			"flash-usb:local:"+final.Endpoint, d.Attempt, now); err != nil {
			return err
		}
	}
	return nil
}
