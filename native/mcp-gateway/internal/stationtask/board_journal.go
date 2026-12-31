package stationtask

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationshell"
	"decklab/mcp-gateway/internal/strictjson"
)

const adbBoardTask = "adb-command"
const sshBoardTask = "ssh-command"
const serialBoardTask = "serial-command"

func boardCommandKind(kind string) bool {
	return remoteBoardCommand(kind) || kind == serialBoardTask || kind == sshEnableKind
}

func boundBoardTaskKind(kind string) bool {
	return boardCommandKind(kind) || controlTaskKind(kind) || kind == shellBoardTask || terminalOpenTaskKind(kind) || kind == uartIdentifyKind || kind == serialRescueKind
}

func remoteBoardCommand(kind string) bool {
	return kind == adbBoardTask || kind == sshBoardTask
}

func boardReceiptKey(kind string) string {
	switch kind {
	case adbBoardTask:
		return "adb_receipt"
	case sshBoardTask:
		return "ssh_receipt"
	case serialBoardTask:
		return "serial_receipt"
	case sshEnableKind:
		return "ssh_enable_receipt"
	default:
		return ""
	}
}

const maxBoardResultBytes = 65536

var boardUSBPort = regexp.MustCompile(`^(?:[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*|win-[0-9a-f]{32})$`)

type boardAdmission struct {
	CommandSession       bool `json:"command_session,omitempty"`
	IdentifyMaintainer   bool `json:"identify_maintainer,omitempty"`
	SerialCaseMaintainer bool `json:"serial_case_maintainer,omitempty"`
	desktopAdmission
	Port               *PortTarget             `json:"managed_port,omitempty"`
	Kind               string                  `json:"kind"`
	USBPort            string                  `json:"usb_port"`
	Proof              *boardLeaseProof        `json:"proof"`
	Offline            bool                    `json:"offline,omitempty"`
	Remote             *remoteBoardAdmission   `json:"remote,omitempty"`
	ResolveDownload    bool                    `json:"resolve_flash_target,omitempty"`
	DownloadMaintainer bool                    `json:"download_maintainer,omitempty"`
	DownloadUSBOnly    bool                    `json:"download_usb_only,omitempty"`
	CaseRun            *shellCaseAttempt       `json:"case_run,omitempty"`
	SlotControl        *slotControlAdmission   `json:"slot_control,omitempty"`
	Identify           *uartIdentifyAttachment `json:"identify_attachment,omitempty"`
	Association        *uartAssociationRequest `json:"identity_association,omitempty"`
	SerialRescue       *serialRescueAttachment `json:"serial_rescue,omitempty"`
}

type boardRequestMatch struct {
	Actor       string `json:"actor"`
	RequestID   string `json:"request_id"`
	InputDigest string `json:"input_digest"`
	Kind        string `json:"kind,omitempty"`
}

type boardTransition struct {
	desktopTransition
	Proof        *boardLeaseProof `json:"proof"`
	Progress     json.RawMessage  `json:"progress"`
	ArtifactID   string           `json:"artifact_id"`
	Control      bool             `json:"control,omitempty"`
	ShellCase    bool             `json:"shell_case,omitempty"`
	TerminalOpen bool             `json:"terminal_open,omitempty"`
	Identify     bool             `json:"identify,omitempty"`
	SerialRescue bool             `json:"serial_rescue,omitempty"`
}

type boardTaskBinding struct {
	LeaseChannel         string                  `json:"lease_channel,omitempty"`
	SessionName          string                  `json:"session_name,omitempty"`
	CommandSessionID     string                  `json:"command_session_id,omitempty"`
	CommandIndex         int64                   `json:"command_index,omitempty"`
	IdentifyMaintainer   bool                    `json:"identify_maintainer,omitempty"`
	SerialCaseMaintainer bool                    `json:"serial_case_maintainer,omitempty"`
	Port                 *PortTarget             `json:"managed_port,omitempty"`
	Attempt              string                  `json:"attempt_id"`
	LeaseID              string                  `json:"board_lease_id"`
	LeaseRevision        int64                   `json:"board_lease_generation"`
	USBPort              string                  `json:"usb_port"`
	Issued               bool                    `json:"board_dispatch_issued,omitempty"`
	InputArtifact        string                  `json:"board_input_artifact,omitempty"`
	Offline              bool                    `json:"offline,omitempty"`
	ControlCleanupFailed bool                    `json:"control_cleanup_failed,omitempty"`
	Remote               *remoteBoardAdmission   `json:"board_remote,omitempty"`
	ResolveDownload      bool                    `json:"resolve_flash_target,omitempty"`
	Download             *controlDownloadBinding `json:"control_download,omitempty"`
	CaseRun              *shellCaseRunBinding    `json:"case_run,omitempty"`
	RecoveryRequired     bool                    `json:"recovery_required,omitempty"`
	SlotControl          *slotControlAdmission   `json:"slot_control,omitempty"`
	SlotEvidence         *slotControlEvidence    `json:"slot_evidence,omitempty"`
	Identify             *uartIdentifyAttachment `json:"identify_attachment,omitempty"`
	IdentifiedSerial     string                  `json:"identified_serial,omitempty"`
	Association          *uartAssociationBinding `json:"identity_association,omitempty"`
	AssociationSnapshot  string                  `json:"identity_association_snapshot,omitempty"`
	SerialRescue         *serialRescueAttachment `json:"serial_rescue,omitempty"`
	// Batch marks a batch identification. Older releases ignore the field
	// and see a pending slot identification; see identify_batch.go.
	Batch *identifyBatchState `json:"identify_batch,omitempty"`
	// USBOnly marks a controlled download for a board without a console.
	// v1.19.184 recovery ignores this field and reads the same board hold.
	USBOnly bool `json:"usb_only,omitempty"`
}

func validBoardUSBPort(port, serial string) bool {
	if len(port) > 80 || !boardUSBPort.MatchString(port) {
		return false
	}
	if port[0] != 'w' {
		return true
	}
	// The Windows ADB server may omit a bus path. Its discovery adapter uses
	// a stable serial-derived binding after identifying a single USB device.
	digest := sha256.Sum256([]byte(serial))
	return port == "win-"+hex.EncodeToString(digest[:16])
}

func validBoardCommandPort(kind, port, serial string) bool {
	return (remoteBoardCommand(kind) || kind == shellBoardTask || kind == sshEnableKind) && validBoardUSBPort(port, serial) ||
		(kind == serialBoardTask || kind == sshBoardTask || controlTaskKind(kind) || terminalOpenTaskKind(kind) ||
			kind == uartIdentifyKind || kind == sshEnableKind || kind == serialRescueKind) && port == ""
}

func (binding boardTaskBinding) valid(serial, kind string) bool {
	if binding.SessionName != "" && !stationlease.ValidSessionName(binding.LeaseChannel, binding.SessionName) {
		return false
	}
	if ch := binding.LeaseChannel; ch != "" && (!stationlease.ValidChannel(ch) || kind != ch+"-command" ||
		binding.LeaseID == "" || serial == "" || binding.Port != nil || binding.CaseRun != nil) {
		return false
	}
	if (binding.CommandSessionID != "" || binding.CommandIndex != 0) &&
		(!taskReceiptID.MatchString(binding.CommandSessionID) || binding.CommandIndex < 1 || binding.LeaseID == "" ||
			!remoteBoardCommand(kind) && kind != serialBoardTask || serial == "" || binding.Port != nil || binding.CaseRun != nil) {
		return false
	}
	if binding.IdentifyMaintainer && (kind != uartIdentifyKind || binding.Identify == nil || binding.Identify.BootMarker != "" || binding.Identify.ResetSlot != "" || binding.Association != nil) ||
		binding.SerialCaseMaintainer && (kind != serialBoardTask || binding.Port == nil) {
		return false
	}
	if binding.Port != nil {
		return binding.Port.valid(kind) && serial == "" && requestIDPattern.MatchString(binding.Attempt) &&
			binding.LeaseID == "" && binding.LeaseRevision == 0 && binding.USBPort == "" && !binding.Offline &&
			binding.Batch == nil && binding.Identify == nil && binding.IdentifiedSerial == "" && binding.Association == nil &&
			binding.AssociationSnapshot == "" && binding.SlotControl == nil && binding.SlotEvidence == nil &&
			binding.SerialRescue == nil && binding.Remote == nil && binding.CaseRun == nil &&
			!binding.ResolveDownload && !binding.USBOnly && binding.Download == nil &&
			(!binding.ControlCleanupFailed || controlTaskKind(kind)) &&
			(binding.InputArtifact == "" || kind == serialBoardTask && artifactID.MatchString(binding.InputArtifact))
	}
	if binding.Batch != nil && (binding.SlotControl == nil || kind != controlDownloadKind || serial != "" ||
		binding.Issued || binding.SlotEvidence != nil || !binding.Batch.valid()) {
		return false
	}
	if binding.SerialRescue != nil || kind == serialRescueKind {
		return binding.validSerialRescue(serial, kind)
	}
	if binding.Identify != nil || kind == uartIdentifyKind {
		return validUARTTaskTarget(kind, serial, binding.LeaseID != "" || binding.LeaseRevision != 0) &&
			binding.Identify != nil && binding.Identify.valid() && requestIDPattern.MatchString(binding.Attempt) &&
			(binding.Identify.ResetSlot == "" || kind == uartIdentifyKind && serial == "" &&
				binding.Association == nil && binding.AssociationSnapshot == "") &&
			(!binding.provisionsBootMarker() || kind == uartIdentifyKind && binding.Association == nil &&
				binding.AssociationSnapshot == "" && (serial == "" || binding.Identify.BootMarker == serial)) &&
			(binding.LeaseID == "" && binding.LeaseRevision == 0 ||
				boardLeaseID.MatchString(binding.LeaseID) && binding.LeaseRevision > 0) &&
			binding.Remote == nil && binding.CaseRun == nil && binding.InputArtifact == "" && binding.SlotControl == nil &&
			binding.SlotEvidence == nil && binding.USBPort == "" && !binding.Offline && !binding.ResolveDownload &&
			binding.Download == nil && !binding.ControlCleanupFailed &&
			(binding.Association == nil && binding.AssociationSnapshot == "" ||
				serial == "" && kind == uartIdentifyKind &&
					(binding.Association != nil && binding.AssociationSnapshot == "" && binding.Association.valid() ||
						binding.Association == nil && binding.Issued && desktopDigest.MatchString(binding.AssociationSnapshot))) &&
			(binding.IdentifiedSerial == "" || binding.Issued && validRegistrySerial(binding.IdentifiedSerial) &&
				(serial == "" || binding.IdentifiedSerial == serial))
	}
	if binding.IdentifiedSerial != "" || binding.Association != nil || binding.AssociationSnapshot != "" {
		return false
	}
	if binding.Download != nil && binding.Download.USBOnly != binding.USBOnly ||
		binding.USBOnly && (kind != controlDownloadKind || !binding.ResolveDownload || binding.Offline ||
			serial == "" || binding.LeaseID != "" || binding.LeaseRevision != 0 ||
			binding.SlotControl != nil || binding.USBPort != "") {
		return false
	}
	if binding.SlotControl != nil {
		return serial == "" && binding.SlotControl.supports(kind) &&
			(!binding.SlotControl.ControlOnly || binding.SlotEvidence == nil && binding.Batch == nil) &&
			requestIDPattern.MatchString(binding.Attempt) && binding.LeaseID == "" && binding.LeaseRevision == 0 &&
			binding.Remote == nil && binding.CaseRun == nil && binding.InputArtifact == "" &&
			binding.USBPort == "" && !binding.Offline && !binding.ResolveDownload && binding.Download == nil &&
			(binding.SlotEvidence == nil || binding.Issued && binding.SlotEvidence.valid())
	}
	if serial == "" || binding.SlotEvidence != nil {
		return false
	}
	leaseBound := boardLeaseID.MatchString(binding.LeaseID) && binding.LeaseRevision > 0
	if kind == shellBoardTask {
		return requestIDPattern.MatchString(binding.Attempt) && validBoardUSBPort(binding.USBPort, serial) &&
			binding.CaseRun != nil && binding.CaseRun.valid() &&
			(leaseBound || binding.LeaseID == "" && binding.LeaseRevision == 0) &&
			binding.Remote == nil && binding.InputArtifact == "" && !binding.Offline && !binding.ResolveDownload
	}
	if binding.CaseRun != nil {
		return false
	}
	control := controlTaskKind(kind)
	return requestIDPattern.MatchString(binding.Attempt) &&
		(leaseBound || (control || terminalOpenTaskKind(kind)) && binding.LeaseID == "" && binding.LeaseRevision == 0) &&
		(!binding.Offline || standardControlTask(kind)) && (!binding.ControlCleanupFailed || control) &&
		validBoardCommandPort(kind, binding.USBPort, serial) &&
		(binding.InputArtifact == "" || kind == serialBoardTask && artifactID.MatchString(binding.InputArtifact)) &&
		(!binding.ResolveDownload || kind == controlDownloadKind && !binding.Offline) &&
		(binding.Download == nil || binding.ResolveDownload && binding.Download.valid() && (binding.Download.IssuedAt > 0) == binding.Issued) &&
		(!binding.ResolveDownload || !binding.Issued || binding.Download != nil) &&
		validRemoteBoardAdmission(kind, binding.Remote)
}

func boardResources(serial, port string) []string {
	resources := []string{"board:" + serial}
	if port != "" {
		resources = append(resources, "board-test-usb:"+port)
	}
	return resources
}

// A channel-scoped SSH command borrows USB only until it has verified
// the host key and opened the SSH transport. The port is still recorded
// in the original binding and receipt. Whole-board jobs retain all holds.
func commandResources(serial, port, channel, lease string, issued bool) []string {
	if issued && channel == "ssh" {
		port = ""
	}
	resources := boardResources(serial, port)
	if channel != "" {
		resources[0] = channelResource(serial, channel, lease)
		if port != "" {
			resources[1] += ":" + lease
		}
	}
	return resources
}

// A lease can expire while checking a request. Its transition to recovery may
// commit even though the task is denied. Only check it before any task writes.
func boardTransaction[T any](ctx context.Context, db *sql.Conn, run func(*sql.Tx) (T, error)) (T, error) {
	var denied *boardLeaseExpiry
	value, err := desktopTransaction(ctx, db, func(tx *sql.Tx) (T, error) {
		value, err := run(tx)
		if errors.As(err, &denied) {
			return value, nil
		}
		return value, err
	})
	if err == nil && denied != nil {
		err = denied
	}
	return value, err
}

const boardSavedRequest = `SELECT coalesce(c.id,r.task_id),r.input_digest,coalesce(c.kind,t.kind) FROM flash_requests AS r
	JOIN tasks AS t ON t.id=r.task_id
	LEFT JOIN command_steps c ON c.session_id=t.id AND c.request_id=r.request_id AND c.result IS NOT NULL
	WHERE r.actor=? AND r.request_id=?`

const boardSingleTarget = `task_targets x ON x.task_id=t.id
	AND (SELECT count(*) FROM task_targets WHERE task_id=t.id)=1`

func boardRequestConflict() error {
	return &QueueFailure{409, "flash request ID was already used with different input"}
}

func matchBoardRequest(ctx context.Context, db *sql.Conn, needle boardRequestMatch) (*string, error) {
	if needle.Actor == "" || utf8.RuneCountInString(needle.Actor) > 80 ||
		needle.Kind != "" && needle.Kind != shellBoardTask && !terminalOpenTaskKind(needle.Kind) &&
			needle.Kind != uartIdentifyKind && needle.Kind != sshEnableKind && needle.Kind != serialRescueKind && needle.Kind != controlDownloadKind ||
		!requestIDPattern.MatchString(needle.RequestID) || !desktopDigest.MatchString(needle.InputDigest) {
		return nil, &QueueFailure{400, "invalid board task request"}
	}
	var id, digest, kind string
	err := db.QueryRowContext(ctx, boardSavedRequest, needle.Actor, needle.RequestID).Scan(&id, &digest, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !boundBoardTaskKind(kind) || (kind == shellBoardTask || terminalOpenTaskKind(kind) || kind == uartIdentifyKind || kind == sshEnableKind || kind == serialRescueKind || needle.Kind != "") && kind != needle.Kind ||
		subtle.ConstantTimeCompare([]byte(digest), []byte(needle.InputDigest)) != 1 {
		return nil, boardRequestConflict()
	}
	return &id, nil
}

const boardBoundConnection = `
	SELECT 1 FROM connection_identities AS c JOIN boards AS b ON b.serial=c.serial
	WHERE c.connection_id=? AND c.serial=?
	AND NOT EXISTS (SELECT 1 FROM identity_conflicts WHERE serial=c.serial)
	AND NOT EXISTS (SELECT 1 FROM events WHERE serial=c.serial AND action='serial-attachment-retired' AND detail=c.connection_id)`

func boardValidateTarget(ctx context.Context, tx journalReader, serial, connection string) error {
	var attached int
	err := tx.QueryRowContext(ctx, boardBoundConnection, connection, serial).Scan(&attached)
	if errors.Is(err, sql.ErrNoRows) {
		return &QueueFailure{409, "board connection identity changed"}
	}
	return err
}

func acceptBoard(ctx context.Context, db *sql.Conn, req boardAdmission) (desktopAdmissionResult, error) {
	channel, lease := "", ""
	if req.Proof != nil {
		channel, lease = req.Proof.Channel, req.Proof.ID
	}
	if channel != "" && (!stationlease.ValidChannel(channel) || req.Kind != channel+"-command" || req.Serial == "" ||
		req.Port != nil || req.CaseRun != nil) {
		return desktopAdmissionResult{}, deniedBoardLease("stale-lease")
	}
	if req.CommandSession && (!remoteBoardCommand(req.Kind) && req.Kind != serialBoardTask ||
		req.Serial == "" || req.ConnectionID == "" || req.Port != nil || req.CaseRun != nil || req.Proof == nil) {
		return desktopAdmissionResult{}, &QueueFailure{400, "command sessions require a board command and its lease"}
	}
	if req.IdentifyMaintainer && (req.Kind != uartIdentifyKind || !boardGrantActor.MatchString(req.Actor) || req.Identify == nil ||
		req.Identify.BootMarker != "" || req.Identify.ResetSlot != "" || req.Association != nil) {
		return desktopAdmissionResult{}, invalidUARTIdentify
	}
	if req.SerialCaseMaintainer && (req.Kind != serialBoardTask || req.Port == nil || !boardGrantActor.MatchString(req.Actor)) {
		return desktopAdmissionResult{}, &QueueFailure{403, "invalid port case grant"}
	}
	if req.DownloadMaintainer && (!req.ResolveDownload || !boardGrantActor.MatchString(req.Actor)) {
		return desktopAdmissionResult{}, &QueueFailure{403, "download target resolution requires a board maintainer grant"}
	}
	if req.Kind == sshEnableKind {
		if req.Actor != "web" {
			return desktopAdmissionResult{}, &QueueFailure{403, "only the web owner can enable SSH"}
		}
		if !taskReceiptID.MatchString(req.ConnectionID) {
			return desktopAdmissionResult{}, &QueueFailure{400, "invalid SSH enable connection"}
		}
	}
	admission := req.desktopAdmission
	if req.Port != nil {
		if !req.Port.valid(req.Kind) || req.Serial != "" || req.Proof != nil || req.Offline ||
			req.ResolveDownload || req.DownloadUSBOnly || req.USBPort != "" || req.Remote != nil ||
			req.SlotControl != nil || req.Identify != nil || req.Association != nil || req.SerialRescue != nil || req.CaseRun != nil {
			return desktopAdmissionResult{}, &QueueFailure{400, "invalid port task target"}
		}
		// Only the generic admission validator needs a nonempty serial.
		// Persist the live connection and leave the board serial empty.
		admission.Serial = req.ConnectionID
	}
	if req.DownloadUSBOnly {
		// A USB-only download is owner-only, requires no console connection.
		if req.Kind != controlDownloadKind || !req.ResolveDownload || req.Actor != "web" || req.DownloadMaintainer ||
			req.ConnectionID != "" || req.Offline || req.Proof != nil || req.USBPort != "" || req.Remote != nil ||
			req.SlotControl != nil || req.Identify != nil || req.Association != nil || req.SerialRescue != nil || req.CaseRun != nil {
			return desktopAdmissionResult{}, &QueueFailure{400, "invalid USB-only download request"}
		}
		// validateDesktopAdmission requires a non-empty ConnectionID; use the
		// serial as a stand-in. The real task_targets row stores empty string.
		admission.ConnectionID = req.Serial
	}
	if req.Association != nil && (req.Kind != uartIdentifyKind || req.Serial != "" || req.Identify == nil) {
		return desktopAdmissionResult{}, staleUARTAssociation
	}
	if req.SerialRescue != nil || req.Kind == serialRescueKind {
		if err := validateSerialRescueAdmission(req); err != nil {
			return desktopAdmissionResult{}, err
		}
		if req.Serial == "" {
			admission.Serial = req.ConnectionID
		}
	}
	if req.Identify != nil || req.Kind == uartIdentifyKind {
		if !validUARTTaskTarget(req.Kind, req.Serial, req.Proof != nil) || req.Actor != "web" && !req.IdentifyMaintainer ||
			req.Offline || req.ResolveDownload || req.Remote != nil || req.SlotControl != nil || req.CaseRun != nil ||
			req.Identify == nil || !req.Identify.valid() || !taskReceiptID.MatchString(req.ConnectionID) {
			return desktopAdmissionResult{}, invalidUARTIdentify
		}
		if req.Identify.BootMarker != "" && (req.Kind != uartIdentifyKind || req.Association != nil ||
			req.Serial != "" && req.Identify.BootMarker != req.Serial) {
			return desktopAdmissionResult{}, invalidUARTIdentify
		}
		if req.Identify.ResetSlot != "" && (req.Kind != uartIdentifyKind || req.Serial != "" || req.Association != nil) {
			return desktopAdmissionResult{}, invalidUARTIdentify
		}
		if req.Serial == "" {
			admission.Serial = req.ConnectionID
		}
	}
	if req.SlotControl != nil {
		if req.Actor != "web" || req.Serial != "" ||
			req.Proof != nil || req.Offline || req.ResolveDownload || req.Remote != nil ||
			!req.SlotControl.supports(req.Kind) || !taskReceiptID.MatchString(req.ConnectionID) {
			return desktopAdmissionResult{}, &QueueFailure{400, "invalid pending slot control target"}
		}
		// The ordinary validator still checks the actor, client, request ID,
		// connection generation, digest and queue capacity.
		admission.Serial = req.ConnectionID
	}
	if err := validateDesktopAdmission(admission); err != nil {
		return desktopAdmissionResult{}, err
	}
	control := controlTaskKind(req.Kind)
	shell := req.Kind == shellBoardTask
	if shell && req.CaseRun != nil && req.CaseRun.Maintainer && !boardGrantActor.MatchString(req.Actor) {
		return desktopAdmissionResult{}, &QueueFailure{403, "local cases require a single-board maintainer grant"}
	}
	if !validBoardCommandPort(req.Kind, req.USBPort, req.Serial) || req.Offline && !standardControlTask(req.Kind) ||
		shell != (req.CaseRun != nil) || shell && (!req.CaseRun.valid() || req.Actor != "web" && !req.CaseRun.Maintainer && req.Proof == nil) ||
		req.ResolveDownload && (req.Kind != controlDownloadKind || req.Offline || req.Actor != "web" && !req.DownloadMaintainer && req.Proof == nil) ||
		!validRemoteBoardAdmission(req.Kind, req.Remote) {
		return desktopAdmissionResult{}, &QueueFailure{400, "invalid board task kind or USB port"}
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (reply desktopAdmissionResult, err error) {
		snapshot := admissionSnapshot{Active: req.Active, Limit: req.Limit, Closing: req.Closing, SubmittedDigest: req.InputDigest}
		var savedKind string
		err = tx.QueryRowContext(ctx, boardSavedRequest, req.Actor, req.RequestID).
			Scan(&snapshot.ExistingID, &snapshot.ExistingDigest, &savedKind)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return reply, err
		}
		plan, err := admit(snapshot)
		if err != nil {
			return reply, err
		}
		switch plan.Action {
		case "replay":
			if savedKind != req.Kind {
				return reply, boardRequestConflict()
			}
			if req.Kind == controlDownloadKind {
				var origin, connection sql.NullString
				var replayUSBOnly bool
				err := tx.QueryRowContext(ctx, `SELECT
					(SELECT json_extract(document,'$.slot_control') FROM flash_details WHERE task_id=?),
					(SELECT connection_id FROM task_targets WHERE task_id=?),
					coalesce((SELECT json_extract(document,'$.usb_only') FROM flash_details WHERE task_id=?),0)`,
					plan.TaskID, plan.TaskID, plan.TaskID).Scan(&origin, &connection, &replayUSBOnly)
				if err != nil {
					return reply, err
				}
				var previous slotControlAdmission
				// Without a preselected UART, bind-uart moves the task target
				// from the admission key to the echoing UART. The admission key
				// derives from the request ID and digest, which already match.
				if replayUSBOnly != req.DownloadUSBOnly || origin.Valid != (req.SlotControl != nil) || req.SlotControl != nil &&
					(json.Unmarshal([]byte(origin.String), &previous) != nil || previous != *req.SlotControl ||
						connection.String != req.ConnectionID && !previous.AnyUART) {
					return reply, boardRequestConflict()
				}
			}
			if req.Kind == uartIdentifyKind && req.Identify != nil {
				if err := matchBootMarkerReplay(ctx, tx, plan.TaskID, req); err != nil {
					return reply, err
				}
			}
			if req.SerialRescue != nil {
				if err := matchSerialRescueReplay(ctx, tx, plan.TaskID, req); err != nil {
					return reply, err
				}
			}
			return desktopAdmissionResult{TaskID: plan.TaskID, Replayed: true}, nil
		case "conflict":
			return reply, boardRequestConflict()
		case "stopping":
			return reply, &QueueFailure{503, "collector is stopping"}
		case "busy":
			return reply, &QueueFailure{429, "too many active tasks"}
		}
		if req.Port != nil {
			if err := req.Port.validate(ctx, tx, req.ConnectionID, "", req.Kind); err != nil {
				return reply, err
			}
		} else if (req.Identify != nil || req.SerialRescue != nil) && req.Serial == "" {
			if err := validateUnboundUART(ctx, tx, req.ConnectionID, ""); err != nil {
				return reply, err
			}
		} else if req.SlotControl != nil {
			if err := req.SlotControl.validateTarget(ctx, tx, req.ConnectionID, ""); err != nil {
				return reply, err
			}
		} else if err := validateControlAttachment(ctx, tx, req.Serial, req.ConnectionID, req.Offline || req.DownloadUSBOnly); err != nil {
			return reply, err
		}
		if req.Identify != nil && req.Identify.BootMarker != "" {
			if err := validateBootMarkerBoard(ctx, tx, req.Serial, req.Identify.BootMarker); err != nil {
				return reply, err
			}
		}
		var caseRun *shellCaseRunBinding
		if shell {
			caseRun, err = acceptShellCaseRun(ctx, tx, *req.CaseRun)
			if err != nil {
				return reply, err
			}
		}
		client := req.ClientID
		if req.Actor != "web" {
			client = ""
		}
		now := desktopJournalTime()
		var association *uartAssociationBinding
		if req.Association != nil {
			association, err = admitUARTAssociation(ctx, tx, req, now)
			if err != nil {
				return reply, err
			}
		}
		// An unidentified UART has no board lease. Its previous slot
		// occupant's lease was checked along with its identity above.
		var sessionName string
		if req.SlotControl == nil && req.Serial != "" {
			// Command admission and dispatch share verifyCommandLease.
			if !boardCommandKind(req.Kind) {
				paths := linkTaskPaths(req.Kind)
				if req.Identify != nil && req.Identify.ResetSlot != "" {
					paths = []string{linkMaintenance}
				}
				if err := checkLinkPaths(ctx, tx, req.Serial, paths...); err != nil {
					return reply, err
				}
			}
			if terminalOpenTaskKind(req.Kind) && req.Identify == nil {
				err = checkTerminalLease(ctx, tx, req.Serial, req.Actor, client, req.Proof, now)
			} else if control || shell || terminalOpenTaskKind(req.Kind) || req.Kind == uartIdentifyKind || req.Kind == serialRescueKind {
				err = checkControlLease(ctx, tx, req.Serial, req.Actor, client, req.Proof, now)
			} else {
				sessionName, err = verifyCommandLease(ctx, tx, req.Serial, req.ConnectionID, req.Kind, req.Actor, client, req.Proof, now)
			}
			if err != nil {
				return reply, err
			}
		}
		var pendingTask string
		if err := tx.QueryRowContext(ctx, `SELECT t.id FROM tasks t JOIN task_targets x ON x.task_id=t.id
			WHERE t.kind IN (?,'file-upload','file-download','file-copy') AND t.state IN ('queued','running') AND x.serial=?
			AND (?=0 OR x.connection_id=?)
			ORDER BY t.created,t.id LIMIT 1`, desktopTaskKind, req.Serial, req.Port != nil, req.ConnectionID).Scan(&pendingTask); err == nil {
			return reply, &resourceTaskConflict{QueueFailure: &QueueFailure{423, "board task is still active"}, TaskID: pendingTask}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return reply, err
		}
		resources := commandResources(req.Serial, req.USBPort, channel, lease, false)
		if req.Port != nil {
			resources = req.Port.resources(req.ConnectionID)
		} else if req.SerialRescue != nil {
			if req.Serial != "" {
				if err := checkBoardHolds(ctx, tx, req.Serial); err != nil {
					return reply, err
				}
			}
			if err := serialRescueBusy(ctx, tx, req.SerialRescue.endpoint(), ""); err != nil {
				return reply, err
			}
			resources = req.SerialRescue.resources(req.Serial, req.ConnectionID)
		} else if req.Identify != nil {
			if req.Serial != "" {
				if err := checkBoardHolds(ctx, tx, req.Serial); err != nil {
					return reply, err
				}
			}
			identified := req.Serial
			if association != nil {
				identified = association.Serial
			}
			resources = req.Identify.resources(identified, req.ConnectionID)
		} else if req.SlotControl != nil {
			resources = req.SlotControl.resources(req.ConnectionID)
		} else if channel != "" || terminalOpenTaskKind(req.Kind) {
			if err := checkOperationHolds(ctx, tx, req.Serial, "", "", ""); err != nil {
				return reply, err
			}
		} else if err := checkBoardHolds(ctx, tx, req.Serial); err != nil {
			return reply, err
		} else if req.DownloadUSBOnly {
			// A board without console cannot be leased, but a USB-only download
			// still needs an idle board so it is the sole active task.
			if err := boardLeaseIdle(ctx, tx, req.Serial); err != nil {
				return reply, err
			}
		}
		if req.USBPort != "" {
			query := usbHoldQuery{port: req.USBPort}
			if stationlease.SharedChannel(channel) {
				query.serial, query.connection = req.Serial, req.ConnectionID
			}
			if blocker, err := query.holder(ctx, tx); err != nil {
				return reply, err
			} else if blocker != "" {
				return reply, &resourceTaskConflict{QueueFailure: &QueueFailure{423, "board or USB endpoint is reserved by another task"}, TaskID: blocker}
			}
		}
		for _, name := range resources {
			var held string
			err := tx.QueryRowContext(ctx, "SELECT task_id FROM flash_resource_holds WHERE resource=?", name).Scan(&held)
			if err == nil {
				busy := &QueueFailure{423, "board or USB endpoint is reserved by another task"}
				return reply, &resourceTaskConflict{QueueFailure: busy, TaskID: held}
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return reply, err
			}
		}
		if req.Remote != nil && req.Remote.Input != nil {
			if _, err := readRemoteBoardInput(ctx, tx, *req.Remote.Input, req.Actor, req.Serial, ""); err != nil {
				return reply, err
			}
		}
		accepted := boardTaskBinding{Attempt: req.RequestID, USBPort: req.USBPort, Offline: req.Offline, Remote: req.Remote, Identify: req.Identify,
			ResolveDownload: req.ResolveDownload, CaseRun: caseRun, SlotControl: req.SlotControl,
			Association: association, SerialRescue: req.SerialRescue, USBOnly: req.DownloadUSBOnly, Port: req.Port,
			IdentifyMaintainer: req.IdentifyMaintainer, SerialCaseMaintainer: req.SerialCaseMaintainer}
		if req.Proof != nil {
			accepted.LeaseID, accepted.LeaseRevision, accepted.LeaseChannel = req.Proof.ID, req.Proof.Generation, channel
			accepted.SessionName = sessionName
		}
		if req.CommandSession {
			if err := appendCommand(ctx, tx, req, client, plan.TaskID, now, &accepted); err != nil {
				return reply, err
			}
		}
		binding, err := json.Marshal(accepted)
		if err != nil {
			return reply, err
		}
		writes := []struct {
			statement string
			args      []any
		}{
			{`INSERT INTO tasks (id,kind,actor,client_id,state,progress,result,error,created,updated,cancel_requested)
				VALUES (?,?,?,?,'queued','{}','{"_task_outcome":"not-issued"}','',?,?,0)`,
				[]any{plan.TaskID, req.Kind, req.Actor, client, now, now}},
			{"INSERT INTO task_targets (task_id,serial,connection_id) VALUES (?,?,?)", []any{plan.TaskID, req.Serial, req.ConnectionID}},
			{"INSERT INTO flash_requests (actor,request_id,input_digest,task_id) VALUES (?,?,?,?)",
				[]any{req.Actor, req.RequestID, req.InputDigest, plan.TaskID}},
			{"INSERT INTO flash_details (task_id,document,next_event) VALUES (?,?,0)", []any{plan.TaskID, string(binding)}},
		}
		for _, item := range writes {
			if _, err := tx.ExecContext(ctx, item.statement, item.args...); err != nil {
				return reply, err
			}
		}
		if req.Serial != "" {
			if _, err := tx.ExecContext(ctx, "INSERT INTO task_board_targets(task_id,serial) VALUES(?,?)",
				plan.TaskID, req.Serial); err != nil {
				return reply, err
			}
		}
		for _, name := range resources {
			if _, err := tx.ExecContext(ctx, "INSERT INTO flash_resource_holds VALUES (?,?,'active',?)", name, plan.TaskID, now); err != nil {
				return reply, err
			}
		}
		// Enumeration participants take the station lock in the same
		// transaction as their board holds. Only slot identification uses
		// "the one new enumeration after the controller acknowledged" as
		// evidence, so only it is exclusive. A UART identification that
		// resets its slot reads the boot output of its own serial port; the
		// reset still re-enumerates USB, so it shares the lock.
		exclusive := req.SlotControl != nil
		resetsSlot := req.Identify != nil && req.Identify.ResetSlot != ""
		if exclusive || resetsSlot || controlTaskKind(req.Kind) {
			if err := claimUSBEnumeration(ctx, tx, plan.TaskID, "", exclusive, now); err != nil {
				return reply, err
			}
		}
		return desktopAdmissionResult{TaskID: plan.TaskID}, nil
	})
}

type commandFiles struct {
	StdoutID         string `json:"stdout_artifact_id"`
	StderrID         string `json:"stderr_artifact_id"`
	StdoutIncomplete bool   `json:"stdout_incomplete"`
	StderrIncomplete bool   `json:"stderr_incomplete"`
}

func (c commandFiles) validate(ctx context.Context, tx *sql.Tx, task, actor, serial string, linked, uart bool) error {
	if c == (commandFiles{}) {
		return nil
	}
	invalid := &QueueFailure{409, "invalid command output archive"}
	if !linked || uart && (c.StderrID != "" || c.StderrIncomplete) || c.StdoutID != "" && c.StdoutIncomplete || c.StderrID != "" && c.StderrIncomplete {
		return invalid
	}
	for name, id := range map[string]string{"stdout": c.StdoutID, "stderr": c.StderrID} {
		if id == "" {
			continue
		}
		if !artifactID.MatchString(id) {
			return invalid
		}
		a, err := readArtifact(ctx, tx, id)
		if err != nil {
			return err
		}
		if a.Actor != actor || a.Serial != serial || a.TaskID == nil || *a.TaskID != task || a.Name != task+"-"+name+".log" ||
			a.Direction != "download" || a.State != "available" || a.Received != a.Size || a.SHA256 == "" {
			return invalid
		}
	}
	return nil
}

type adbBoardReceipt struct {
	commandFiles
	remoteBoardEvidence
	Command              string             `json:"command"`
	CommandHMAC          string             `json:"command_hmac,omitempty"`
	State                string             `json:"state"`
	USBPort              string             `json:"usb_port"`
	ReservationID        *string            `json:"reservation_id"`
	BootID               string             `json:"boot_id,omitempty"`
	LeaseGeneration      int64              `json:"lease_generation,omitempty"`
	Stdout               string             `json:"stdout"`
	Stderr               string             `json:"stderr"`
	ExitCode             *uint8             `json:"exit_code"`
	IdentityChannel      string             `json:"identity_channel"`
	StartedAt            *float64           `json:"started_at"`
	FinishedAt           *float64           `json:"finished_at"`
	TransportID          *string            `json:"transport_id"`
	TransportEngine      string             `json:"transport_engine"`
	TransportReused      *bool              `json:"transport_reused,omitempty"`
	StdoutTruncatedBytes *uint64            `json:"stdout_truncated_bytes"`
	StderrTruncatedBytes *uint64            `json:"stderr_truncated_bytes"`
	ADBExitCode          *int               `json:"adb_exit_code"`
	SSHExitCode          *int               `json:"ssh_exit_code"`
	LoginSource          string             `json:"login_source,omitempty"`
	SerialWindow         *boardSerialWindow `json:"serial_window"`
}

type boardSerialWindow struct {
	ConnectionID string  `json:"connection_id"`
	StartOff     *uint64 `json:"start_off"`
}

func sshBoardIdentityProved(receipt adbBoardReceipt) bool {
	if receipt.SerialWindow == nil {
		return false
	}
	if receipt.USBPort == "" {
		return receipt.IdentityChannel == "uart" && receipt.TransportID == nil
	}
	return receipt.IdentityChannel == "adb" && receipt.TransportID != nil && *receipt.TransportID != ""
}

type boardResult struct {
	kind      string
	values    map[string]json.RawMessage
	receipt   adbBoardReceipt
	serial    *serialBoardReceipt
	sshEnable *sshEnableReceipt
	cleanup   *bool
}

func readBoardResult(raw json.RawMessage) (parsed boardResult, err error) {
	invalid := &QueueFailure{400, "invalid board task result"}
	if len(raw) == 0 || string(raw) == "null" {
		return parsed, nil
	}
	if len(raw) > maxSerialResultBytes || json.Unmarshal(raw, &parsed.values) != nil || len(parsed.values) == 0 {
		return parsed, invalid
	}
	for key, value := range parsed.values {
		switch key {
		case "cleanup_confirmed":
			var clean bool
			if string(value) == "null" || json.Unmarshal(value, &clean) != nil {
				return parsed, invalid
			}
			parsed.cleanup = &clean
		case "adb_receipt", "ssh_receipt", "serial_receipt", "ssh_enable_receipt":
			if parsed.kind != "" {
				return parsed, invalid
			}
			switch key {
			case "adb_receipt":
				parsed.kind = adbBoardTask
			case "ssh_receipt":
				parsed.kind = sshBoardTask
			case "serial_receipt":
				parsed.kind = serialBoardTask
			case "ssh_enable_receipt":
				parsed.kind = sshEnableKind
			}
		case "reservation_id":
		default:
			return parsed, invalid
		}
	}
	if parsed.kind == sshEnableKind {
		if len(raw) > maxBoardResultBytes {
			return parsed, invalid
		}
		if _, err := strictjson.Decode(raw); err != nil {
			return parsed, invalid
		}
		receipt, ok := parseSSHEnableReceipt(parsed.values["ssh_enable_receipt"])
		if !ok {
			return parsed, invalid
		}
		parsed.sshEnable = &receipt
		parsed.receipt = adbBoardReceipt{Command: sshEnableKind, State: receipt.State, SerialWindow: receipt.SerialWindow, USBPort: receipt.USBPort}
		return parsed, nil
	}
	if parsed.kind == serialBoardTask {
		receipt, serial, ok := parseSerialBoardReceipt(parsed.values["serial_receipt"])
		if !ok {
			return parsed, invalid
		}
		parsed.receipt, parsed.serial = receipt, serial
		return parsed, nil
	}
	remote := parsed.values[boardReceiptKey(parsed.kind)]
	decoder := json.NewDecoder(bytes.NewReader(remote))
	decoder.DisallowUnknownFields()
	if !canonicalBoardReceiptFields(remote) || decoder.Decode(&parsed.receipt) != nil ||
		!parsed.receipt.remoteBoardEvidence.valid() ||
		(parsed.receipt.BootID != "" || parsed.receipt.LeaseGeneration != 0) &&
			(parsed.kind != adbBoardTask || !rtcBootID.MatchString(parsed.receipt.BootID) || parsed.receipt.LeaseGeneration <= 0 || parsed.receipt.ReservationID == nil) ||
		len(raw) > maxBoardResultBytes && parsed.receipt.InputSize == nil ||
		parsed.kind == sshBoardTask && parsed.receipt.ADBExitCode != nil ||
		parsed.kind == adbBoardTask && (parsed.receipt.SSHExitCode != nil || parsed.receipt.LoginSource != "" || parsed.receipt.TransportReused != nil) ||
		!validReceiptCommand(parsed.receipt.Command, parsed.receipt.CommandHMAC) ||
		len(parsed.receipt.Stdout) > 3*4096 || len(parsed.receipt.Stderr) > 3*4096 {
		return parsed, invalid
	}
	switch parsed.receipt.LoginSource {
	case "", "key", "saved", "profile", "job":
	default:
		return parsed, invalid
	}
	switch parsed.receipt.State {
	case "transport-unavailable":
		if parsed.receipt.StartedAt != nil || parsed.receipt.FinishedAt == nil || parsed.receipt.ExitCode != nil {
			return parsed, invalid
		}
	case "checking", "unavailable", "running", "exited", "rejected", "auth-failed", "disconnected", "cancelled", "timed-out", "unconfirmed":
	default:
		return parsed, invalid
	}
	return parsed, nil
}

func validReceiptCommand(command, tag string) bool {
	return command != "" && len(command) <= 2048 &&
		(tag == "" || command == stationshell.HiddenWirelessCommand && desktopDigest.MatchString(tag))
}

func canonicalBoardReceiptFields(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return false
	}
	for name, field := range fields {
		if (!canonicalRegistryField(name) && name != "stdin_sha256") || ((name == "serial_window" || name == "titanx") && !canonicalBoardReceiptFields(field)) {
			return false
		}
	}
	return true
}

const SSHRootLoginDenied = "板卡拒绝了 root 的 SSH 登录，请检查是否允许 root 密码登录，或在本板的 SSH 设置中保存可登录的普通账号"

func boardRecordedError(value string, cancelled bool) string {
	if state, ok := strings.CutPrefix(value, "sshd 未能启动: "); ok && SSHEnableServiceState(state) {
		return value
	}
	switch value {
	case SerialInputMismatch, SerialInputCheckTimeout, SerialInputFrameTimeout:
		return value
	case SerialCommandMismatch, SerialCheckTimeout, SerialInputBusy, "串口用例命令退出码非零", "串口用例未找到预期输出", "请先在接口串口终端手动登录 Shell", "用例已更新，重新选择后再运行":
		return value
	case "SSH 服务状态回执未确认", "串口未进入可用 Shell，SSH 启用命令未执行",
		SSHKeyStorageError, SSHKeyLoginDenied, SSHKeyWriteFailed, SSHKeyPermissions, SSHKeyNoUser, SSHKeyChanged,
		SSHKeyUnsupported, SSHKeyVerifyFailed, SSHKeyUnconfirmed, SSHKeyNoConsole, SSHKeyNoAddress:
		return value
	case "板卡串口连接已变化，命令未执行", "USB 调试接线配置已变化，命令未执行", "原 USB 调试连接不可用，命令未执行",
		"板卡已重新启动，命令未执行", "控制机无法准备 ADB 原生命令通道，命令未执行", "控制机无法启动 ADB，命令未执行",
		"ADB 未收到退出回执，请从串口核对原命令", "板端身份或启动编号已变化，命令未执行", "ADB 已停止等待，板端结果未知",
		"控制机无法启动 SSH，命令未执行", "SSH 未收到退出回执，请从串口核对原命令", "SSH 已停止等待，板端结果未知",
		"无法通过已绑定的 USB 连接核对 SSH 主机公钥", "未读到与本板身份匹配的 SSH 主机公钥",
		"本板暂无可用的 SSH 地址", "无法建立经主机公钥验证的 SSH 连接", "请先在本板的 SSH 设置保存登录信息",
		"命令输入文件校验失败", SSHRootLoginDenied,
		"板卡拒绝了 DeckLab 已保存的 SSH 账号，请在本板的 SSH 设置中重新连接并保存", "板卡拒绝了本次 SSH 登录，请检查账号及 sshd 的登录策略",
		"板卡串口连接或身份已变化", "串口未收到板端退出回执，请从原串口核对",
		"等待板子完整响应超时", "板子不在 shell 提示符,且自动登录失败(可能需要手动处理)",
		"board connection identity changed", "board execution lease no longer matches the accepted task",
		"worker could not start":
		return value
	}
	if cancelled {
		return "task cancelled"
	}
	return "board command failed"
}

func boardCleanup(value map[string]json.RawMessage) *bool {
	var confirmed *bool
	_ = json.Unmarshal(value["cleanup_confirmed"], &confirmed)
	return confirmed
}

func sameBoardReceipt(previous, current json.RawMessage) bool {
	before, err := strictjson.Decode(previous)
	if err != nil {
		return false
	}
	after, err := strictjson.Decode(current)
	return err == nil && reflect.DeepEqual(before, after)
}

func changeBoard(ctx context.Context, db *sql.Conn, req boardTransition) (bool, error) {
	if req.SerialRescue {
		return changeSerialRescue(ctx, db, req)
	}
	if req.Identify {
		return changeUARTIdentify(ctx, db, req)
	}
	if req.TerminalOpen {
		return changeTerminalOpenTask(ctx, db, req)
	}
	if req.ShellCase && !req.Control {
		return changeShellCaseRun(ctx, db, req)
	}
	if req.Control {
		return changeControlTask(ctx, db, req)
	}
	invalid := &QueueFailure{400, "invalid board task transition"}
	if !taskReceiptID.MatchString(req.TaskID) || utf8.RuneCountInString(req.Error) > 2048 ||
		(req.Event != "fail" && (req.Error != "" || req.Cancelled || req.Entered)) ||
		(req.Event != "issue" && req.Event != "stage-input" && req.Event != "discard-input" && req.Proof != nil) ||
		(req.Event == "stage-input") != (req.ArtifactID != "") ||
		(req.Progress != nil && (req.Event != "update" || req.Result != nil || req.Outcome != "")) {
		return false, invalid
	}
	parsed, err := readBoardResult(req.Result)
	if err != nil {
		return false, err
	}
	switch req.Event {
	case "stage-input":
		if req.Outcome != "" || parsed.cleanup == nil || *parsed.cleanup || parsed.receipt.State != "staging-input" ||
			!artifactID.MatchString(req.ArtifactID) || parsed.serial.InputTransfer != nil {
			return false, invalid
		}
	case "discard-input":
		if req.Outcome != "" || parsed.cleanup == nil || !*parsed.cleanup || parsed.receipt.State != "input-discarded" {
			return false, invalid
		}
	case "issue":
		if req.Outcome != "" || parsed.cleanup == nil || *parsed.cleanup || parsed.receipt.State != "running" {
			return false, invalid
		}
		if parsed.kind == sshBoardTask && !sshBoardIdentityProved(parsed.receipt) {
			return false, invalid
		}
	case "update":
		if (parsed.values == nil && req.Progress == nil) || (req.Outcome == "" && parsed.cleanup != nil && *parsed.cleanup) ||
			(req.Outcome != "" && req.Outcome != "not-issued" && req.Outcome != "observed") {
			return false, invalid
		}
	case "retain":
		if req.Outcome != "" || parsed.kind != serialBoardTask && parsed.kind != sshEnableKind || parsed.cleanup == nil || *parsed.cleanup ||
			(parsed.receipt.State != "unconfirmed" && parsed.receipt.State != "input-unconfirmed") {
			return false, invalid
		}
	case "complete":
		if req.Outcome != "" || parsed.cleanup == nil || !*parsed.cleanup ||
			parsed.receipt.State != "exited" || parsed.receipt.ExitCode == nil && (parsed.sshEnable == nil || !parsed.sshEnable.successful()) {
			return false, invalid
		}
	case "fail":
		if req.Outcome != "" || parsed.values != nil {
			return false, invalid
		}
	default:
		return false, invalid
	}
	return boardTransaction(ctx, db, func(tx *sql.Tx) (bool, error) {
		row := request{Event: req.Event, Cancelled: req.Cancelled, Entered: req.Entered}
		var saved sql.NullString
		var actor, client, serial, connection, document string
		var cancelled bool
		err := tx.QueryRowContext(ctx, `SELECT t.kind,t.state,t.result,t.cancel_requested,t.actor,t.client_id,x.serial,x.connection_id,d.document
			FROM tasks t JOIN `+boardSingleTarget+` JOIN flash_details d ON d.task_id=t.id
			WHERE t.id=?`, req.TaskID).
			Scan(&row.Kind, &row.State, &saved, &cancelled, &actor, &client, &serial, &connection, &document)
		if errors.Is(err, sql.ErrNoRows) || err == nil && !boardCommandKind(row.Kind) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		if (parsed.kind != "" && parsed.kind != row.Kind) || (req.Progress != nil && row.Kind != serialBoardTask) ||
			(row.Kind == sshEnableKind && req.Event == "update" && req.Outcome != "observed") {
			return false, invalid
		}
		var binding boardTaskBinding
		if json.Unmarshal([]byte(document), &binding) != nil || !binding.valid(serial, row.Kind) {
			return false, &QueueFailure{409, "board task requires original registry owner"}
		}
		previous, err := readJournalResult(saved)
		if err != nil {
			return false, err
		}
		row.Outcome = journalOutcome(previous)
		row.CleanupConfirmed = boardCleanup(previous)
		now := desktopJournalTime()
		resources := binding.controlResources(serial, connection)
		reservationID := binding.LeaseID
		if binding.Port != nil {
			reservationID = req.TaskID // the UART reservation belongs to this task
		}
		staged := binding.InputArtifact != ""
		if req.Event == "issue" || req.Event == "stage-input" || req.Event == "discard-input" {
			// Discard is allowed after cancellation, but can only attest cleanup
			// on the still-current lease and attachment that created the input.
			if cancelled && req.Event != "discard-input" {
				return false, &QueueFailure{409, "task cancelled"}
			}
			if row.State != "running" || binding.Issued ||
				(!staged && row.Outcome != "not-issued" || staged && row.Outcome != "issued") ||
				(req.Event == "stage-input" && staged || req.Event == "discard-input" && !staged) {
				return false, &QueueFailure{409, "task changed before dispatch"}
			}
			if binding.Port != nil {
				if req.Proof != nil {
					return false, invalid
				}
				if err := binding.Port.validate(ctx, tx, connection, req.TaskID, row.Kind); err != nil {
					return false, err
				}
			} else if req.Proof == nil || req.Proof.ID != binding.LeaseID || req.Proof.Generation != binding.LeaseRevision || req.Proof.Channel != binding.LeaseChannel {
				return false, &QueueFailure{423, "board execution lease no longer matches the accepted task"}
			} else if err := boardValidateTarget(ctx, tx, serial, connection); err != nil {
				return false, err
			} else if name, err := verifyCommandLease(ctx, tx, serial, connection, row.Kind, actor, client, req.Proof, now); err != nil {
				return false, err
			} else if name != binding.SessionName {
				return false, deniedBoardLease("stale-lease")
			}
			for _, name := range resources {
				var held int
				err := tx.QueryRowContext(ctx, `SELECT 1 FROM flash_resource_holds
					WHERE resource=? AND task_id=? AND state='active'`, name, req.TaskID).Scan(&held)
				if errors.Is(err, sql.ErrNoRows) {
					return false, &QueueFailure{423, "board task no longer owns both resources"}
				}
				if err != nil {
					return false, err
				}
			}
		} else if row.State != "queued" && row.State != "running" {
			return false, nil
		}
		if req.Progress != nil {
			var savedReceipt serialBoardReceipt
			serialProgress := validSerialCommandProgress(req.Progress)
			stagingProgress := staged && !binding.Issued && row.Outcome == "issued" &&
				json.Unmarshal(previous["serial_receipt"], &savedReceipt) == nil &&
				savedReceipt.validInputProgress(req.Progress, serial, connection)
			if !serialProgress && !stagingProgress {
				return false, invalid
			}
			_, err := tx.ExecContext(ctx, "UPDATE tasks SET progress=?,updated=? WHERE id=?", string(req.Progress), now, req.TaskID)
			return err == nil, err
		}
		value := previous
		receiptKey := boardReceiptKey(row.Kind)
		if parsed.values != nil {
			if parsed.receipt.USBPort != binding.USBPort || (parsed.receipt.SerialWindow != nil &&
				(parsed.receipt.SerialWindow.ConnectionID != connection || parsed.receipt.SerialWindow.StartOff == nil)) {
				return false, &QueueFailure{409, "board receipt target changed"}
			}
			if parsed.receipt.ReservationID != nil && *parsed.receipt.ReservationID != reservationID ||
				parsed.receipt.LeaseGeneration != 0 && parsed.receipt.LeaseGeneration != binding.LeaseRevision {
				return false, &QueueFailure{409, "board receipt lease changed"}
			}
			if raw := parsed.values["reservation_id"]; raw != nil {
				var reservation string
				if json.Unmarshal(raw, &reservation) != nil || reservation != reservationID {
					return false, &QueueFailure{409, "board receipt lease changed"}
				}
			}
			if row.CleanupConfirmed != nil && *row.CleanupConfirmed && (parsed.cleanup == nil || !*parsed.cleanup) {
				return false, &QueueFailure{409, "board cleanup evidence cannot be withdrawn"}
			}
			if (binding.Issued || staged) && parsed.cleanup == nil {
				return false, &QueueFailure{409, "board receipt is missing cleanup evidence"}
			}
			if row.Kind == sshBoardTask && binding.Issued && !sshBoardIdentityProved(parsed.receipt) {
				return false, &QueueFailure{409, "SSH receipt identity channel changed"}
			}
			if raw := previous[receiptKey]; raw != nil {
				var savedReceipt adbBoardReceipt
				if json.Unmarshal(raw, &savedReceipt) != nil || row.Kind != sshEnableKind &&
					(savedReceipt.Command != parsed.receipt.Command || savedReceipt.CommandHMAC != parsed.receipt.CommandHMAC) {
					return false, &QueueFailure{409, "board receipt command changed"}
				}
				if row.Kind == sshEnableKind {
					saved, ok := parseSSHEnableReceipt(raw)
					if !ok || !saved.sameOperation(*parsed.sshEnable) {
						return false, &QueueFailure{409, "SSH enable receipt start changed"}
					}
				}
				if (row.Kind == serialBoardTask || row.Kind == sshBoardTask || row.Kind == sshEnableKind) && (binding.Issued || staged) &&
					(savedReceipt.SerialWindow == nil || savedReceipt.SerialWindow.StartOff == nil ||
						parsed.receipt.SerialWindow == nil ||
						*savedReceipt.SerialWindow.StartOff != *parsed.receipt.SerialWindow.StartOff) {
					return false, &QueueFailure{409, "board receipt serial window changed"}
				}
				if row.Kind == sshBoardTask && binding.Issued && (!reflect.DeepEqual(savedReceipt.TransportID, parsed.receipt.TransportID) ||
					!reflect.DeepEqual(savedReceipt.TransportReused, parsed.receipt.TransportReused)) {
					return false, &QueueFailure{409, "SSH receipt identity channel changed"}
				}
				if row.Kind == sshBoardTask && (binding.Issued || savedReceipt.LoginSource != "") && savedReceipt.LoginSource != parsed.receipt.LoginSource {
					return false, &QueueFailure{409, "SSH receipt login source changed"}
				}
			}
			if parsed.sshEnable != nil && parsed.sshEnable.State == "exited" {
				if parsed.sshEnable.KeyAction == "" {
					parsed.values["sshd"] = json.RawMessage(strconv.Quote(parsed.sshEnable.Service))
				}
				parsed.values["ok"] = json.RawMessage(strconv.FormatBool(parsed.sshEnable.successful()))
			}
			if err := parsed.receipt.commandFiles.validate(ctx, tx, req.TaskID, actor, serial, parsed.receipt.TitanX != nil, parsed.serial != nil); err != nil {
				return false, err
			}
			if parsed.serial != nil {
				if err := checkSerialInput(ctx, tx, req, *parsed.serial, previous[receiptKey], binding, actor, serial, connection); err != nil {
					return false, err
				}
			}
			if remoteBoardCommand(row.Kind) {
				if err := checkRemoteBoardEvidence(ctx, tx, req, parsed.receipt, previous[receiptKey], binding, actor, serial); err != nil {
					return false, err
				}
			}
			value = parsed.values
		}
		state, outcome := row.State, row.Outcome
		terminal := req.Event == "complete" || req.Event == "fail"
		switch req.Event {
		case "stage-input":
			outcome = "issued"
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details SET document=json_set(document,
				'$.board_input_artifact',?) WHERE task_id=?`, req.ArtifactID, req.TaskID); err != nil {
				return false, err
			}
		case "discard-input":
			outcome = "not-issued"
		case "issue":
			outcome = "issued"
			if binding.LeaseChannel == "ssh" && binding.USBPort != "" {
				// The verified SSH transport now carries all command I/O.
				// Change the temporary hold in the dispatch transaction so
				// crash recovery sees either the complete old or new set.
				if _, err := tx.ExecContext(ctx, `DELETE FROM flash_resource_holds
					WHERE task_id=? AND state='active' AND resource=?`, req.TaskID, "board-test-usb:"+binding.USBPort+":"+binding.LeaseID); err != nil {
					return false, err
				}
			}
			if row.Kind == sshEnableKind {
				if _, err := tx.ExecContext(ctx, `INSERT INTO events (serial,ts,actor,action,detail)
					VALUES (?,?,?,'ssh-enable',?)`, serial, now, actor, req.TaskID); err != nil {
					return false, err
				}
			}
			if _, err := tx.ExecContext(ctx, `UPDATE flash_details
				SET document=json_set(document,'$.board_dispatch_issued',json('true')) WHERE task_id=?`, req.TaskID); err != nil {
				return false, err
			}
		case "update":
			if req.Outcome != "" {
				observed := req.Outcome == "observed" && parsed.receipt.State == "exited" &&
					(parsed.sshEnable != nil || parsed.receipt.ExitCode != nil)
				rejected := req.Outcome == "not-issued" && (parsed.receipt.State == "rejected" || parsed.receipt.State == "unavailable")
				if !binding.Issued || row.State != "running" || row.Outcome != "issued" ||
					parsed.cleanup == nil || !*parsed.cleanup || !(observed || rejected) {
					return false, &QueueFailure{409, "board task has no matching dispatch receipt"}
				}
				outcome = req.Outcome
			}
		case "retain":
			phaseMatches := binding.Issued && parsed.receipt.State == "unconfirmed" ||
				staged && !binding.Issued && parsed.receipt.State == "input-unconfirmed"
			if !phaseMatches || row.State != "running" || row.Outcome != "issued" {
				return false, &QueueFailure{409, "board task has no matching dispatch receipt"}
			}
			outcome = "unknown"
			if err := finishBoardHolds(ctx, tx, req.TaskID, now, false); err != nil {
				return false, err
			}
		case "complete", "fail":
			if req.Event == "complete" && (row.State != "running" || row.Outcome != "observed" ||
				row.CleanupConfirmed == nil || !*row.CleanupConfirmed || !sameBoardReceipt(previous[receiptKey], value[receiptKey])) {
				return false, &QueueFailure{409, "board task has no confirmed exit receipt"}
			}
			plan, err := decide(row)
			if err != nil {
				return false, err
			}
			state, outcome = plan.State, plan.Outcome
			if row.Kind == sshEnableKind && row.Outcome == "observed" && row.CleanupConfirmed != nil && *row.CleanupConfirmed {
				outcome = "observed"
			}
		}
		value["reservation_id"] = json.RawMessage(strconv.Quote(reservationID))
		value["_task_outcome"] = json.RawMessage(strconv.Quote(outcome))
		encoded, err := json.Marshal(value)
		if err != nil {
			return false, err
		}
		limit := maxBoardResultBytes
		if row.Kind == serialBoardTask || binding.Remote != nil && binding.Remote.Input != nil {
			limit = maxSerialResultBytes
		}
		if len(encoded) > limit {
			return false, &QueueFailure{413, "board task result too large"}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET state=?,result=?,updated=?,
			error=CASE WHEN ?='fail' THEN ? ELSE error END WHERE id=?`, state, string(encoded), now, req.Event,
			boardRecordedError(req.Error, req.Cancelled), req.TaskID); err != nil {
			return false, err
		}
		if terminal {
			confirmed := row.CleanupConfirmed != nil && *row.CleanupConfirmed
			if err := finishBoardHolds(ctx, tx, req.TaskID, now, confirmed || (!binding.Issued && !staged && row.Outcome == "not-issued")); err != nil {
				return false, err
			}
			if binding.CommandSessionID != "" && state == "completed" && outcome == "observed" && confirmed && parsed.receipt.ExitCode != nil {
				if err := archiveCommand(ctx, tx, req.TaskID, binding, *parsed.receipt.ExitCode); err != nil {
					return false, err
				}
			}
		}
		return true, nil
	})
}

func finishBoardHolds(ctx context.Context, tx *sql.Tx, taskID string, now float64, release bool) error {
	// The station-wide enumeration lock never survives the task. Its physical
	// holds may still need manual recovery, which is tracked separately.
	if err := releaseUSBEnumeration(ctx, tx, taskID); err != nil {
		return err
	}
	if release {
		_, err := tx.ExecContext(ctx, "DELETE FROM flash_resource_holds WHERE task_id=? AND state='active'", taskID)
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE flash_resource_holds SET state='recovery',updated=? WHERE task_id=? AND state='active'", now, taskID)
	return err
}

// RecoverBoard runs before task intake. The candidate may only repair its own
// unfinished tasks and must never replay a command or retain a live old lease.
func RecoverBoard(ctx context.Context, db *sql.Conn) (int, error) {
	return recoverStationTasks(ctx, db, false, nil)
}

// RecoverStation recovers both task families before serving either runtime.
func RecoverStation(ctx context.Context, db *sql.Conn) (int, error) {
	return recoverStationTasks(ctx, db, true, nil)
}

func recoverStationTasks(ctx context.Context, db *sql.Conn, desktopEnabled bool, handoff map[string]bool) (int, error) {
	return boardTransaction(ctx, db, func(tx *sql.Tx) (int, error) {
		// Every authenticated UART write checks for an attachment retirement.
		// Create the index at startup, including for registries that have never switched boards.
		if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS retired_serial_attachment
			ON events(detail) WHERE action='serial-attachment-retired'`); err != nil {
			return 0, err
		}
		if err := ensurePortIntervals(ctx, tx); err != nil {
			return 0, err
		}
		// Remove lock rows that earlier development builds kept in
		// flash_resource_holds before the restart paths count a task's holds.
		if err := sweepUSBEnumeration(ctx, tx); err != nil {
			return 0, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT t.id,t.kind,t.state,t.result,d.document,x.serial
			FROM tasks t LEFT JOIN flash_details d ON d.task_id=t.id LEFT JOIN `+boardSingleTarget+`
			WHERE t.state IN ('queued','running') AND t.kind<>'command-session'`)
		if err != nil {
			return 0, err
		}
		defer rows.Close()
		type recovery struct {
			id, result string
			release    bool
			batch      bool
		}
		var pending []recovery
		var interruptedProbes, interruptedEEPROMReads []string
		var interruptedPreparations, interruptedExecutions, interruptedStreams, interruptedPriorities []string
		var interruptedImages, interruptedRAMBoots []string
		var interruptedPreviews []string
		var interruptedTeamRuns []string
		var interruptedCalibrations []string
		for rows.Next() {
			var id string
			row := request{Event: "restart"}
			var saved, metadata, serial sql.NullString
			if err := rows.Scan(&id, &row.Kind, &row.State, &saved, &metadata, &serial); err != nil {
				return 0, err
			}
			if row.Kind == flashProbeKind && metadata.Valid {
				if validFlashEEPROMQueueRow(id, metadata.String) {
					interruptedEEPROMReads = append(interruptedEEPROMReads, id)
					continue
				}
				var probe flashProbeDetails
				if json.Unmarshal([]byte(metadata.String), &probe) == nil && probe.valid(id) {
					interruptedProbes = append(interruptedProbes, id)
					continue
				}
			}
			if row.Kind == flashPrepareKind && metadata.Valid && validFlashExecuteQueueRow(id, metadata.String) {
				interruptedExecutions = append(interruptedExecutions, id)
				continue
			}
			if row.Kind == flashPrepareKind && metadata.Valid && validFlashStreamQueueRow(id, metadata.String) {
				interruptedStreams = append(interruptedStreams, id)
				continue
			}
			if row.Kind == flashPreviewKind && metadata.Valid && validFlashPreviewQueueRow(id, metadata.String) {
				interruptedPreviews = append(interruptedPreviews, id)
				continue
			}
			if row.Kind == flashPrepareKind && metadata.Valid && validFlashPriorityQueueRow(id, metadata.String) {
				interruptedPriorities = append(interruptedPriorities, id)
				continue
			}
			if row.Kind == flashPrepareKind && metadata.Valid && validFlashCalibrationQueueRow(id, metadata.String) {
				interruptedCalibrations = append(interruptedCalibrations, id)
				continue
			}
			if row.Kind == flashPrepareKind && metadata.Valid && validFlashPrepareQueueRow(id, metadata.String) {
				interruptedPreparations = append(interruptedPreparations, id)
				continue
			}
			if row.Kind == ramBootKind && metadata.Valid && validRamBootQueueRow(id, metadata.String) {
				interruptedRAMBoots = append(interruptedRAMBoots, id)
				continue
			}
			if row.Kind == imagePrepareKind && metadata.Valid {
				var preparation imagePrepareDetails
				if json.Unmarshal([]byte(metadata.String), &preparation) == nil && preparation.valid(id) {
					interruptedImages = append(interruptedImages, id)
					continue
				}
			}
			if metadata.Valid && serial.Valid && teamRunKind(row.Kind) {
				if _, ok := decodeTeamDetails(metadata.String, row.Kind, serial.String); ok {
					interruptedTeamRuns = append(interruptedTeamRuns, id)
					continue
				}
			}
			var binding boardTaskBinding
			stationTask := row.Kind == "image-download" || row.Kind == "case-plan" || desktopEnabled && (row.Kind == desktopTaskKind || transferTaskKind(row.Kind))
			if !stationTask {
				if !boundBoardTaskKind(row.Kind) || !metadata.Valid || !serial.Valid ||
					json.Unmarshal([]byte(metadata.String), &binding) != nil || !binding.valid(serial.String, row.Kind) {
					return 0, &QueueFailure{409, "other unfinished tasks require the original registry owner"}
				}
			}
			value, err := readJournalResult(saved)
			if err != nil {
				return 0, err
			}
			row.Outcome = journalOutcome(value)
			if boundBoardTaskKind(row.Kind) {
				row.CleanupConfirmed = boardCleanup(value)
			}
			if (terminalOpenTaskKind(row.Kind) || row.Kind == uartIdentifyKind) && binding.Issued && row.CleanupConfirmed == nil {
				value["cleanup_confirmed"] = json.RawMessage(`false`)
			}
			plan, err := decide(row)
			if err != nil {
				return 0, err
			}
			if row.Kind == serialRescueKind {
				result := serialRescueFailure(binding.Issued)
				if err := writeSerialRescueResult(value, result); err != nil {
					return 0, err
				}
				plan.Outcome = result.Status
				value["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(!binding.Issued))
			}
			// A committed bind already proves what was found, even if the worker
			// stopped before updating the live device and acknowledging the task.
			identified := row.Kind == uartIdentifyKind && row.Outcome == "observed" &&
				row.CleanupConfirmed != nil && *row.CleanupConfirmed
			if identified {
				plan.Outcome = "observed"
			}
			downloadStopped := controlTaskKind(row.Kind) && binding.Download != nil && binding.Download.Stopped && !binding.ControlCleanupFailed
			if downloadStopped {
				plan.Outcome = stoppedControlDownloadOutcome(*binding.Download)
				value["cleanup_confirmed"] = json.RawMessage(`true`)
			}
			caseStopped := row.Kind == shellBoardTask && !binding.CaseRun.Pending
			if row.Kind == shellBoardTask {
				value["cleanup_confirmed"] = json.RawMessage(strconv.FormatBool(caseStopped))
				if caseStopped {
					plan.Outcome = row.Outcome
				} else {
					binding.RecoveryRequired = true
					doc, err := json.Marshal(binding)
					if err != nil {
						return 0, err
					}
					if _, err := tx.ExecContext(ctx, "UPDATE flash_details SET document=? WHERE task_id=?", string(doc), id); err != nil {
						return 0, err
					}
				}
			}
			value["_task_outcome"] = json.RawMessage(strconv.Quote(plan.Outcome))
			encoded, err := json.Marshal(value)
			if err != nil {
				return 0, err
			}
			confirmed := row.CleanupConfirmed != nil && *row.CleanupConfirmed
			// For a batch task, cleanup_confirmed=false is set at prepare-slot
			// (before any command) so v1.19.184 recovery can offer manual
			// release. This build's recovery looks directly at whether the
			// current slot's controller result is empty to decide release,
			// rather than relying on the batch-level outcome.
			batchUnissued := binding.Batch != nil && binding.Batch.Current != nil && binding.Batch.Current.Controller == ""
			release := remoteBoardCommand(row.Kind) && plan.Hold == "release" && (!binding.Issued || confirmed) ||
				(row.Kind == serialBoardTask || row.Kind == sshEnableKind) && (confirmed || !binding.Issued && binding.InputArtifact == "" && row.Outcome == "not-issued") ||
				controlTaskKind(row.Kind) && !binding.Issued && ((row.CleanupConfirmed == nil && row.Outcome == "not-issued") || batchUnissued) ||
				downloadStopped || caseStopped || row.Kind == serialRescueKind && !binding.Issued || (terminalOpenTaskKind(row.Kind) || row.Kind == uartIdentifyKind) && (!binding.Issued || confirmed)
			pending = append(pending, recovery{id, string(encoded), release, binding.Batch != nil})
		}
		if err := rows.Err(); err != nil {
			return 0, err
		}
		if err := rows.Close(); err != nil {
			return 0, err
		}
		now := desktopJournalTime()
		// Check idleness before recovery removes interrupted jobs and their holds.
		if err := fenceRestartLeases(ctx, tx, now, handoff); err != nil {
			return 0, err
		}
		for _, id := range interruptedTeamRuns {
			if err := restartTeamRun(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedRAMBoots {
			if err := restartRamBoot(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedPreviews {
			if err := restartFlashPreview(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedImages {
			if err := restartImagePreparation(ctx, tx, id); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedExecutions {
			if err := restartFlashExecute(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedStreams {
			if err := restartFlashStream(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedPriorities {
			if err := restartFlashPriority(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedCalibrations {
			if err := restartFlashCalibration(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedPreparations {
			prepared, state, _, _, err := readFlashPrepare(ctx, tx, id, "")
			if err != nil {
				return 0, err
			}
			if state != "running" {
				return 0, flashPrepareStale
			}
			if err := prepared.validateHolds(ctx, tx, "active"); err != nil {
				return 0, err
			}
			request := flashPrepareRequest{Cleanup: !prepared.Issued, Error: interruptedReason}
			if err := finishFlashPrepare(ctx, tx, request, prepared, "interrupted", now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedEEPROMReads {
			if err := restartFlashEEPROM(ctx, tx, id, now); err != nil {
				return 0, err
			}
		}
		for _, id := range interruptedProbes {
			probe, state, _, err := probeTaskState(ctx, tx, id)
			if err != nil {
				return 0, err
			}
			if state != "running" || probe.Phase != "inspection-pending" && probe.Phase != "inspection-issued" {
				return 0, &QueueFailure{409, "other unfinished tasks require the original registry owner"}
			}
			if err := validateProbeHolds(ctx, tx, id, probe, "active"); err != nil {
				return 0, err
			}
			cleanup := probe.Phase == "inspection-pending"
			outcome := "unknown"
			if cleanup {
				outcome = "not-issued"
			}
			if err := terminalFlashProbe(ctx, tx, id, probe, "interrupted", outcome, interruptedReason, cleanup, now); err != nil {
				return 0, err
			}
		}
		for _, row := range pending {
			if _, err := tx.ExecContext(ctx, "UPDATE tasks SET state='interrupted',result=?,updated=?,error=? WHERE id=?",
				row.result, now, interruptedReason, row.id); err != nil {
				return 0, err
			}
			if row.batch {
				if err := finishBatchProgress(ctx, tx, row.id, now); err != nil {
					return 0, err
				}
			}
			if err := finishBoardHolds(ctx, tx, row.id, now, row.release); err != nil {
				return 0, err
			}
		}
		// Every interrupted task released its participation above. The sweep
		// also drops rows of tasks that an older release finished.
		if err := sweepUSBEnumeration(ctx, tx); err != nil {
			return 0, err
		}
		if desktopEnabled {
			if _, err := tx.ExecContext(ctx, `UPDATE sessions
				SET status=CASE WHEN completed=1 THEN 'completed' ELSE 'interrupted' END,ended=?
				WHERE ended IS NULL`, now); err != nil {
				return 0, err
			}
		}
		return len(pending) + len(interruptedProbes) + len(interruptedPreparations) + len(interruptedExecutions) + len(interruptedImages) +
			len(interruptedPreviews) + len(interruptedRAMBoots) + len(interruptedStreams) + len(interruptedEEPROMReads) +
			len(interruptedTeamRuns) + len(interruptedPriorities) + len(interruptedCalibrations), nil
	})
}
