package stationtask

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/strictjson"
)

const RegistryProtocolVersion = 1
const MaxRegistryRequestBytes = 8192
const MaxBoardRegistryRequestBytes = 73728
const maxFlashObservationRequestBytes = 128 << 10
const maxFlashProbeRequestBytes = 1 << 20
const maxTerminalAuditRequestBytes = 192 << 10
const maxControlWiringRequestBytes = 1 << 20

// An archive preparation result may include up to 8 MiB of executor data.
const maxImageTaskRequestBytes = 9 << 20
const registryRequestTimeout = 8 * time.Second

var errRegistryFrame = errors.New("invalid registry request frame")
var errRegistryRequestDeadline = errors.New("registry request exceeded its deadline")
var errRegistryReply = errors.New("registry reply failed")
var errRegistryGuard = errors.New("registry attachment guard failed")

// RegistryFailureCode is the private process contract with NativeRegistryOwner.
// Never put a request, path, or database error string in the exit status.
func RegistryFailureCode(err error) int {
	switch {
	case errors.Is(err, errRegistryReply):
		return 66
	case errors.Is(err, errRegistryGuard):
		return 69
	case errors.Is(err, errRegistryFrame):
		return 65
	case errors.Is(err, ErrJournalConnection), errors.Is(err, sql.ErrConnDone):
		return 68
	case errors.Is(err, context.DeadlineExceeded):
		return 67
	case errors.Is(err, context.Canceled):
		return 69
	default:
		return 70
	}
}

type registryHeader struct {
	Version   int    `json:"version"`
	Sequence  uint64 `json:"sequence"`
	Operation string `json:"operation"`
}

type registryQuery struct {
	registryHeader
	ReceiptQuery
}

type registryMutation struct {
	registryHeader
	TaskID        string `json:"task_id"`
	Actor         string `json:"actor"`
	TracksOutcome bool   `json:"tracks_outcome"`
}

type registryReply struct {
	BoardSwitch   *boardSwitchReply `json:"board_switch,omitempty"`
	WiringChecked bool              `json:"wiring_checked,omitempty"`
	Version       int               `json:"version"`
	Sequence      uint64            `json:"sequence"`
	ReceiptReply
	Changed          *bool  `json:"changed,omitempty"`
	TaskID           string `json:"task_id,omitempty"`
	BlockingTaskID   string `json:"blocking_task_id,omitempty"`
	Replayed         *bool  `json:"replayed,omitempty"`
	Stopped          *bool  `json:"stopped,omitempty"`
	IdentityConflict *bool  `json:"identity_conflict,omitempty"`
	*boardLeaseReply
	BoardMatch       *boardRequestMatchReply  `json:"-"`
	Directory        *boardDirectoryReply     `json:"directory,omitempty"`
	CaseLibrary      *boardCaseLibraryReply   `json:"board_case_library,omitempty"`
	TeamRun          *teamRunReply            `json:"team_run,omitempty"`
	Preferences      *devicePreferencesReply  `json:"device_preferences,omitempty"`
	Identity         *boardIdentityReply      `json:"identity,omitempty"`
	Activity         *stationActivity         `json:"activity,omitempty"`
	Artifact         *artifactJournalReply    `json:"artifact_journal,omitempty"`
	Usage            *boardUsageReply         `json:"board_usage,omitempty"`
	Terminal         *terminalJournalReply    `json:"terminal,omitempty"`
	TerminalAudit    *terminalInputAuditReply `json:"terminal_audit,omitempty"`
	Login            *boardSSHLogin           `json:"board_ssh_login,omitempty"`
	FlashObservation *flashObservationReply   `json:"flash_observation,omitempty"`
	FlashProbe       *flashProbeReply         `json:"flash_probe,omitempty"`
	FlashEEPROM      *flashPrepareReply       `json:"flash_eeprom,omitempty"`
	TitanxEvidence   *titanxEvidenceReply     `json:"titanx_evidence,omitempty"`
	FlashPrepare     *flashPrepareReply       `json:"flash_prepare,omitempty"`
	FlashPreview     *flashPreviewReply       `json:"flash_preview,omitempty"`
	ControlDownload  *controlDownloadReply    `json:"control_download,omitempty"`
	ImageDownload    *imageDownloadReply      `json:"image_download,omitempty"`
	ImagePrepare     *imagePrepareReply       `json:"image_prepare,omitempty"`
	PortHistory      *portHistoryReply        `json:"port_history,omitempty"`
	Diagnosis        *wiringDiagnosis         `json:"diagnosis,omitempty"`
	IdentifyBatch    *identifyBatchReply      `json:"identify_batch,omitempty"`
}

type boardRequestMatchReply struct {
	TaskID *string `json:"task_id"`
}

type desktopRegistryHandlers struct {
	accept           func(context.Context, desktopAdmission) (desktopAdmissionResult, error)
	change           func(context.Context, desktopTransition) (bool, error)
	stopped          func(context.Context, string) (bool, error)
	identityConflict func(context.Context, string) (bool, error)
	recordActivity   func(context.Context, desktopActivity) (bool, error)
}

type boardRegistryHandlers struct {
	switchBoard     func(context.Context, boardSwitchRequest) (boardSwitchReply, error)
	accept          func(context.Context, boardAdmission) (desktopAdmissionResult, error)
	change          func(context.Context, boardTransition) (bool, error)
	lease           func(context.Context, boardLeaseRequest) (boardLeaseReply, error)
	match           func(context.Context, boardRequestMatch) (*string, error)
	fence           func(context.Context, string) (bool, error)
	stopped         func(context.Context, string) (bool, error)
	directory       func(context.Context, boardDirectoryRequest) (boardDirectoryReply, error)
	portHistory     func(context.Context, portHistoryRequest) (portHistoryReply, error)
	caseLibrary     func(context.Context, boardCaseLibraryRequest) (boardCaseLibraryReply, error)
	teamRun         func(context.Context, teamRunRequest) (teamRunReply, error)
	checkWiring     func(context.Context, map[string]bool, []string, string) error
	identifyBatch   func(context.Context, identifyBatchRequest) (identifyBatchReply, error)
	preferences     func(context.Context, devicePreferencesRequest) (devicePreferencesReply, error)
	identity        func(context.Context, boardIdentityRequest) (boardIdentityReply, error)
	activity        func(context.Context) (stationActivity, error)
	artifact        func(context.Context, artifactJournalRequest) (artifactJournalReply, error)
	acceptTransfer  func(context.Context, transferAdmission) (desktopAdmissionResult, error)
	changeTransfer  func(context.Context, transferTransition) (bool, error)
	matchTransfer   func(context.Context, boardRequestMatch) (*string, error)
	recordTransfer  func(context.Context, desktopActivity) (bool, error)
	boardLogin      func(context.Context, string) (*boardSSHLogin, error)
	usage           func(context.Context, boardUsageRequest) (boardUsageReply, error)
	terminal        func(context.Context, terminalJournalRequest) (terminalJournalReply, error)
	terminalAudit   func(context.Context, terminalInputAuditRequest) (terminalInputAuditReply, error)
	parallelAudit   *parallelTerminalAudit
	observeFlash    func(context.Context, flashObservationRequest) (flashObservationReply, error)
	probeFlash      func(context.Context, flashProbeRequest) (flashProbeReply, error)
	eepromFlash     func(context.Context, flashPrepareRequest) (flashPrepareReply, error)
	titanxEvidence  func(context.Context, titanxEvidenceRequest) (titanxEvidenceReply, error)
	prepareFlash    func(context.Context, flashPrepareRequest) (flashPrepareReply, error)
	previewFlash    func(context.Context, flashPreviewRequest) (flashPreviewReply, error)
	downloadControl func(context.Context, controlDownloadRequest) (controlDownloadReply, error)
	imageDownload   func(context.Context, imageDownloadRequest) (imageDownloadReply, error)
	imagePrepare    func(context.Context, imagePrepareRequest) (imagePrepareReply, error)
	diagnoseWiring  func(context.Context, wiringDiagnosisRequest) (wiringDiagnosis, error)
}

// ServeRegistry serves typed queries and queue transitions on the sole pinned
// SQLite connection. The caller owns the database and the inherited pipes. An
// unacknowledged mutation must be resolved by polling its original task receipt.
func ServeRegistry(ctx context.Context, input io.Reader, output io.Writer, conn *sql.Conn) error {
	if conn == nil {
		return errors.New("registry owner connection required")
	}
	return serveRegistry(ctx, input, output, func(ctx context.Context, query ReceiptQuery) ReceiptReply {
		return ReadReceipt(ctx, conn, query)
	}, func(ctx context.Context, request QueueRequest) (bool, error) {
		return Schedule(ctx, conn, request)
	})
}

// ServeDesktopRegistry serves the desktop task writer after startup has run
// RecoverDesktop and established exclusive ownership.
func ServeDesktopRegistry(ctx context.Context, input io.Reader, output io.Writer, conn *sql.Conn) error {
	return serveTaskRegistry(ctx, input, output, conn, true, false)
}

// ServeBoardRegistry allows the bounded board task and local lease transactions
// only after the owner has pinned its registry and finished RecoverBoard.
func ServeBoardRegistry(ctx context.Context, input io.Reader, output io.Writer, conn *sql.Conn, config ...TerminalAuditConfig) error {
	return serveTaskRegistry(ctx, input, output, conn, false, true, config...)
}

// ServeStationRegistry exposes both runtime task families on the same connection.
func ServeStationRegistry(ctx context.Context, input io.Reader, output io.Writer, conn *sql.Conn, config ...TerminalAuditConfig) error {
	return serveTaskRegistry(ctx, input, output, conn, true, true, config...)
}

// TerminalAuditConfig is supplied only by the owner of the local registry path.
type TerminalAuditConfig struct {
	Directory string
	PerBoard  bool
	Parallel  *TerminalAuditParallel
}

func serveTaskRegistry(ctx context.Context, input io.Reader, output io.Writer, conn *sql.Conn,
	desktopEnabled, boardEnabled bool, config ...TerminalAuditConfig) error {
	if conn == nil {
		return errors.New("registry owner connection required")
	}
	var desktop *desktopRegistryHandlers
	if desktopEnabled {
		desktop = &desktopRegistryHandlers{
			accept: func(ctx context.Context, request desktopAdmission) (desktopAdmissionResult, error) {
				return acceptDesktopTask(ctx, conn, request, boardEnabled)
			},
			change: func(ctx context.Context, request desktopTransition) (bool, error) {
				return changeDesktopTask(ctx, conn, request, boardEnabled)
			},
			stopped: func(ctx context.Context, actor string) (bool, error) {
				return actorStopped(ctx, conn, actor)
			},
			identityConflict: func(ctx context.Context, serial string) (bool, error) {
				var conflict bool
				err := conn.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM identity_conflicts WHERE serial=?)",
					serial).Scan(&conflict)
				return conflict, err
			},
			recordActivity: func(ctx context.Context, activity desktopActivity) (bool, error) {
				return recordDesktopActivity(ctx, conn, activity)
			},
		}
	}
	var board *boardRegistryHandlers
	if boardEnabled {
		board = &boardRegistryHandlers{
			switchBoard: func(ctx context.Context, request boardSwitchRequest) (boardSwitchReply, error) {
				return boardSwitch(ctx, conn, request)
			},
			titanxEvidence: func(ctx context.Context, request titanxEvidenceRequest) (titanxEvidenceReply, error) {
				return readTitanxEvidence(ctx, conn, request)
			},
			accept: func(ctx context.Context, request boardAdmission) (desktopAdmissionResult, error) {
				return acceptBoard(ctx, conn, request)
			},
			change: func(ctx context.Context, request boardTransition) (bool, error) {
				return changeBoard(ctx, conn, request)
			},
			lease: func(ctx context.Context, request boardLeaseRequest) (boardLeaseReply, error) {
				return mutateBoardLease(ctx, conn, request)
			},
			boardLogin: func(ctx context.Context, serial string) (*boardSSHLogin, error) {
				return readBoardSSHLogin(ctx, conn, serial)
			},
			match: func(ctx context.Context, request boardRequestMatch) (*string, error) {
				return matchBoardRequest(ctx, conn, request)
			},
			fence: func(ctx context.Context, actor string) (bool, error) {
				return fenceBoardActor(ctx, conn, actor)
			},
			stopped: func(ctx context.Context, actor string) (bool, error) {
				return actorStopped(ctx, conn, actor)
			},
			directory: func(ctx context.Context, request boardDirectoryRequest) (boardDirectoryReply, error) {
				return readBoardDirectory(ctx, conn, request)
			},
			portHistory: func(ctx context.Context, request portHistoryRequest) (portHistoryReply, error) {
				return readPortHistory(ctx, conn, request)
			},
			// Classification is pure; it never uses the registry connection.
			diagnoseWiring: diagnoseWiringRequest,
			caseLibrary: func(ctx context.Context, request boardCaseLibraryRequest) (boardCaseLibraryReply, error) {
				return handleBoardCaseLibrary(ctx, conn, request)
			},
			teamRun: func(ctx context.Context, request teamRunRequest) (teamRunReply, error) {
				return teamRunJournal(ctx, conn, request)
			},
			checkWiring: func(ctx context.Context, targets map[string]bool, slots []string, ignoreTask string) error {
				return checkControlWiring(ctx, conn, targets, slots, ignoreTask)
			},
			identifyBatch: func(ctx context.Context, request identifyBatchRequest) (identifyBatchReply, error) {
				return identifyBatchJournal(ctx, conn, request)
			},
			preferences: func(ctx context.Context, request devicePreferencesRequest) (devicePreferencesReply, error) {
				return devicePreferences(ctx, conn, request)
			},
			identity: func(ctx context.Context, request boardIdentityRequest) (boardIdentityReply, error) {
				return mutateBoardIdentity(ctx, conn, request)
			},
			activity: func(ctx context.Context) (stationActivity, error) {
				return readStationActivity(ctx, conn)
			},
			artifact: func(ctx context.Context, request artifactJournalRequest) (artifactJournalReply, error) {
				return artifactJournal(ctx, conn, request)
			},
			usage: func(ctx context.Context, request boardUsageRequest) (boardUsageReply, error) {
				return boardUsage(ctx, conn, request)
			},
			terminal: func(ctx context.Context, request terminalJournalRequest) (terminalJournalReply, error) {
				return terminalJournal(ctx, conn, request)
			},
			observeFlash: func(ctx context.Context, request flashObservationRequest) (flashObservationReply, error) {
				return observeFlashRegistry(ctx, conn, request)
			},
			probeFlash: func(ctx context.Context, request flashProbeRequest) (flashProbeReply, error) {
				return flashProbeJournal(ctx, conn, request)
			},
			eepromFlash: func(ctx context.Context, request flashPrepareRequest) (flashPrepareReply, error) {
				return flashEEPROMJournal(ctx, conn, request)
			},
			imageDownload: func(ctx context.Context, req imageDownloadRequest) (imageDownloadReply, error) {
				return imageDownloadJournal(ctx, conn, req)
			},
			imagePrepare: func(ctx context.Context, req imagePrepareRequest) (imagePrepareReply, error) {
				return imagePrepareJournal(ctx, conn, req)
			},
			prepareFlash: func(ctx context.Context, request flashPrepareRequest) (flashPrepareReply, error) {
				return flashPrepareJournal(ctx, conn, request)
			},
			previewFlash: func(ctx context.Context, request flashPreviewRequest) (flashPreviewReply, error) {
				return flashPreviewJournal(ctx, conn, request)
			},
			downloadControl: func(ctx context.Context, request controlDownloadRequest) (controlDownloadReply, error) {
				return controlDownloadJournal(ctx, conn, request)
			},
		}
		if len(config) == 1 {
			audit := newTerminalInputAudit(conn, config[0].Directory, config[0].PerBoard)
			defer audit.close()
			board.terminalAudit = audit.handle
			if guard := config[0].Parallel; config[0].PerBoard && guard != nil && guard.Confirm != nil && guard.Interrupt != nil {
				board.parallelAudit = &parallelTerminalAudit{guard: *guard, writes: &audit.shardWrites,
					record: audit.admitRecord, prepare: audit.admitPrepare}
			}
		}
	}
	if desktopEnabled && boardEnabled {
		board.acceptTransfer = func(ctx context.Context, request transferAdmission) (desktopAdmissionResult, error) {
			return acceptTransfer(ctx, conn, request)
		}
		board.changeTransfer = func(ctx context.Context, request transferTransition) (bool, error) {
			return changeTransfer(ctx, conn, request)
		}
		board.matchTransfer = func(ctx context.Context, request boardRequestMatch) (*string, error) {
			return matchTransferRequest(ctx, conn, request)
		}
		board.recordTransfer = func(ctx context.Context, activity desktopActivity) (bool, error) {
			return recordTransferActivity(ctx, conn, activity)
		}
	}
	return serveRegistryWithRuntime(ctx, input, output, func(ctx context.Context, query ReceiptQuery) ReceiptReply {
		return ReadReceipt(ctx, conn, query)
	}, func(ctx context.Context, request QueueRequest) (bool, error) {
		var kind string
		err := conn.QueryRowContext(ctx, "SELECT kind FROM tasks WHERE id=?", request.TaskID).Scan(&kind)
		if errors.Is(err, sql.ErrNoRows) {
			return false, &QueueFailure{404, "task not found"}
		}
		if err != nil {
			return false, err
		}
		switch {
		case kind == desktopTaskKind && desktopEnabled:
		case kind == imageDownloadKind && boardEnabled:
		case kind == "image-prepare" && boardEnabled:
			if _, err := nativeImagePrepareBinding(ctx, conn, request.TaskID); err != nil {
				return false, err
			}
		case transferTaskKind(kind) && desktopEnabled && boardEnabled:
		case teamRunKind(kind) && boardEnabled:
			isTeam, err := teamRunQueueRow(ctx, conn, request.TaskID)
			if err != nil {
				return false, err
			}
			if isTeam && request.Operation == "cancel" {
				return Schedule(ctx, conn, request)
			}
			if isTeam || kind != shellBoardTask {
				return false, &QueueFailure{404, "task not found"}
			}
			if err := verifyBoardQueueTask(ctx, conn, request.TaskID); err != nil {
				return false, err
			}
		case boundBoardTaskKind(kind) && boardEnabled:
			if err := verifyBoardQueueTask(ctx, conn, request.TaskID); err != nil {
				return false, err
			}
		case (kind == flashProbeKind || kind == flashPrepareKind || kind == flashPreviewKind || kind == ramBootKind) && boardEnabled && request.Operation == "cancel":
			var document string
			err := conn.QueryRowContext(ctx, "SELECT document FROM flash_details WHERE task_id=?", request.TaskID).
				Scan(&document)
			var probe flashProbeDetails
			probeValid := kind == flashProbeKind && (validFlashEEPROMQueueRow(request.TaskID, document) ||
				json.Unmarshal([]byte(document), &probe) == nil && probe.valid(request.TaskID))
			prepareValid := kind == flashPrepareKind && validFlashPrepareQueueRow(request.TaskID, document)
			ramBootValid := kind == ramBootKind && validRamBootQueueRow(request.TaskID, document)
			previewValid := kind == flashPreviewKind && validFlashPreviewQueueRow(request.TaskID, document)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !probeValid && !prepareValid && !previewValid && !ramBootValid {
				return false, &QueueFailure{404, "task not found"}
			}
			if err != nil {
				return false, err
			}
		default:
			return false, &QueueFailure{404, "task not found"}
		}
		// These execution handlers persist dispatch separately from claiming.
		if request.Operation == "claim" {
			request.TracksOutcome = kind != imageDownloadKind
		}
		return Schedule(ctx, conn, request)
	}, desktop, board, func(ctx context.Context, request manualRecoveryRequest) (bool, error) {
		return recoverSupportedOperation(ctx, conn, request, desktopEnabled, boardEnabled)
	})
}

func verifyBoardQueueTask(ctx context.Context, conn *sql.Conn, taskID string) error {
	var document, serial, kind string
	err := conn.QueryRowContext(ctx, `SELECT d.document,x.serial,t.kind FROM tasks t JOIN flash_details d ON d.task_id=t.id
		JOIN `+boardSingleTarget+` WHERE t.id=?`, taskID).Scan(&document, &serial, &kind)
	var binding boardTaskBinding
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (json.Unmarshal([]byte(document), &binding) != nil || !binding.valid(serial, kind))) {
		return &QueueFailure{404, "task not found"}
	}
	return err
}

func serveRegistry(ctx context.Context, input io.Reader, output io.Writer,
	query func(context.Context, ReceiptQuery) ReceiptReply,
	mutate func(context.Context, QueueRequest) (bool, error)) error {
	return serveRegistryWithDesktop(ctx, input, output, query, mutate, nil)
}

func serveRegistryWithDesktop(ctx context.Context, input io.Reader, output io.Writer,
	query func(context.Context, ReceiptQuery) ReceiptReply,
	mutate func(context.Context, QueueRequest) (bool, error), desktop *desktopRegistryHandlers) error {
	return serveRegistryWithRuntime(ctx, input, output, query, mutate, desktop, nil, nil)
}

func serveRegistryWithRuntime(ctx context.Context, input io.Reader, output io.Writer,
	query func(context.Context, ReceiptQuery) ReceiptReply,
	mutate func(context.Context, QueueRequest) (bool, error), desktop *desktopRegistryHandlers,
	board *boardRegistryHandlers, recoverOperation func(context.Context, manualRecoveryRequest) (bool, error)) (result error) {
	frameLimit, bufferLimit := MaxRegistryRequestBytes, MaxRegistryRequestBytes
	writeReply := func(reply registryReply) error { return writeRegistryReply(output, reply) }
	var dispatch *registryAuditDispatch
	if board != nil {
		frameLimit, bufferLimit = maxImageTaskRequestBytes, maxFlashProbeRequestBytes
		if board.parallelAudit != nil {
			var cancel context.CancelFunc
			ctx, cancel = context.WithCancel(ctx)
			dispatch = &registryAuditDispatch{ctx: ctx, cancel: cancel, output: output, audit: board.parallelAudit,
				slots: make(chan struct{}, maxParallelTerminalAudits)}
			writeReply = dispatch.write
			defer func() {
				if result != nil {
					cancel()
				}
				// Clean stdin EOF drains accepted records. Fatal framing or a
				// lost parent cancels them before releasing the registry.
				dispatch.pending.Wait()
				if result == nil && ctx.Err() != nil {
					result = ctx.Err()
				}
				cancel()
				result = errors.Join(result, dispatch.failure)
			}()
		}
	}
	reader := bufio.NewReaderSize(input, bufferLimit)
	var previous uint64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := readRegistryFrame(reader, frameLimit)
		if err != nil && ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		if err != nil || len(line) > frameLimit {
			return errRegistryFrame
		}
		header, err := parseRegistryHeader(line)
		requestLimit := MaxRegistryRequestBytes
		if board != nil {
			switch header.Operation {
			case "board-state":
				requestLimit = maxSerialResultBytes + MaxRegistryRequestBytes
			case "image-prepare", "image-download", "device-preferences":
				requestLimit = maxImageTaskRequestBytes
			case "flash-preview", "flash-prepare":
				requestLimit = maxFlashPreviewRequestBytes
			case "board-identity", "transfer-state", "flash-eeprom", "board-case-library", "team-run", "identify-batch":
				requestLimit = MaxBoardRegistryRequestBytes
			case "flash-observation":
				requestLimit = maxFlashObservationRequestBytes
			case "terminal-audit", terminalAuditRecordOperation, terminalAuditPrepareOperation, "terminal-journal":
				requestLimit = maxTerminalAuditRequestBytes
			case "check-control-wiring":
				requestLimit = maxControlWiringRequestBytes
			case "flash-probe", "control-download":
				requestLimit = maxFlashProbeRequestBytes
			case "wiring-diagnosis":
				requestLimit = maxWiringRequestBytes
			}
		}
		if err != nil || header.Sequence <= previous || len(line) > requestLimit {
			return errRegistryFrame
		}
		previous = header.Sequence
		if dispatch != nil {
			var admit func(context.Context, terminalInputAuditRequest) (terminalShardWork, error)
			switch header.Operation {
			case terminalAuditRecordOperation:
				admit = dispatch.audit.record
			case terminalAuditPrepareOperation:
				admit = dispatch.audit.prepare
			}
			if admit != nil {
				if err := dispatch.start(header, line, admit); err != nil {
					return err
				}
				continue
			}
		}
		requestCtx, cancel := context.WithTimeoutCause(ctx, registryRequestTimeout, errRegistryRequestDeadline)
		reply, err := handleRegistryRequest(requestCtx, header, line, query, mutate, desktop, board, recoverOperation)
		cancel()
		if err != nil {
			return err
		}
		if err := writeReply(reply); err != nil {
			return err
		}
	}
}

func readRegistryFrame(reader *bufio.Reader, limit int) ([]byte, error) {
	line, err := reader.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) || len(line) >= limit {
		return line, err
	}
	line = bytes.Clone(line)
	for errors.Is(err, bufio.ErrBufferFull) {
		var part []byte
		part, err = reader.ReadSlice('\n')
		if len(part) > limit-len(line) {
			return nil, errRegistryFrame
		}
		line = append(line, part...)
	}
	return line, err
}

func parseRegistryHeader(line []byte) (registryHeader, error) {
	var header registryHeader
	if !utf8.Valid(line) {
		return header, errRegistryFrame
	}
	document, err := strictjson.Decode(line)
	fields, valid := document.(map[string]any)
	if err != nil || !valid {
		return header, errRegistryFrame
	}
	for name := range fields {
		// Go's struct decoder accepts case-insensitive aliases. A wire field
		// has one spelling, so aliases cannot overwrite other fields.
		if !canonicalRegistryField(name) {
			return header, errRegistryFrame
		}
	}
	if json.Unmarshal(line, &header) != nil || header.Version != RegistryProtocolVersion || header.Sequence == 0 {
		return header, errRegistryFrame
	}
	return header, nil
}

func canonicalRegistryField(name string) bool {
	for _, r := range name {
		if (r < 'a' || r > 'z') && r != '_' {
			return false
		}
	}
	return true
}

func handleRegistryRequest(ctx context.Context, header registryHeader, line []byte,
	query func(context.Context, ReceiptQuery) ReceiptReply,
	mutate func(context.Context, QueueRequest) (bool, error), desktop *desktopRegistryHandlers,
	board *boardRegistryHandlers, recoverOperation func(context.Context, manualRecoveryRequest) (bool, error)) (registryReply, error) {
	reply := registryReply{Version: RegistryProtocolVersion, Sequence: header.Sequence,
		ReceiptReply: readFailure(400, "invalid registry request")}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	switch header.Operation {
	case "team-run":
		var req struct {
			registryHeader
			teamRunRequest
		}
		if board == nil || board.teamRun == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.teamRun(ctx, req.teamRunRequest)
		if err == nil {
			reply.TeamRun = &result
		}
		return mutationReply(ctx, reply, err)
	case "image-download":
		var req struct {
			registryHeader
			imageDownloadRequest
		}
		if board == nil || board.imageDownload == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.imageDownload(ctx, req.imageDownloadRequest)
		if err == nil {
			reply.ImageDownload = &result
		}
		return mutationReply(ctx, reply, err)
	case "image-prepare":
		var req struct {
			registryHeader
			imagePrepareRequest
		}
		if board == nil || board.imagePrepare == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.imagePrepare(ctx, req.imagePrepareRequest)
		if err == nil {
			reply.ImagePrepare = &result
		}
		if req.Action == "cache" {
			return registryReadReply(ctx, reply, err, "flash cache reference read timed out")
		}
		return mutationReply(ctx, reply, err)
	case "flash-prepare":
		var request struct {
			registryHeader
			flashPrepareRequest
		}
		if board == nil || board.prepareFlash == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		if err := request.WorkerCapacity.check(); err != nil {
			return mutationReply(ctx, reply, err)
		}
		result, err := board.prepareFlash(ctx, request.flashPrepareRequest)
		if err == nil {
			reply.FlashPrepare = &result
		}
		return mutationReply(ctx, reply, err)
	case "flash-eeprom":
		var request struct {
			registryHeader
			flashPrepareRequest
		}
		if board == nil || board.eepromFlash == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		if err := request.WorkerCapacity.check(); err != nil {
			return mutationReply(ctx, reply, err)
		}
		result, err := board.eepromFlash(ctx, request.flashPrepareRequest)
		if err == nil {
			reply.FlashEEPROM = &result
		}
		return mutationReply(ctx, reply, err)
	case "flash-preview":
		var request struct {
			registryHeader
			flashPreviewRequest
		}
		if board == nil || board.previewFlash == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		if err := request.WorkerCapacity.check(); err != nil {
			return mutationReply(ctx, reply, err)
		}
		result, err := board.previewFlash(ctx, request.flashPreviewRequest)
		if err == nil {
			reply.FlashPreview = &result
		}
		return mutationReply(ctx, reply, err)
	case "control-download":
		var request struct {
			registryHeader
			controlDownloadRequest
		}
		if board == nil || board.downloadControl == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		result, err := board.downloadControl(ctx, request.controlDownloadRequest)
		if err == nil {
			reply.ControlDownload = &result
		}
		return mutationReply(ctx, reply, err)
	case "flash-probe":
		var request struct {
			registryHeader
			flashProbeRequest
		}
		if board == nil || board.probeFlash == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		if err := request.WorkerCapacity.check(); err != nil {
			return mutationReply(ctx, reply, err)
		}
		result, err := board.probeFlash(ctx, request.flashProbeRequest)
		if err == nil {
			reply.FlashProbe = &result
		}
		return mutationReply(ctx, reply, err)
	case "flash-observation":
		var request struct {
			registryHeader
			flashObservationRequest
		}
		if board == nil || board.observeFlash == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		result, err := board.observeFlash(ctx, request.flashObservationRequest)
		if err == nil {
			reply.FlashObservation = &result
		}
		switch request.Action {
		case "get", "presence", "recoverable", "download-ports":
			return registryReadReply(ctx, reply, err, "USB flash target read timed out")
		}
		return mutationReply(ctx, reply, err)
	case "artifact":
		var request struct {
			registryHeader
			artifactJournalRequest
		}
		if board == nil || board.artifact == nil || decoder.Decode(&request) != nil {
			return reply, nil
		}
		result, err := board.artifact(ctx, request.artifactJournalRequest)
		if err == nil {
			reply.Artifact = &result
		}
		if request.Action == "read" || request.Action == "task" || request.Action == "scan" {
			return registryReadReply(ctx, reply, err, "artifact timed out")
		}
		return mutationReply(ctx, reply, err)
	case "query":
		var req registryQuery
		if decoder.Decode(&req) != nil {
			return reply, nil
		}
		reply.ReceiptReply = query(ctx, req.ReceiptQuery)
		return finishRegistryRead(ctx, reply, reply.connectionErr, "task receipt read timed out")
	case "recover-operation":
		var req struct {
			registryHeader
			manualRecoveryRequest
		}
		if recoverOperation == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := recoverOperation(ctx, req.manualRecoveryRequest)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "actor-stopped":
		var req struct {
			registryHeader
			Actor string `json:"actor"`
		}
		var check func(context.Context, string) (bool, error)
		if desktop != nil {
			check = desktop.stopped
		}
		if check == nil && board != nil {
			check = board.stopped
		}
		if check == nil || decoder.Decode(&req) != nil ||
			req.Actor == "" || utf8.RuneCountInString(req.Actor) > 80 {
			return reply, nil
		}
		stopped, err := check(ctx, req.Actor)
		if err != nil {
			reply.ReceiptReply = readFailure(503, "task registry unavailable")
			return reply, nil
		}
		reply.Stopped = &stopped
		reply.ReceiptReply = ReceiptReply{Status: 200}
	case "desktop-identity-conflict":
		var req struct {
			registryHeader
			Serial string `json:"serial"`
		}
		if desktop == nil || desktop.identityConflict == nil || decoder.Decode(&req) != nil ||
			req.Serial == "" || len(req.Serial) > 100 {
			return reply, nil
		}
		conflict, err := desktop.identityConflict(ctx, req.Serial)
		if err != nil {
			reply.ReceiptReply = readFailure(503, "task registry unavailable")
			return reply, nil
		}
		reply.IdentityConflict = &conflict
		reply.ReceiptReply = ReceiptReply{Status: 200}
	case "desktop-activity":
		var req struct {
			registryHeader
			desktopActivity
		}
		if desktop == nil || desktop.recordActivity == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := desktop.recordActivity(ctx, req.desktopActivity)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "claim", "cancel":
		var req registryMutation
		if decoder.Decode(&req) != nil || utf8.RuneCountInString(req.Actor) > 80 ||
			(header.Operation == "cancel" && (req.Actor == "" || req.TracksOutcome)) {
			return reply, nil
		}
		changed, err := mutate(ctx, QueueRequest{TaskID: req.TaskID, Operation: header.Operation,
			Requester: req.Actor, TracksOutcome: req.TracksOutcome})
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "accept-desktop":
		var req struct {
			registryHeader
			desktopAdmission
		}
		if desktop == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		accepted, err := desktop.accept(ctx, req.desktopAdmission)
		if err == nil {
			reply.TaskID, reply.Replayed = accepted.TaskID, &accepted.Replayed
		}
		return mutationReply(ctx, reply, err)
	case "desktop-state":
		var req struct {
			registryHeader
			desktopTransition
		}
		if desktop == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := desktop.change(ctx, req.desktopTransition)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "accept-board":
		var req struct {
			registryHeader
			boardAdmission
		}
		if board == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		accepted, err := board.accept(ctx, req.boardAdmission)
		if err == nil {
			reply.TaskID, reply.Replayed = accepted.TaskID, &accepted.Replayed
		}
		return mutationReply(ctx, reply, err)
	case "titanx-evidence":
		var req struct {
			registryHeader
			titanxEvidenceRequest
		}
		if board == nil || board.titanxEvidence == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.titanxEvidence(ctx, req.titanxEvidenceRequest)
		if err == nil {
			reply.TitanxEvidence = &result
		}
		return mutationReply(ctx, reply, err)
	case "board-state":
		var req struct {
			registryHeader
			boardTransition
		}
		if board == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := board.change(ctx, req.boardTransition)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "board-switch":
		var req struct {
			registryHeader
			boardSwitchRequest
		}
		if board == nil || board.switchBoard == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.switchBoard(ctx, req.boardSwitchRequest)
		if err == nil {
			reply.BoardSwitch = &result
		}
		return mutationReply(ctx, reply, err)
	case "board-identity":
		var req struct {
			registryHeader
			boardIdentityRequest
		}
		if board == nil || board.identity == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.identity(ctx, req.boardIdentityRequest)
		if err == nil {
			reply.Identity = &result
		}
		if req.Action == "touch" {
			return registryReadReply(ctx, reply, err, "board-identity timed out")
		}
		return mutationReply(ctx, reply, err)
	case "board-lease":
		var req struct {
			registryHeader
			boardLeaseRequest
		}
		if board == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		lease, err := board.lease(ctx, req.boardLeaseRequest)
		if err == nil {
			reply.boardLeaseReply = &lease
		}
		if req.Action == "status" || req.Action == "check" || req.Action == "serial-access" {
			return registryReadReply(ctx, reply, err, "board-lease timed out")
		}
		return mutationReply(ctx, reply, err)
	case "fence-board-actor":
		var req struct {
			registryHeader
			Actor string `json:"actor"`
		}
		if board == nil || board.fence == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := board.fence(ctx, req.Actor)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "match-board-request":
		var req struct {
			registryHeader
			boardRequestMatch
		}
		if board == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		id, err := board.match(ctx, req.boardRequestMatch)
		if err == nil {
			reply.BoardMatch = &boardRequestMatchReply{TaskID: id}
		}
		return mutationReply(ctx, reply, err)
	case "board-usage":
		var req struct {
			registryHeader
			boardUsageRequest
		}
		if board == nil || board.usage == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.usage(ctx, req.boardUsageRequest)
		if err == nil {
			reply.Usage = &result
		}
		if req.Action == "list" || req.Action == "record" || req.Action == "prune" {
			return registryReadReply(ctx, reply, err, "board-usage timed out")
		}
		return mutationReply(ctx, reply, err)
	case "terminal-journal":
		var req struct {
			registryHeader
			terminalJournalRequest
		}
		if board == nil || board.terminal == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.terminal(ctx, req.terminalJournalRequest)
		if err == nil {
			reply.Terminal = &result
		}
		if req.Action == "login-metadata" || req.Action == "capture" || req.Action == "history" || req.Action == "identified" {
			return registryReadReply(ctx, reply, err, "terminal-journal timed out")
		}
		return mutationReply(ctx, reply, err)
	case "terminal-audit":
		var req struct {
			registryHeader
			terminalInputAuditRequest
		}
		if board == nil || board.terminalAudit == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.terminalAudit(ctx, req.terminalInputAuditRequest)
		if err == nil {
			reply.TerminalAudit = &result
		}
		if req.Action == "commands" {
			return registryReadReply(ctx, reply, err, "terminal-audit timed out")
		}
		return mutationReply(ctx, reply, err)
	case "accept-transfer":
		var req struct {
			registryHeader
			transferAdmission
		}
		if board == nil || board.acceptTransfer == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		accepted, err := board.acceptTransfer(ctx, req.transferAdmission)
		if err == nil {
			reply.TaskID, reply.Replayed = accepted.TaskID, &accepted.Replayed
		}
		return mutationReply(ctx, reply, err)
	case "transfer-state":
		var req struct {
			registryHeader
			transferTransition
		}
		if board == nil || board.changeTransfer == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := board.changeTransfer(ctx, req.transferTransition)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "match-transfer-request":
		var req struct {
			registryHeader
			boardRequestMatch
		}
		if board == nil || board.matchTransfer == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		id, err := board.matchTransfer(ctx, req.boardRequestMatch)
		if err == nil {
			reply.BoardMatch = &boardRequestMatchReply{TaskID: id}
		}
		return mutationReply(ctx, reply, err)
	case "transfer-activity":
		var req struct {
			registryHeader
			desktopActivity
		}
		if board == nil || board.recordTransfer == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		changed, err := board.recordTransfer(ctx, req.desktopActivity)
		if err == nil {
			reply.Changed = &changed
		}
		return mutationReply(ctx, reply, err)
	case "board-ssh-login":
		var req struct {
			registryHeader
			Serial string `json:"serial"`
		}
		if board == nil || board.boardLogin == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		login, err := board.boardLogin(ctx, req.Serial)
		if err == nil {
			reply.Login = login
		}
		return registryReadReply(ctx, reply, err, "board-ssh-login timed out")
	case "board-directory":
		var req struct {
			registryHeader
			boardDirectoryRequest
		}
		if board == nil || board.directory == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.directory(ctx, req.boardDirectoryRequest)
		if err == nil {
			reply.Directory = &result
		}
		return registryReadReply(ctx, reply, err, "board catalogue read timed out")
	case "port-history":
		var req struct {
			registryHeader
			portHistoryRequest
		}
		if board == nil || board.portHistory == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.portHistory(ctx, req.portHistoryRequest)
		if err == nil {
			reply.PortHistory = &result
		}
		return registryReadReply(ctx, reply, err, "port history read timed out")
	case "wiring-diagnosis":
		var req struct {
			registryHeader
			wiringDiagnosisRequest
		}
		if board == nil || board.diagnoseWiring == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.diagnoseWiring(ctx, req.wiringDiagnosisRequest)
		if err == nil {
			reply.Diagnosis = &result
		}
		return registryReadReply(ctx, reply, err, "wiring diagnosis timed out")
	case "identify-batch":
		var req struct {
			registryHeader
			identifyBatchRequest
		}
		if board == nil || board.identifyBatch == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		if req.Action == "accept" {
			if err := req.Capacity.check(); err != nil {
				return mutationReply(ctx, reply, err)
			}
		}
		result, err := board.identifyBatch(ctx, req.identifyBatchRequest)
		if err == nil {
			reply.IdentifyBatch = &result
		}
		return mutationReply(ctx, reply, err)
	case "check-control-wiring":
		var req struct {
			registryHeader
			Targets    map[string]bool `json:"targets"`
			Slots      []string        `json:"slots"`
			IgnoreTask string          `json:"ignore_task_id"`
		}
		if board == nil || board.checkWiring == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		err := board.checkWiring(ctx, req.Targets, req.Slots, req.IgnoreTask)
		reply.WiringChecked = err == nil
		return mutationReply(ctx, reply, err)
	case "board-case-library":
		var req struct {
			registryHeader
			boardCaseLibraryRequest
		}
		if board == nil || board.caseLibrary == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.caseLibrary(ctx, req.boardCaseLibraryRequest)
		if err == nil {
			reply.CaseLibrary = &result
		}
		return mutationReply(ctx, reply, err)
	case "device-preferences":
		var req struct {
			registryHeader
			devicePreferencesRequest
		}
		if board == nil || board.preferences == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		result, err := board.preferences(ctx, req.devicePreferencesRequest)
		if err == nil {
			reply.Preferences = &result
		}
		return mutationReply(ctx, reply, err)
	case "station-activity":
		var req registryHeader
		if board == nil || board.activity == nil || decoder.Decode(&req) != nil {
			return reply, nil
		}
		state, err := board.activity(ctx)
		if err == nil {
			reply.Activity = &state
		}
		return mutationReply(ctx, reply, err)
	}
	return reply, nil
}

// A local deadline can fail an individual read while the connection is usable.
// Discard any partial or late result. Parent cancellation and connection loss
// still close the registry, as does a timeout with an uncertain write.
func registryReadReply(ctx context.Context, reply registryReply, err error, detail string) (registryReply, error) {
	reply, err = operationReply(reply, err)
	return finishRegistryRead(ctx, reply, err, detail)
}

func finishRegistryRead(ctx context.Context, reply registryReply, err error, detail string) (registryReply, error) {
	if errors.Is(err, ErrJournalConnection) || errors.Is(err, sql.ErrConnDone) {
		return reply, err
	}
	switch cause := context.Cause(ctx); cause {
	case nil:
		return reply, err
	case errRegistryRequestDeadline:
		return registryReply{Version: reply.Version, Sequence: reply.Sequence, ReceiptReply: readFailure(503, detail)}, nil
	default:
		return reply, cause
	}
}

func mutationReply(ctx context.Context, reply registryReply, err error) (registryReply, error) {
	if ctx.Err() != nil {
		return reply, ctx.Err()
	}
	return operationReply(reply, err)
}

func operationReply(reply registryReply, err error) (registryReply, error) {
	if err == nil {
		reply.ReceiptReply = ReceiptReply{Status: 200}
		return reply, nil
	}
	var failure *QueueFailure
	if errors.Is(err, ErrJournalConnection) || errors.Is(err, sql.ErrConnDone) || !errors.As(err, &failure) {
		return reply, err
	}
	var conflict *resourceTaskConflict
	if errors.As(err, &conflict) && taskReceiptID.MatchString(conflict.TaskID) {
		reply.BlockingTaskID = conflict.TaskID
	}
	reply.ReceiptReply = readFailure(failure.Status, failure.Detail)
	return reply, nil
}

func writeRegistryReply(output io.Writer, reply registryReply) error {
	var packet any = reply
	if reply.BoardMatch != nil {
		// A successful miss must return an explicit null, while other replies
		// retain their existing optional task ID field.
		packet = struct {
			registryReply
			TaskID *string `json:"task_id"`
		}{reply, reply.BoardMatch.TaskID}
	}
	frame, err := json.Marshal(packet)
	if err != nil || len(frame)+1 > MaxReceiptBytes {
		if reply.Changed != nil || reply.Replayed != nil || reply.boardLeaseReply != nil || reply.Identity != nil ||
			reply.CaseLibrary != nil && reply.CaseLibrary.Mutation ||
			reply.Artifact != nil && reply.Artifact.Mutation ||
			reply.FlashObservation != nil && reply.FlashObservation.Seen != nil ||
			reply.FlashProbe != nil && reply.FlashProbe.Changed != nil ||
			reply.FlashPrepare != nil && (reply.FlashPrepare.Changed != nil || reply.FlashPrepare.Replayed != nil) {
			return errors.Join(errRegistryReply, errors.New("cannot acknowledge registry transition"))
		}
		failure := readFailure(503, "task receipt unavailable")
		if err == nil {
			failure = readFailure(413, "task query response too large")
		}
		frame, err = json.Marshal(registryReply{Version: reply.Version, Sequence: reply.Sequence, ReceiptReply: failure})
		if err != nil {
			return errors.Join(errRegistryReply, err)
		}
	}
	frame = append(frame, '\n')
	n, err := output.Write(frame)
	if err == nil && n != len(frame) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return errors.Join(errRegistryReply, err)
	}
	return nil
}
