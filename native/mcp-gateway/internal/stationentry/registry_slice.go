//go:build decklab_registry_slice

package stationentry

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
	_ "modernc.org/sqlite"
)

const registryMarker = "decklab-native-registry-single-writer-v1\n"
const registryAppID = 0x444c5247
const desktopRuntime = "desktop"
const boardRuntime = "board"
const stationRuntime = "station"
const productionRuntime = "production"
const guardedRegistryVersion = 2

var registryEpochPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)

type registryServiceError struct{ error }

func (failure registryServiceError) Unwrap() error { return failure.error }
func (failure registryServiceError) RegistryExitCode() int {
	return stationtask.RegistryFailureCode(failure.error)
}

func init() {
	runRegistryService = func(input io.Reader, output io.Writer, base string) error {
		if err := serveRegistrySlice(input, output, base); err != nil {
			return registryServiceError{err}
		}
		return nil
	}
}

type registryAttach struct {
	Version       int     `json:"version"`
	Operation     string  `json:"operation"`
	Epoch         string  `json:"epoch"`
	ApplicationID int     `json:"application_id"`
	Schema        int     `json:"schema"`
	Runtime       string  `json:"runtime"`
	ParentPID     int     `json:"parent_pid"`
	GuardHandle   uintptr `json:"guard_handle"`
	ParentWatch   uintptr `json:"parent_watch"`
}

type registryParent struct {
	confirm func() error
	wait    func(context.Context) error
	close   func() error
}

// slotAnyUARTReady says whether this owner admits a slot identification
// without a preselected UART and a reset verification (slot_control any_uart
// and verify, bind-uart, slot-binding, slot-verified). An older owner rejects
// those fields, so the collector then keeps requiring a preselected UART
// before any reset is sent.
func slotAnyUARTReady(runtime string, production bool) bool {
	return runtime == boardRuntime || runtime == stationRuntime || production
}

// identifyBatchReady says whether this owner keeps batch identification state
// and the station-wide USB enumeration lock (the identify-batch operation).
// An older owner rejects the operation itself, so the collector refuses the
// batch with 409 before any reset instead of forwarding it.
func identifyBatchReady(runtime string, production bool) bool {
	return runtime == boardRuntime || runtime == stationRuntime || production
}

// pairSlotControlReady says whether this owner records a pair-only slot
// identification (the board-identity pair-slot-control action). An older
// owner answers the unknown action with 400, so the collector refuses the
// pair-only mode with 409 before any reset instead of resetting first.
func pairSlotControlReady(runtime string, production bool) bool {
	return runtime == boardRuntime || runtime == stationRuntime || production
}

// usbOnlyDownloadReady says whether this owner admits a controlled download
// with usb_only/known_port and the EEPROM child of that parent. An older owner
// rejects the usb_only field, so the collector refuses the request before any
// controller command instead of forwarding it.
func usbOnlyDownloadReady(runtime string, production bool) bool {
	return runtime == boardRuntime || runtime == stationRuntime || production
}

func readRegistryAttach(input *bufio.Reader) (registryAttach, error) {
	var attach registryAttach
	line, err := input.ReadSlice('\n')
	if err != nil {
		return attach, errors.New("missing complete native registry attachment")
	}
	document, err := strictjson.Decode(line)
	fields, object := document.(map[string]any)
	if err != nil || !utf8.Valid(line) || !object {
		return attach, errors.New("invalid native registry attachment")
	}
	for _, name := range []string{"version", "operation", "epoch", "application_id", "schema"} {
		if _, exists := fields[name]; !exists {
			return attach, errors.New("invalid native registry attachment")
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&attach) != nil || !registryEpochPattern.MatchString(attach.Epoch) || attach.ApplicationID != registryAppID ||
		(attach.Schema != 16 && attach.Schema != 17) {
		return attach, errors.New("invalid native registry attachment")
	}
	fixtureRuntime := attach.Runtime == desktopRuntime || attach.Runtime == boardRuntime || attach.Runtime == stationRuntime
	switch attach.Version {
	case stationtask.RegistryProtocolVersion:
		if attach.Operation != "attach" || !(len(fields) == 5 || len(fields) == 6 && fixtureRuntime) ||
			(len(fields) == 6 && fields["runtime"] != attach.Runtime) ||
			attach.ParentPID != 0 || attach.GuardHandle != 0 || attach.ParentWatch != 0 {
			return attach, errors.New("invalid native registry attachment")
		}
	case guardedRegistryVersion:
		if len(fields) != 9 || attach.ParentPID <= 0 || attach.GuardHandle <= 2 || attach.ParentWatch <= 2 ||
			attach.GuardHandle == attach.ParentWatch ||
			!(attach.Operation == "attach" && fixtureRuntime ||
				attach.Operation == "prepare" && attach.Runtime == productionRuntime) {
			return attach, errors.New("invalid guarded registry attachment")
		}
	default:
		return attach, errors.New("unsupported native registry attachment version")
	}
	return attach, nil
}

func localRegistryBase(base string) (string, error) {
	if !filepath.IsAbs(base) {
		return "", errors.New("absolute registry directory required")
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil || strings.HasPrefix(filepath.ToSlash(base), "//") {
		return "", errors.New("local registry directory required")
	}
	return base, nil
}

func markedRegistry(base string) (string, os.FileInfo, error) {
	marker := filepath.Join(base, ".single-writer.fixture")
	info, err := os.Lstat(marker)
	if err != nil || !info.Mode().IsRegular() || info.Size() != int64(len(registryMarker)) {
		return "", nil, errors.New("native registry service requires a marked fixture")
	}
	data, err := os.ReadFile(marker)
	if err != nil || string(data) != registryMarker {
		return "", nil, errors.New("native registry service requires a marked fixture")
	}
	path := filepath.Join(base, "registry.sqlite3")
	info, err = registryFileIdentity(path)
	if err != nil {
		return "", nil, errors.New("existing fixture registry must be a regular file")
	}
	return path, info, nil
}

func readRegistryActivation(input *bufio.Reader, attach registryAttach) error {
	line, err := input.ReadSlice('\n')
	if err != nil || len(line) > 256 {
		return errors.New("missing native registry activation")
	}
	decoded, err := strictjson.Decode(line)
	fields, ok := decoded.(map[string]any)
	if err != nil || !ok || !utf8.Valid(line) || len(fields) != 3 ||
		fields["operation"] != "activate" || fields["epoch"] != attach.Epoch {
		return errors.New("invalid native registry activation")
	}
	version, ok := fields["version"].(json.Number)
	if !ok || string(version) != "2" {
		return errors.New("invalid native registry activation version")
	}
	return nil
}

func registryFileIdentity(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("registry file is not regular")
	}
	if runtime.GOOS != "windows" {
		// Closing an unrelated descriptor for an inode can drop SQLite's POSIX
		// byte locks. On POSIX the path stat already contains the identity.
		return info, nil
	}
	// Windows path stat resolves its file ID lazily. Snapshot it from a shared
	// handle so comparison cannot resolve the old path to a replacement file.
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err = file.Stat()
	if err := errors.Join(err, file.Close()); err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("registry file is not regular")
	}
	return info, nil
}

func requireCollectorFence(base string) (os.FileInfo, error) {
	path := filepath.Join(base, ".collector-owner.lock")
	info, statErr := registryFileIdentity(path)
	if statErr != nil {
		return nil, errors.New("collector parent must retain the runtime lock")
	}
	lock, err := stationowner.Acquire(base)
	if errors.Is(err, stationowner.ErrBusy) {
		if current, err := registryFileIdentity(path); err == nil && os.SameFile(info, current) {
			return info, nil
		}
	}
	if err == nil {
		_ = lock.Close()
	}
	return nil, errors.New("collector parent must retain the runtime lock")
}

func confirmRegistryAttachment(path string, database os.FileInfo, confirmParent func() error) error {
	current, err := registryFileIdentity(path)
	if err != nil || !os.SameFile(database, current) {
		return errors.New("fixture registry changed during attachment")
	}
	return confirmParent()
}

func watchRegistryParent(parent *registryParent, original io.Reader) (context.Context, io.Reader, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	reader, writer := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = parent.wait(ctx)
		cancel()
		_ = writer.CloseWithError(ctx.Err())
	}()
	go func() {
		_, err := io.Copy(writer, original)
		_ = writer.CloseWithError(err)
	}()
	return ctx, reader, func() {
		cancel()
		_ = reader.Close()
		<-done
	}
}

func serveRegistrySlice(input io.Reader, output io.Writer, base string) (err error) {
	reader := bufio.NewReaderSize(input, stationtask.MaxRegistryRequestBytes)
	attach, err := readRegistryAttach(reader)
	if err != nil {
		return err
	}
	base, err = localRegistryBase(base)
	if err != nil {
		return err
	}
	serveCtx, serveInput := context.Background(), io.Reader(reader)
	var confirmParent func() error
	var interruptInput func()
	guarded := attach.Version == guardedRegistryVersion
	production := attach.Runtime == productionRuntime
	if guarded {
		parent, err := openRegistryParent(base, attach)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, parent.close()) }()
		var stopWatch func()
		serveCtx, serveInput, stopWatch = watchRegistryParent(parent, reader)
		defer stopWatch()
		if guardedInput, ok := serveInput.(io.Closer); ok {
			interruptInput = func() { _ = guardedInput.Close() }
		}
		confirmParent = parent.confirm
	} else {
		parent, err := requireCollectorFence(base)
		if err != nil {
			return err
		}
		confirmParent = func() error {
			current, err := requireCollectorFence(base)
			if err != nil || !os.SameFile(parent, current) {
				return errors.New("collector parent lock changed during attachment")
			}
			return nil
		}
	}
	path := filepath.Join(base, "registry.sqlite3")
	var before os.FileInfo
	if production {
		before, err = registryFileIdentity(path)
	} else {
		path, before, err = markedRegistry(base)
	}
	if err != nil {
		return err
	}
	filePath := filepath.ToSlash(path)
	if !strings.HasPrefix(filePath, "/") {
		filePath = "/" + filePath
	}
	uri := url.URL{Scheme: "file", Path: filePath, OmitHost: true}
	uri.RawQuery = url.Values{"mode": {"rw"}, "_pragma": {"busy_timeout(750)"}, "_txlock": {"immediate"}}.Encode()
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	db.SetMaxOpenConns(1)
	budget := 8 * time.Second
	if production {
		budget = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(serveCtx, budget)
	defer cancel()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	version, sourceID, err := pinRegistry(ctx, conn, attach.Schema)
	if err != nil {
		return err
	}
	if err := confirmRegistryAttachment(path, before, confirmParent); err != nil {
		return err
	}
	type acknowledgement struct {
		Version               int    `json:"version"`
		Epoch                 string `json:"epoch"`
		Status                string `json:"status"`
		ApplicationID         int    `json:"application_id"`
		Schema                int    `json:"schema"`
		SQLite                string `json:"sqlite"`
		SQLiteSource          string `json:"sqlite_source_id"`
		Runtime               string `json:"runtime,omitempty"`
		Recovered             *int   `json:"recovered,omitempty"`
		Guarded               bool   `json:"guarded,omitempty"`
		TerminalAuditParallel bool   `json:"terminal_audit_parallel,omitempty"`
		AuditPrepareParallel  bool   `json:"terminal_audit_prepare_parallel,omitempty"`
		AtomicTransferResults bool   `json:"atomic_transfer_results,omitempty"`
		AtomicTransferLeases  bool   `json:"atomic_transfer_leases,omitempty"`
		DesktopClipboard      bool   `json:"desktop_clipboard,omitempty"`
		ProbeLinkBinding      bool   `json:"probe_link_binding,omitempty"`
		SlotAnyUART           bool   `json:"slot_any_uart,omitempty"`
		HideBatches           bool   `json:"hide_batches,omitempty"`
		HideBatchReaders      bool   `json:"hide_batch_readers,omitempty"`
		IdentifyBatch         bool   `json:"identify_batch,omitempty"`
		PairSlotControl       bool   `json:"pair_slot_control,omitempty"`
		USBOnlyDownload       bool   `json:"usb_only_download,omitempty"`
		DownloadPorts         bool   `json:"download_ports,omitempty"`
	}
	ready := acknowledgement{Version: attach.Version, Epoch: attach.Epoch, Status: "ready", ApplicationID: registryAppID,
		Schema: attach.Schema, SQLite: version, SQLiteSource: sourceID, Runtime: attach.Runtime, Guarded: guarded}
	if production {
		if err := ctx.Err(); err != nil {
			return err
		}
		prepared := ready
		prepared.Status = "prepared"
		if err := json.NewEncoder(output).Encode(prepared); err != nil {
			return err
		}
		cancel()
		var cancelActivation context.CancelFunc
		ctx, cancelActivation = context.WithTimeout(serveCtx, budget)
		defer cancelActivation()
		// Wait for the parent to compare the original database identity while
		// this connection already owns the SQLite lock. Recovery mutates state.
		commands := bufio.NewReaderSize(serveInput, stationtask.MaxRegistryRequestBytes)
		var stopInterrupt func() bool
		if interruptInput != nil {
			stopInterrupt = context.AfterFunc(ctx, interruptInput)
		}
		readErr := readRegistryActivation(commands, attach)
		if stopInterrupt != nil {
			stopInterrupt()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
		serveInput = commands
		if err := confirmRegistryAttachment(path, before, confirmParent); err != nil {
			return err
		}
	}
	var recovered *int
	var recoverTasks func(context.Context, *sql.Conn) (int, error)
	switch attach.Runtime {
	case desktopRuntime:
		recoverTasks = stationtask.RecoverDesktop
		ready.DesktopClipboard = true
	case boardRuntime:
		recoverTasks = stationtask.RecoverBoard
	case stationRuntime, productionRuntime:
		recoverTasks = stationtask.RecoverStation
		ready.DesktopClipboard = true
	}
	// The flash-probe finish decodes live_console_ids and port_alias, so a
	// newer collector may ask this owner to bind a USB echo. An older owner
	// rejects those fields; the collector then sends the original finish.
	ready.ProbeLinkBinding = attach.Runtime == boardRuntime || attach.Runtime == stationRuntime || production
	ready.SlotAnyUART = slotAnyUARTReady(attach.Runtime, production)
	ready.HideBatches = true
	ready.HideBatchReaders = true
	ready.IdentifyBatch = identifyBatchReady(attach.Runtime, production)
	ready.PairSlotControl = pairSlotControlReady(attach.Runtime, production)
	ready.USBOnlyDownload = usbOnlyDownloadReady(attach.Runtime, production)
	ready.DownloadPorts = ready.USBOnlyDownload
	if recoverTasks != nil {
		count, err := recoverTasks(ctx, conn)
		if err != nil {
			return err
		}
		if err := confirmRegistryAttachment(path, before, confirmParent); err != nil {
			return err
		}
		recovered = &count
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	audit := stationtask.TerminalAuditConfig{Directory: base}
	if attach.Runtime == boardRuntime || attach.Runtime == stationRuntime || production {
		audit.PerBoard, err = writeTerminalAuditShards(ctx, conn, attach.Schema)
		if err != nil {
			return err
		}
	}
	if production && attach.Schema == 17 && audit.PerBoard && interruptInput != nil {
		audit.Parallel = &stationtask.TerminalAuditParallel{
			Confirm:   func() error { return confirmRegistryAttachment(path, before, confirmParent) },
			Interrupt: interruptInput,
		}
		ready.TerminalAuditParallel = true
		ready.AuditPrepareParallel = true
	}
	ready.Recovered = recovered
	ready.AtomicTransferResults = attach.Runtime == stationRuntime || production
	ready.AtomicTransferLeases = ready.AtomicTransferResults
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := json.NewEncoder(output).Encode(ready); err != nil {
		return err
	}
	switch attach.Runtime {
	case desktopRuntime:
		return stationtask.ServeDesktopRegistry(serveCtx, serveInput, output, conn)
	case boardRuntime:
		return stationtask.ServeBoardRegistry(serveCtx, serveInput, output, conn, audit)
	case stationRuntime, productionRuntime:
		return stationtask.ServeStationRegistry(serveCtx, serveInput, output, conn, audit)
	default:
		return stationtask.ServeRegistry(serveCtx, serveInput, output, conn)
	}
}

func writeTerminalAuditShards(ctx context.Context, conn *sql.Conn, schema int) (bool, error) {
	if schema < 17 {
		return false, nil
	}
	if override, ok := os.LookupEnv("DECKLAB_TERMINAL_AUDIT_PER_BOARD"); ok {
		return override == "1", nil
	}
	var exists bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
		WHERE type='table' AND name='terminal_audit_bootstrap')`).Scan(&exists); err != nil || !exists {
		return false, err
	}
	var count int
	var policy string
	if err := conn.QueryRowContext(ctx, "SELECT count(*),coalesce(max(policy),'') FROM terminal_audit_bootstrap").
		Scan(&count, &policy); err != nil {
		return false, err
	}
	if count != 1 || policy != "per-board" {
		return false, errors.New("invalid terminal audit bootstrap choice")
	}
	return true, nil
}

func pinRegistry(ctx context.Context, conn *sql.Conn, expectedSchema int) (string, string, error) {
	var mode, version, sourceID string
	if err := conn.QueryRowContext(ctx, "PRAGMA locking_mode=EXCLUSIVE").Scan(&mode); err != nil || mode != "exclusive" {
		return "", "", errors.New("registry connection could not set exclusive locking")
	}
	for _, setting := range []string{"PRAGMA foreign_keys=ON", "PRAGMA synchronous=FULL", "BEGIN EXCLUSIVE"} {
		if _, err := conn.ExecContext(ctx, setting); err != nil {
			return "", "", err
		}
	}
	if err := stationtask.VerifyRegistry(ctx, conn); err != nil {
		return "", "", err
	}
	var schema int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&schema); err != nil || schema != expectedSchema {
		return "", "", errors.New("registry schema does not match attachment")
	}
	if err := conn.QueryRowContext(ctx, "SELECT sqlite_version(), sqlite_source_id()").Scan(&version, &sourceID); err != nil {
		return "", "", err
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return "", "", err
	}
	return version, sourceID, nil
}
