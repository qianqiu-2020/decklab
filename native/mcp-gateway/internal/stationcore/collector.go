//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"decklab/mcp-gateway/internal/stationaccess"
	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationcases"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationdb"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationsettings"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationterm"
	"decklab/mcp-gateway/internal/stationuart"
)

type Settings struct {
	Baud     int    `json:"baud"`
	DataBits int    `json:"data_bits"`
	StopBits int    `json:"stop_bits"`
	Parity   string `json:"parity"`
	Flow     string `json:"flow_control"`
}

func DefaultSettings() Settings { return Settings{115200, 8, 1, "N", "none"} }
func (s Settings) request() stationuart.CaptureRequest {
	return stationuart.CaptureRequest{Baud: s.Baud, DataBits: s.DataBits, Parity: s.Parity, StopBits: s.StopBits, Flow: s.Flow}
}

type Options struct {
	workbench                  stationcases.Workbench
	simulated                  bool
	Settings                   *stationsettings.Service
	DesktopWorker              string
	DesktopWorkerResolver      func() string
	FetchImage                 stationimage.Exchange
	BundleRoot                 string // Installed backend assets, independent of loader and Web overrides.
	Loaders                    string
	Flash                      stationflash.Execute
	FlashProgram               string
	LocalImport                stationflash.Execute
	RapidGzip                  bool
	FlashFlags                 stationflash.Capabilities
	ImageBrowse, ImageDownload string
	K3USBSpeed, USB2Ports      string
	Artifacts                  stationartifact.Policy
	ADBTerminal                func(context.Context, stationadb.Device, int, int) (stationadb.Terminal, error)
	SSHTerminal                func(context.Context, stationadb.SSHOptions, int, int, func() error) (stationadb.Terminal, error)
	TerminalIdle               time.Duration
	TerminalLimit              int
	ADB                        *stationadb.Client
	OpenSSH                    func(context.Context, stationadb.SSHOptions, string) (stationadb.Channel, error)
	Version                    string
	Base, Directory, Handoff   string
	Checkpoint                 string // optional private observation file
	Ports                      map[string]Settings
	Profiles                   *Profiles
	Default                    Settings
	TerminalWorker             string
	ChannelPlugins             string
	Reserved                   []string
	ExcludedSerial             []string
	Scrollback                 int
	AuditPolicy                stationdb.AuditPolicy
}

type Station struct {
	imageRecoveries sync.Map // original task ID -> struct{}, only while startup recovery is in progress

	links          *linkManager
	leaseDeadlines sync.Map // reservation ID -> *leaseDeadline, current collector only
	hiddenSerial   atomic.Pointer[map[string]bool]
	serialWarnings atomic.Pointer[[]object]
	journal        captureJournal
	usage          usageSampler
	rescue         rescueHelper
	discovery      wiringDiscovery
	adbScans       adbWiringScans
	retention      retentionState
	management     boardManagement
	desktops       desktopPool
	catalog        stationimage.Catalog
	imageAdmission sync.Mutex
	teamAuthoring  stationcases.Authoring
	pcCases        pcApprovals
	usb            flashScan
	flashCache     flashCache
	training       stationflash.TrainingCache
	tuning         stationflash.TuningStore
	echo           echoWatch
	artifacts      *stationartifact.Store
	config         Options
	started        time.Time
	grants         *stationaccess.Store
	streams        chan struct{}
	terminal       stationterm.Engine
	owner          *stationowner.Lock
	db             *stationdb.Database
	registry       *stationtask.LocalRegistry
	logs           *os.Root
	supportLog     atomic.Pointer[supportArchive]
	prior          handoff
	callouts       calloutObserver
	readUSB        func(context.Context) (*usbSnapshot, error)
	lastCheckpoint checkpointState
	scanStarted    bool // guarded by scan
	leaseHandoff   bool // checked only on the first scan, even if discovery fails
	ctx            context.Context
	stop           context.CancelFunc
	workers        sync.WaitGroup
	jobs           jobPool
	once           sync.Once
	closeErr       error

	// The directory lock protects only a snapshot of attachment references.
	// Never wait for registry, file or device I/O while holding it.
	mu         sync.RWMutex
	scan       sync.Mutex
	ports      map[string]*attachment
	failed     map[string]*attachment  // diagnostic-only, never available for input
	retries    map[string]readerRetry  // protected by scan
	detached   map[string]detachedPort // first reopen and display hints, protected by scan
	readerLost chan watchedReader
	boards     map[string]*board
	degraded   atomic.Bool
	wiring     atomic.Pointer[object]
	numbers    atomic.Pointer[controllerNumbers]
	scans      controlScans
}

type board struct {
	preview   atomic.Pointer[archivePreview]
	captures  atomic.Pointer[captureHistory]
	adbRecent atomic.Pointer[string]
	offline   atomic.Pointer[string]
	renamed   atomic.Pointer[string]
	reopened  atomic.Pointer[stationtask.ReopenedPort]
	record    stationtask.BoardRecord
	info      object
	archive   string
	adbPath   string
	index     stationlog.Index
}

func (b *board) lastRecord() stationtask.BoardRecord {
	record := b.record
	if port := b.reopened.Load(); port != nil {
		record.LastDev = port.Device
	}
	return record
}

func newBoard(v stationtask.BoardRecord, adbPath string) (*board, error) {
	if stationtask.IsPortControlKey(v.Serial) {
		return nil, errors.New("reserved port wiring reference cannot identify a board")
	}
	var info object
	if e := json.Unmarshal(v.Info, &info); e != nil || info == nil {
		return nil, errors.New("invalid stored board metadata")
	}
	source, _ := info["serial_source"].(string)
	directory, e := stationpath.ArchiveComponent(v.Serial, source)
	if e != nil {
		return nil, e
	}
	return &board{record: v, info: info, archive: directory, adbPath: adbPath}, nil
}

type attachment struct {
	reconnected          bool           // observed a new endpoint at the same location
	brief                briefReconnect // display and capture journal only
	readerLost           chan<- watchedReader
	portID               string // immutable for this reader, empty in board mode
	conflict             atomic.Pointer[stationuart.Conflict]
	failCount            int
	retryAt              time.Time
	readFailedAt         time.Time // read only after done closes
	roundTrip            serialRoundTrip
	uart                 uartObservation
	captures             *captureHistory
	rescueNote           atomic.Pointer[string]
	verifiedSSH          atomic.Pointer[verifiedSSHLink]
	pause                boardPause
	management           *boardManagement // shared UART exclusions, including helper resume
	echo                 *echoWatch
	controller           *controllerProbe
	inspecting           atomic.Bool
	shells               shellSet
	commandSSH           stationadb.SSHReuse
	verifiedADB          atomic.Pointer[stationadb.Device]
	observation          atomic.Pointer[runtimeObservation]
	updatedLabel         atomic.Pointer[string]
	watch                *autoProbe
	probeEdited          atomic.Bool
	port                 stationuart.Port
	callout              string // immutable registration of the open macOS callout and its USB parent
	usbPath              string // optional USB bus and port chain of this callout
	usbInterface         string // optional USB interface number of this callout
	id, temporary, label string
	settings             Settings
	board                *board
	device               *stationuart.Line
	log                  serialLog
	index                stationlog.Index
	input                serialInput
	leasedDesktop        desktopLeaseIdentity // guarded by Station.desktops.mu
	commands             commandLines
	screen               *stationterm.Screen
	snapshot             json.RawMessage
	stream               *window
	started              float64
	bytes                atomic.Int64
	written              *atomic.Int64 // same lifetime as the physical USB callout, including explicit board switches
	lastRX               atomic.Int64
	health               atomic.Int64
	stopping             atomic.Bool
	stop                 chan struct{}
	done                 chan struct{}
	write                sync.Mutex
	consoleTurns         consoleTurns
	// PTYs and desktop events share only a read lock. Board changes
	// take the write side until admission commits its durable hold.
	desktopInput      atomic.Pointer[desktopInputOwner]
	desktopClaim      sync.Mutex // protects the check and first claim of desktop input
	remoteInput       sync.RWMutex
	preparing         sync.Map
	inputs            terminalInputHistory
	lastTerminalInput time.Time // protected by write, scoped to this connection
	turnPending       *int64    // same lock, last typed setup without a confirmed reply
	// The reader, private capture and board switch serialize on dispatch. One line
	// descriptor is transferred between consecutive attachment generations.
	dispatch     sync.Mutex
	display      serialDisplay
	probes       atomic.Int64
	private      *internalCapture
	transfer     atomic.Pointer[directTransfer]
	successor    *attachment
	armedUntil   time.Time
	exitBoard    *board // Windows handoff candidate, protected by Station.scan
	newline      string
	operation    atomic.Pointer[operation]
	banners      banners
	profile      atomic.Pointer[profile]
	metadata     atomic.Pointer[object]
	lastIdentity atomic.Pointer[identityFailure]
}

func randomID() string { var b [12]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func (a *attachment) key() string {
	if a.board != nil {
		return a.board.name()
	}
	return a.consoleKey()
}

// A management switch changes the console key but keeps the UART's archive root.
// Neither key is an alias for selecting a board or issuing commands.
func (a *attachment) archiveKeys() []string {
	return []string{a.keyForMode(true), a.keyForMode(false)}
}

func (a *attachment) consoleKey() string {
	return a.keyForMode(a.portID != "")
}
func (a *attachment) keyForMode(byPort bool) string {
	if byPort {
		return "interface-" + a.temporary
	}
	return "unprovisioned-" + a.temporary
}
func (a *attachment) serial() string {
	if a.board != nil {
		return a.board.record.Serial
	}
	return ""
}
func (a *attachment) halt() {
	if !a.stopping.Swap(true) {
		close(a.stop)
		a.commandSSH.Drop("")
		a.pause.interrupt()
	}
}
func (a *attachment) receive() {
	for a != nil {
		a = a.readGeneration()
	}
}
func (a *attachment) readGeneration() *attachment {
	defer close(a.done)
	defer func() { a.snapshot = a.screen.Close() }()
	defer a.stopCapture()
	defer a.stream.close()
	defer func() {
		a.halt()
		a.write.Lock()
		if a.successor == nil && a.device != nil {
			a.device.Close()
		}
		a.write.Unlock()
	}()
	buf := make([]byte, 65536)
	for {
		n, healthy, err := a.readManaged(buf)
		a.dispatch.Lock()
		next := a.successor
		recipient := a
		if next != nil {
			// A second switch may have completed while this read was
			// blocked. Traverse forwards, pinning the actual recipient
			// until the bytes have been assigned to its log and screen.
			recipient = next
			recipient.dispatch.Lock()
			for recipient.successor != nil {
				newer := recipient.successor
				recipient.dispatch.Unlock()
				recipient = newer
				recipient.dispatch.Lock()
			}
		}
		if n > 0 {
			recipient.consume(buf[:n])
		} else if healthy {
			recipient.health.Store(time.Now().UnixNano())
		}
		if recipient != a {
			recipient.dispatch.Unlock()
		}
		if err != nil && next == nil && !a.stopping.Load() {
			a.readFailedAt = time.Now()
			notifyLoss(a.readerLost, a.watchAfterFailure(runtime.GOOS))
		}
		done := err != nil || a.stopping.Load()
		if done {
			a.halt()
		}
		a.dispatch.Unlock()
		if done {
			return next
		}
	}
}
func (a *attachment) consume(data []byte) {
	if a.echo != nil {
		a.echo.feed(a, data)
	}
	a.bytes.Add(int64(len(data)))
	a.lastRX.Store(time.Now().UnixNano())
	a.health.Store(a.lastRX.Load())
	defer a.observeArchive()
	off := a.stream.cursor() + int64(len(data))
	a.display.observe(data, off, len(a.stream.bytes))
	if p := a.private; p != nil {
		a.uart.resetSample()
		p.receive(a, data, off)
		a.stream.append(data)
		return
	}
	a.uart.observe(data)
	a.screen.Feed(data, off, true)
	a.banners.observe(data)
	if a.controller != nil {
		a.controller.observe(data)
	}
	a.stream.append(data)
	a.log.append(data)
	if a.watch != nil {
		a.watch.observe(a, data)
	}
}

func Open(ctx context.Context, opts Options) (s *Station, err error) {
	if !filepath.IsAbs(opts.Base) || opts.Directory == "" || runtime.GOOS != "windows" && !filepath.IsAbs(opts.Directory) {
		return nil, errors.New("supply an absolute station base and serial directory")
	}
	if opts.workbench.GUI == "" {
		opts.workbench = stationcases.Paths(opts.Base)
	}
	if opts.Settings == nil {
		opts.Settings = NewSettings(opts.Base, "backend")
	}
	if opts.Scrollback == 0 {
		opts.Scrollback = 256 << 10
	}
	if opts.Scrollback < 4096 || opts.Scrollback > 16<<20 {
		return nil, errors.New("invalid serial scrollback capacity")
	}
	if opts.Default == (Settings{}) {
		opts.Default = DefaultSettings()
	}
	if opts.Handoff == "" {
		opts.Handoff = filepath.Join(opts.Base, "collector-handoff.json")
	}
	if opts.Checkpoint == opts.Handoff || opts.simulated {
		opts.Checkpoint = ""
	}
	lock, e := stationowner.Acquire(opts.Base)
	if e != nil {
		return nil, e
	}
	if opts.ADBTerminal == nil {
		opts.ADBTerminal = stationadb.OpenADBTerminal
	}
	if opts.SSHTerminal == nil {
		opts.SSHTerminal = stationadb.OpenSSHTerminal
	}
	if opts.TerminalLimit <= 0 {
		opts.TerminalLimit = 8
	}
	if opts.TerminalIdle == 0 {
		opts.TerminalIdle = 30 * time.Minute
	}
	if opts.OpenSSH == nil {
		opts.OpenSSH = stationadb.PrepareSSH
	}
	if opts.ADB == nil {
		opts.ADB = stationadb.Local()
	}
	s = &Station{config: opts, owner: lock, ports: map[string]*attachment{}, boards: map[string]*board{}, callouts: platformCallouts, readUSB: platformUSB}
	s.readerLost = make(chan watchedReader, 32)
	s.filterSerialPorts(nil)
	s.streams = make(chan struct{}, 128)
	s.started = time.Now()
	s.terminal.Path = opts.TerminalWorker
	s.ctx, s.stop = context.WithCancel(context.Background())
	defer func(station *Station) {
		if err != nil {
			station.close(false)
		}
	}(s)
	// Use the hardware document that was loaded with the running settings.
	// An external file can be moved between validation and opening the
	// collector. A failed second read must not free dedicated control ports.
	if opts.Settings.Err() != nil {
		return nil, errors.New("unable to read station settings")
	}
	wiring := wiringDocument(&stationconfig.Snapshot{Documents: opts.Settings.Documents()})
	if wiring == nil {
		return nil, errors.New("invalid board control settings")
	}
	s.wiring.Store(&wiring)
	if err = s.validateManagement(); err != nil {
		return nil, err
	}
	if numbers, e := s.loadNumbers(); e == nil {
		s.numbers.Store(&numbers)
	}
	s.db, err = stationdb.OpenRegistry(ctx, filepath.Join(opts.Base, "registry.sqlite3"), opts.AuditPolicy)
	if err != nil {
		return nil, err
	}
	if s.prior, err = readHandoff(opts.Handoff, epoch(), uptime(), bootID()); err != nil {
		return nil, err
	}
	candidates := make(map[string]bool)
	if !opts.simulated && s.prior.file != nil {
		for _, record := range s.prior.byPath {
			candidates[record.Serial] = true
		}
	}
	s.leaseHandoff = len(candidates) > 0
	s.registry, err = stationtask.ConnectLocal(ctx, s.db.DB, opts.Base, s.db.WriteAudit, candidates)
	if err != nil {
		return nil, err
	}
	// A volatile observation must never nominate an owner for handoff. Load
	// it only after ConnectLocal has fenced the interrupted collector's work.
	if opts.Checkpoint != "" && s.prior.file == nil {
		if _, e := os.Lstat(opts.Handoff); errors.Is(e, os.ErrNotExist) {
			if h, e := readHandoff(opts.Checkpoint, epoch(), uptime(), bootID()); e == nil && h.file != nil {
				s.prior = h
			}
		}
	}
	s.artifacts, err = stationartifact.Open(stationpath.StoragePath(opts.Base), s.registry, opts.Artifacts, disk)
	if err != nil {
		return nil, err
	}
	if err = s.artifacts.Recover(ctx); err != nil {
		return nil, err
	}
	s.grants, err = stationaccess.Open(ctx, filepath.Join(opts.Base, "agent-grants.sqlite3"))
	if err != nil {
		return nil, err
	}
	root := filepath.Join(opts.Base, "logs")
	if err = os.MkdirAll(root, 0750); err != nil {
		return nil, err
	}
	if s.logs, err = os.OpenRoot(root); err != nil {
		return nil, err
	}
	dir, err := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "snapshot"})
	if err != nil {
		return nil, err
	}
	for _, v := range dir.Snapshot.Boards {
		record, e := newBoard(v, dir.Snapshot.ADBUSBPaths[v.Serial])
		if e != nil {
			return nil, e
		}
		s.boards[v.Serial] = record
	}
	s.journal.wake = make(chan struct{}, 1)
	if err = s.initLinks(ctx); err != nil {
		return nil, err
	}
	s.journal.done = s.ctx.Done()
	s.workers.Go(s.runCaptureJournal)
	s.workers.Go(s.expireStagedFiles)
	s.workers.Go(s.expireLeases)
	s.startImageRecovery()
	return s, nil
}

// A large digest or a busy file must not hold up attachment discovery.
func (s *Station) expireStagedFiles() {
	expiry := time.NewTicker(time.Minute)
	defer expiry.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-expiry.C:
			if !s.degrading() {
				_ = s.artifacts.Expire(s.ctx)
				_ = s.registry.ExpirePlans(s.ctx)
			}
		}
	}
}

// Run is owned by one service listener. A failed discovery leaves already
// open readers untouched, and a lost database owner ends the service.
func (s *Station) Run(ctx context.Context) error {
	s.startManagement(ctx)
	s.startUsage(ctx)
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	watch := make(reconnectWatch)
	for {
		if !s.config.simulated && runtime.GOOS == "linux" {
			rows := usbSerialWarnings("/sys/bus/usb/devices", "/run/udev/data")
			s.serialWarnings.Store(&rows)
		}
		err := s.Scan(ctx)
		if errors.Is(err, errHandoff) {
			return err
		}
		if failure := s.registry.Failure(); failure != nil {
			return failure
		}
		if err != nil && s.ctx.Err() != nil {
			return nil
		}
		watch.wait(ctx, s, tick.C)
		if s.ctx.Err() != nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
}

// Close may wait for workers with scan held. Let callers bound how long
// they wait for discovery without leaving a goroutine queued for the lock.
func (s *Station) lockScan(ctx context.Context) error {
	for ctx.Err() == nil {
		if s.scan.TryLock() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return ctx.Err()
}

var errHandoff = errors.New("cannot consume collector handoff")

func (s *Station) Scan(ctx context.Context) (result error) {
	if s.config.simulated {
		return nil
	}
	s.scan.Lock()
	defer s.scan.Unlock()
	if s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	if s.config.Checkpoint != "" {
		defer func() {
			if result == nil && ctx.Err() == nil {
				s.checkpoint()
			}
		}()
	}
	if !s.scanStarted {
		defer func() {
			if err := s.finishStartup(ctx); err != nil {
				s.scanStarted = false // Close must not publish a partial list.
				s.registry.Fence()
				result = errors.Join(result, errHandoff, err)
			}
		}()
	}
	var prev []stationuart.Port
	var keys []string
	stopped := map[string]bool{}
	for k, a := range s.ports {
		keys = append(keys, k)
		prev = append(prev, a.port)
		stopped[k] = a.stopping.Load()
	}
	found, e := stationuart.Discover(s.config.Directory, keys)
	if e != nil {
		return e
	}
	var missing map[string]time.Time
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		missing = s.missingCallouts(found)
	}
	found = s.filterSerialPorts(found)
	rescue, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "serial-rescue-blocked"})
	if e != nil {
		s.degraded.Store(true)
		return e
	}
	s.degraded.Store(false)
	reserved := s.managedPorts()
	found = slices.DeleteFunc(found, func(p stationuart.Port) bool {
		return reserved(p.Device) || slices.Contains(*rescue.Paths, p.Key) || slices.Contains(s.config.Reserved, p.Device) || slices.Contains(s.config.Reserved, p.Key)
	})
	plan, e := stationuart.Reconcile(prev, found, stopped)
	if e != nil {
		return e
	}
	// Check before opening any reader. The exclusive owner consumes the
	// original handoff only after the first scan, before serving clients.
	if !s.scanStarted {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := s.prior.check(); err != nil {
			return errors.Join(errHandoff, err)
		}
		s.scanStarted = true
	}
	// Retire every old handle first, including when the same adapter acquires
	// another path. Never let a late reader follow a reassigned device node.
	var retiring []*attachment
	byKey := map[string]stationuart.Port{}
	for _, p := range found {
		byKey[p.Key] = p
	}
	for key, retry := range s.retries {
		if !retry.matches(byKey[key], time.Now()) {
			delete(s.retries, key)
		}
	}
	for key, port := range s.detached {
		if !time.Now().Before(port.until) {
			delete(s.detached, key)
		}
	}
	s.mu.Lock()
	for key, a := range s.failed {
		if byKey[key] != a.port {
			delete(s.failed, key)
		}
	}
	s.mu.Unlock()
	for _, v := range plan {
		if a := s.ports[v.Key]; a != nil && (v.Retire || v.Next == "replace") {
			a.halt()
			retiring = append(retiring, a)
		}
	}
	for _, a := range retiring {
		select {
		case <-a.done:
		case <-ctx.Done():
			return ctx.Err()
		case <-s.ctx.Done():
			return s.ctx.Err()
		}
		s.rememberReader(a, byKey[a.port.Key], missing[a.port.Key])
		s.mu.Lock()
		delete(s.ports, a.port.Key)
		s.mu.Unlock()
	}
	// Snapshot all opening ports together. Idle scans and checkpoints never
	// launch a hardware inventory process.
	var instances map[string]observedCallout
	var arrivals map[string]portArrival
	if s.callouts != nil {
		var opening []stationuart.Port
		for _, v := range plan {
			if v.Next == "create" || v.Next == "replace" {
				opening = append(opening, byKey[v.Key])
			}
		}
		if len(opening) != 0 {
			instances = s.callouts(ctx, opening)
			for _, p := range opening {
				if s.detached[p.Key].confirmed == nil {
					continue
				}
				if arrivals == nil {
					arrivals = make(map[string]portArrival)
				}
				arrivals[p.Key] = macArrival(s.config.Directory, p, instances[p.Device], time.Now())
			}
		}
	}
	// Inspect all managed ports together. Never open a second reader to probe.
	readers := stationuart.ExternalReaders(found)
	// A failed registry transaction can be retried only while every scan
	// still sees the same instance without an external reader or open error.
	if s.config.Checkpoint != "" && s.prior.path == s.config.Checkpoint && len(s.prior.byPath) != 0 {
		s.mu.Lock()
		for key := range s.prior.byPath {
			p := byKey[key]
			if _, ok := s.prior.match(p, epoch(), uptime()); !ok || readers[p] != nil || s.failed[key] != nil {
				delete(s.prior.byPath, key)
			}
		}
		s.mu.Unlock()
	}
	for _, a := range s.ports {
		// An exclusive helper temporarily owns the port by design.
		if a.capturePaused() {
			a.conflict.Store(nil)
		} else {
			a.conflict.Store(readers[a.port])
		}
	}
	var first error
	for _, v := range plan {
		if v.Next != "create" && v.Next != "replace" {
			continue
		}
		if s.ctx.Err() != nil {
			return s.ctx.Err()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		p := byKey[v.Key]
		observed := instances[p.Device]
		// devfs can reuse the node. Backoff belongs to the old registration.
		if previous := s.failed[v.Key]; previous != nil && time.Now().Before(previous.retryAt) && !changedCalloutField(previous.callout, observed.instance) {
			continue
		}
		if e := s.attach(ctx, p, readers[p], observed, arrivals[p.Key]); e != nil && first == nil {
			first = e
		}
	}
	if first == nil {
		s.retention.once.Do(s.startRetention)
	}
	if !s.degrading() {
		s.numberNewControllers()
		for _, a := range s.ports {
			if a.portID == "" && a.conflict.Load() == nil && !a.stopping.Load() && a.roundTrip.claim(time.Now()) {
				v := view{a, a.board}
				s.workers.Go(func() { s.checkSerialHealth(v) })
			}
		}
	}
	return first
}

func (s *Station) attach(ctx context.Context, p stationuart.Port, external *stationuart.Conflict, observed observedCallout, arrival portArrival) error {
	// Never follow a conflicting reader or a failed first open with an
	// automatic board assignment. Retain only the owner's display hint.
	old := s.detached[p.Key]
	instance := observed.instance
	// A known USB controller cannot be the returning board's UART. This
	// also protects a recycled device node and a stale restart record.
	// A driver may reassign an old BSD name to another adapter or
	// interface. Only reject positive evidence of a mismatch.
	if observed.controller || changedCalloutField(old.usbPath, observed.usbPath) ||
		changedCalloutField(old.usbInterface, observed.usbInterface) {
		delete(s.retries, p.Key)
		delete(s.detached, p.Key)
		old = detachedPort{}
	}
	// devfs can reuse every field in a port fingerprint. Only the original
	// USB device and client can inherit the reader after an I/O error. A
	// different registration can only use the normal brief reconnect rule.
	if r, retry := s.retries[p.Key]; retry && s.callouts != nil && (external != nil || instance == "" || instance != r.callout) {
		delete(s.retries, p.Key)
	}
	var retrying detachedPort
	if old.confirmed != nil {
		hint := old
		hint.confirmed = nil
		s.detached[p.Key] = hint
		if external != nil {
			old.confirmed = nil
		} else if r := s.retries[p.Key]; (runtime.GOOS == "linux" || s.callouts != nil) &&
			r.board == old.confirmed && old.identity == p.Identity && r.matches(p, time.Now()) {
			// This is the old tty, not its replacement. Use the ordinary
			// same-reader retry, including its original screen and profile.
			retrying = old
			old.confirmed = nil
		} else {
			old.arrival = arrival
		}
	}
	pending, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "switch-pending", Port: &p.Key})
	if e != nil {
		return e
	}
	alias, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "attachment", Port: &p.Key})
	if e != nil {
		return e
	}
	hash := sha256.Sum256([]byte(p.Key))
	a := &attachment{echo: &s.echo, port: p, id: randomID(), temporary: hex.EncodeToString(hash[:8]), label: *alias.Label, started: epoch()}
	a.callout, a.usbPath, a.usbInterface = instance, observed.usbPath, observed.usbInterface
	if instance != "" {
		a.written = new(atomic.Int64)
	}
	if a.portID, e = s.registry.OpenPort(ctx, p.Key, a.id); e != nil {
		return e
	}
	a.conflict.Store(external)
	if external != nil && external.Kind == "reader" {
		// Wait for a verified reader without changing its termios. A lock
		// file alone is advisory and cannot block an otherwise usable port.
		a.settings = s.localProfile("", p.Key).line
		s.noteOpenFailure(a)
		return nil
	}
	skipBoard := pending.SwitchPending != nil || a.portID != "" || observed.controller
	line, screen, e := s.openReader(ctx, a, skipBoard, old)
	if e != nil {
		if errors.Is(e, errControlPort) {
			// A late alias is a dedicated controller, not a failed UART or
			// a candidate for a subsequent automatic identity transfer.
			delete(s.retries, p.Key)
			delete(s.detached, p.Key)
			s.mu.Lock()
			delete(s.failed, p.Key)
			delete(s.prior.byPath, p.Key)
			s.mu.Unlock()
			return nil
		}
		// A tty which went away during its own retry must not spend the
		// replacement's one chance or restart the two-second clock.
		if retrying.confirmed != nil && !skipBoard && s.failed[p.Key] == a && retrying.briefReconnect(time.Now()).elapsedMS != 0 &&
			(errors.Is(e, os.ErrNotExist) || errors.Is(e, syscall.EIO) || errors.Is(e, syscall.ENODEV) || errors.Is(e, syscall.ENXIO)) {
			s.detached[p.Key] = retrying
			if instance != "" {
				// A Mac may already have spent its one early wakeup.
				notifyLoss(s.readerLost, watchedReader{port: p, until: retrying.lost.Add(briefInterruption), failedCallout: instance})
			}
		}
		return e
	}
	attached := false
	defer func() {
		if !attached {
			line.Close()
		}
	}()
	a.device, a.stream = line, newWindow(s.config.Scrollback)
	a.stop, a.done = make(chan struct{}), make(chan struct{})
	a.screen = s.terminal.Screen("serial", 80, 24, s.config.Scrollback)
	a.log.root = s.logs
	a.log.directory = filepath.Join("_unprovisioned", a.temporary, a.id)
	if pending.SwitchPending != nil && a.portID == "" {
		a.armedUntil = autoDeadline(*pending.SwitchPending, time.Now())
	}
	if b := a.board; b != nil {
		b.offline.Store(nil)
		a.log.directory = b.archive
		a.banners.last.Store(screen.Banner)
		if off, ok := a.screen.Restore(screen.Screen); ok {
			a.stream.head = off
			a.display.restoreGeometry(screen.Geometry, off)
		}
	}
	// Bad probe preferences must never prevent passive capture.
	selected, e := s.readProfile(ctx, view{a, a.board})
	if e != nil {
		selected.probe, selected.command, selected.automatic = "manual", "", false
	}
	a.profile.Store(&selected)
	a.newline = selected.ending
	if !old.until.IsZero() {
		now := time.Now()
		a.reconnected = pending.SwitchPending == nil && a.portID == "" && (old.replacedBy(p, now) || a.brief.elapsedMS != 0)
		if a.reconnected && a.board == nil && external == nil {
			a.brief = old.briefReconnect(now)
		}
		delete(s.detached, p.Key)
	}
	s.armProbe(a)
	if a.portID == "" && a.board == nil && pending.SwitchPending == nil {
		if observed.controller {
			s.setControllerIdentity(a, observed.controllerID)
		} else if id, ok := stationuart.ControllerCandidate(a.port.Device); ok {
			s.setControllerCandidate(a, id)
		}
	}
	s.startCapture(a)
	inspect := a.controller != nil && !a.controllerReady()
	a.inspecting.Store(inspect)
	delete(s.retries, p.Key)
	s.mu.Lock()
	if s.prior.file != nil {
		delete(s.prior.byPath, p.Key)
	}
	delete(s.failed, p.Key)
	s.ports[p.Key] = a
	s.mu.Unlock()
	attached = true
	go a.receive()
	if inspect {
		s.workers.Go(func() {
			defer a.inspecting.Store(false)
			s.inspectController(a)
		})
	}
	return nil
}

func (s *Station) Close() error { return s.close(true) }
func (s *Station) close(publish bool) error {
	if s.config.simulated {
		publish = false
	}
	s.once.Do(func() {
		s.stop()
		if runtime.GOOS == "windows" {
			s.ReleaseWindows()
		}
		s.jobs.close()
		s.desktops.close("")
		s.scan.Lock()
		defer s.scan.Unlock()
		publish = publish && s.scanStarted
		var records []priorConnection
		if publish && runtime.GOOS == "windows" {
			ports, err := stationuart.Discover(s.config.Directory, nil)
			if err == nil {
				records = s.windowsHandoff(ports)
			}
		}
		for _, a := range s.ports {
			if runtime.GOOS != "windows" && publish && a.serial() != "" && !a.stopping.Load() &&
				(s.callouts == nil || s.checkpointEligible(a)) && stationuart.Attached(s.config.Directory, a.port) {
				records = append(records, a.priorObservation())
			}
			a.halt()
		}
		for _, a := range s.ports {
			<-a.done
		}
		s.workers.Wait()
		s.terminal.Close()
		for i, r := range records {
			records[i].Banner = s.ports[r.Key].banners.last.Load()
			records[i].Screen = s.ports[r.Key].snapshot
			records[i].Geometry = s.ports[r.Key].snapshotGeometry()
		}
		collect := func(e error) {
			if e != nil {
				s.closeErr = errors.Join(s.closeErr, e)
			}
		}
		if publish {
			if err := saveHandoff(s.config.Handoff, records); err != nil {
				collect(err)
			} else if s.config.Checkpoint != "" {
				_ = os.Remove(s.config.Checkpoint)
			}
		}
		if s.artifacts != nil {
			collect(s.artifacts.Close())
		}
		if s.logs != nil {
			collect(s.logs.Close())
		}
		if s.registry != nil {
			collect(s.flushCapture())
			collect(s.registry.Close())
		}
		if s.db != nil {
			collect(s.db.Close())
		}
		if s.grants != nil {
			collect(s.grants.Close())
		}
		collect(s.owner.Close())
	})
	return s.closeErr
}
func (s *Station) String() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return fmt.Sprintf("station with %d registered boards and %d attachments", len(s.boards), len(s.ports))
}

// Use the same per-endpoint backoff as the legacy collector. These snapshots
// have no descriptor, reader or board identity. A replaced adapter starts fresh.
func (s *Station) noteOpenFailure(a *attachment) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed == nil {
		s.failed = map[string]*attachment{}
	}
	a.failCount = 1
	if old := s.failed[a.port.Key]; old != nil && old.port == a.port && !changedCalloutField(old.callout, a.callout) {
		a.id, a.started = old.id, old.started
		a.failCount += old.failCount
	}
	a.retryAt = time.Now().Add(min(time.Minute, 5*time.Second<<min(a.failCount-1, 4)))
	if a.conflict.Load() != nil {
		// Reconsider external contention at the next normal scan. Keep
		// exponential backoff for unrelated driver and hardware failures.
		a.retryAt = time.Time{}
	}
	a.stopping.Store(true)
	s.failed[a.port.Key] = a
}
