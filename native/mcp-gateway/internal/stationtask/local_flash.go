//go:build decklab_registry_slice

package stationtask

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"strconv"
	"strings"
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
	if q.Action == "presence" && q.BoardSerial == "" && !q.LiveScan {
		return readLocal(ctx, r, "usb-presence", func(ctx context.Context, db journalReader) (FlashReply, error) {
			return readFlashObservations(ctx, db, true)
		})
	}
	return useLocal(ctx, r, q.Action == "snapshot", func(c context.Context, db *sql.Conn) (FlashReply, error) { return observeFlashRegistry(c, db, q) })
}
func (r *LocalRegistry) Probe(ctx context.Context, q FlashProbe) (ProbeResult, error) {
	return useLocal(ctx, r, q.Action != "holds" && q.Action != "sequence-match", func(c context.Context, db *sql.Conn) (ProbeResult, error) { return flashProbeJournal(c, db, q) })
}
func (r *LocalRegistry) Download(ctx context.Context, q ControlDownload) (DownloadResult, error) {
	return useLocal(ctx, r, true, func(c context.Context, db *sql.Conn) (DownloadResult, error) { return controlDownloadJournal(c, db, q) })
}

// Preserve legacy fingerprints. A macOS USB session identifies a specific
// attachment even if its port, address and descriptor are reused.
func ObserveUSB(candidate map[string]any) (FlashObservation, error) {
	var observed FlashObservation
	source, _ := candidate["device"].(map[string]any)
	filtered := map[string]any{"port_path": source["port_path"]}
	for _, key := range []string{"vendor_id", "product_id", "usb_address", "usb_serial", "usb_instance"} {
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

// FlashSelection is the read-only capability view. A later request still
// rechecks the physical generation and identity in its admission transaction.
func (r *LocalRegistry) FlashSelection(ctx context.Context, row FlashRow) (bool, error) {
	if row.Serial == nil || *row.Serial == "" || !row.Present {
		return false, nil
	}
	return useLocal(ctx, r, false, func(c context.Context, db *sql.Conn) (bool, error) {
		var safe bool
		e := db.QueryRowContext(c, `SELECT EXISTS(SELECT 1 FROM flash_targets WHERE id=? AND generation=? AND serial=? AND present=1
       AND coalesce(json_extract(document,'$.superseded_by'),'')='') AND NOT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)
       AND (SELECT count(*) FROM flash_targets WHERE serial=? AND present=1 AND coalesce(json_extract(document,'$.superseded_by'),'')='')=1`,
			row.ID, row.Generation, *row.Serial, *row.Serial, *row.Serial).Scan(&safe)
		return safe, e
	})
}

func (r *LocalRegistry) CheckDownloadBoard(ctx context.Context, sn string) error {
	_, e := useLocal(ctx, r, false, func(ctx context.Context, db *sql.Conn) (struct{}, error) {
		return boardTransaction(ctx, db, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, validateUSBOnlyBoard(ctx, tx, sn)
		})
	})
	return e
}

// CheckFlashRestore guards the collector's post-write work. The loader's
// USB address cannot prove the new Linux connection. Keep the original
// actor, board hold, reset choice and any lease, then check the live
// station attachment separately. This is not a client operation.
func (r *LocalRegistry) CheckFlashRestore(ctx context.Context, q FlashPrepare, connection, path, port string, reset bool) error {
	_, err := useLocal(ctx, r, false, func(ctx context.Context, db *sql.Conn) (struct{}, error) {
		return boardTransaction(ctx, db, func(tx *sql.Tx) (struct{}, error) {
			var zero struct{}
			var binding flashProbeRequest
			var resources []string
			if q.Actor == "" || q.Serial == "" || connection == "" {
				return zero, flashExecuteStale
			}
			switch q.Action {
			case "execute-restore":
				d, _, state, client, cancelled, e := readFlashExecute(ctx, tx, q.TaskID, q.Actor)
				if e != nil {
					return zero, e
				}
				if !d.Issued || state != "running" || cancelled || d.Generation != q.Generation {
					return zero, flashExecuteStale
				}
				binding, resources = d.attachment(q, client), d.resources()
			case "stream-restore":
				d, _, state, client, cancelled, e := readFlashStream(ctx, tx, q.TaskID, q.Actor)
				if e != nil {
					return zero, e
				}
				if !d.Issued || d.Reset != reset || state != "running" || cancelled || d.Generation != q.Generation {
					return zero, flashStreamStale
				}
				binding, resources = d.attachment(q, client), d.resources()
			default:
				return zero, flashExecuteInvalid
			}
			if binding.Serial != q.Serial {
				return zero, flashExecuteStale
			}
			if err := requireFlashTaskHolds(ctx, tx, q.TaskID, "active", resources, flashExecuteStale); err != nil {
				return zero, err
			}
			if err := boardValidateTarget(ctx, tx, q.Serial, connection); err != nil {
				return zero, err
			}
			if err := permitProbeBoard(ctx, tx, binding, desktopJournalTime()); err != nil {
				return zero, err
			}
			if err := checkPendingSlotUART(ctx, tx, connection, q.TaskID, path); err != nil {
				return zero, err
			}
			if port != "" {
				query := usbHoldQuery{port: port, except: q.TaskID}
				if holder, err := query.holder(ctx, tx); err != nil {
					return zero, err
				} else if holder != "" {
					return zero, flashProbeHeld
				}
			}
			return zero, checkBoardHoldsIgnoring(ctx, tx, q.Serial, "", connection, q.TaskID)
		})
	})
	return err
}

type FlashPrepare = flashPrepareRequest
type StreamOptions = flashStreamOptions

func StreamSource(url string) (string, bool)           { return validFlashStreamSource(url) }
func (o flashStreamOptions) ValidFor(chip string) bool { return o.valid(chip) }
func StreamResult(d map[string]any) map[string]any {
	out := map[string]any{}
	for k := range strings.FieldsSeq(flashStreamResultKeys) {
		if v, ok := d[k]; ok {
			out[k] = v
		}
	}
	return out
}

type PrepareReply = flashPrepareReply

func (r *LocalRegistry) Prepare(ctx context.Context, q FlashPrepare) (PrepareReply, error) {
	_, op, ok := strings.Cut(q.Action, "-")
	if !ok {
		op = q.Action
	}
	write := op != "match" && op != "check" && op != "events"
	if strings.HasPrefix(q.Action, "preview-") {
		return useLocal(ctx, r, write, func(c context.Context, db *sql.Conn) (PrepareReply, error) {
			d, e := flashPreviewJournal(c, db, flashPreviewRequest{
				WorkerCapacity: q.WorkerCapacity, Action: op, TaskID: q.TaskID, Actor: q.Actor, Maintainer: q.Maintainer,
				ClientID: q.ClientID, RequestID: q.RequestID, InputDigest: q.InputDigest, Serial: q.Serial, TargetID: q.TargetID,
				Generation: q.Generation, BindingRevision: q.BindingRevision, Selector: q.Selector, Observation: q.Observation, Proof: q.Proof,
				StreamOptions: q.StreamOptions, Inventory: q.Inventory, Event: q.Event, Details: q.Details, Result: q.Result, PlanID: q.PlanID, PlanDocument: q.PlanDocument,
				Workspace: q.Workspace, Error: q.Error, FailureCode: q.FailureCode, Cleanup: q.Cleanup, Cancelled: q.Cancelled,
				Attempt: q.Attempt, Stopped: q.Stopped, WorkerActive: q.WorkerActive, Reason: q.Reason, Claims: q.Claims,
			})
			return PrepareReply{TaskID: d.TaskID, Replayed: d.Replayed, Changed: d.Changed, Claims: d.Claims, Generation: d.Generation}, e
		})
	}
	return useLocal(ctx, r, write, func(c context.Context, db *sql.Conn) (PrepareReply, error) { return flashPrepareJournal(c, db, q) })
}

func (r *LocalRegistry) EEPROM(ctx context.Context, q FlashPrepare) (PrepareReply, error) {
	return useLocal(ctx, r, q.Action != "match" && q.Action != "check" && q.Action != "checkpoint", func(c context.Context, db *sql.Conn) (PrepareReply, error) { return flashEEPROMJournal(c, db, q) })
}
func ValidEEPROMChange(field, value string) bool { return validFlashEEPROMChange(field, value) }
func ValidFlashSerial(serial string) bool        { return flashSerialPattern.MatchString(serial) }
func ValidDigest(digest string) bool             { return desktopDigest.MatchString(digest) }

type FlashSequence = flashSequence
type SequenceSource = flashSequenceSource

func ValidReceiptID(id string) bool  { return taskReceiptID.MatchString(id) }
func SequenceSerial(s string) string { return sequenceBoardSerial(s) }
