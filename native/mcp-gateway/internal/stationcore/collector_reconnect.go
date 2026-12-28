//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

// A second registry failure during startup must not turn a partial scan
// into a fresh handoff. Leave the file and its original deadlines intact.
func (s *Station) finishStartup(ctx context.Context) error {
	if s.leaseHandoff {
		s.leaseHandoff = false
		if err := s.finishLeaseHandoff(context.WithoutCancel(ctx)); err != nil {
			return err
		}
	}
	if !s.scanStarted || s.prior.file == nil {
		return nil
	}
	if s.registry.Lost() {
		return stationtask.ErrRegistryLost
	}
	if err := errors.Join(ctx.Err(), s.ctx.Err()); err != nil {
		return err
	}
	if s.prior.path == s.config.Checkpoint {
		// Attach consumes each matched entry. Keep any rolled-back
		// attachment for the next scan, with its original deadline.
		return s.prior.check()
	}
	return s.prior.consume()
}

// Only the first scan runs before the collector accepts clients. At that
// point every confirmed reader came through the original instance match
// and transactional Attach checks. A missing or failed reader cannot carry
// an owner, even if it happens to open on a later scan.
func (s *Station) finishLeaseHandoff(ctx context.Context) error {
	attached := make(map[string]bool)
	if s.scanStarted && !s.degrading() {
		for _, a := range s.ports {
			if a.board != nil && text(a.board.info, "identity_status") == "confirmed" && !a.stopping.Load() && stationuart.Attached(s.config.Directory, a.port) {
				attached[a.serial()] = true
			}
		}
	}
	return s.registry.FinishHandoff(ctx, attached)
}

// A retry crosses a failed open only while every scan still observes the
// original instance. It never transfers a descriptor, writer or client lease.
type readerRetry struct {
	port    stationuart.Port
	callout string
	board   *board
	lost    time.Time
	banner  *banner
	screen  json.RawMessage
	grid    json.RawMessage
}

// On some systems (including macOS) the monotonic clock pauses during
// sleep. Use both clocks so neither a suspend nor a wall clock adjustment
// can extend automatic identity recovery. A negative age is unusable.
func interruptionAge(active, wall time.Duration) time.Duration {
	if active < 0 || wall < 0 {
		return -1
	}
	return max(active, wall)
}

func (r readerRetry) matches(p stationuart.Port, now time.Time) bool {
	age := interruptionAge(now.Sub(r.lost), now.Round(0).Sub(r.lost))
	return r.board != nil && r.port == p && age >= 0 && age < adoptionSeconds*time.Second
}

const briefInterruption = 2 * time.Second

// In between normal scans, check device metadata only while waiting for a
// failed reader's replacement. A persistent error on an unchanged device
// must not create a tight open/fail loop. Only Scan may open the new line.
type reconnectWatch map[string]watchedReader

type watchedReader struct {
	port          stationuart.Port
	until         time.Time
	missing       bool
	retrySame     bool
	failedCallout string
}

func notifyLoss(queue chan<- watchedReader, watch watchedReader) {
	select {
	case queue <- watch:
	default: // the normal scan is always available
	}
}

// Discovery can see the device disappear before the reader reports a hangup.
// Check the raw snapshot before filtering or stopping any readers. An
// excluded port, paused capture or deliberate stop is not a disconnect.
func (s *Station) missingCallouts(found []stationuart.Port) map[string]time.Time {
	now := time.Now()
	missing := make(map[string]time.Time, len(s.ports))
	for key, a := range s.ports {
		if !a.stopping.Load() {
			missing[key] = now
		}
	}
	for _, p := range found {
		delete(missing, p.Key)
	}
	for key := range missing {
		_, err := os.Stat(filepath.Join(s.config.Directory, key))
		if !errors.Is(err, os.ErrNotExist) || s.ports[key].capturePaused() {
			delete(missing, key)
			continue
		}
		// On Linux the slot is typically a udev alias. Removing only the
		// link while its original tty still exists is not a measured loss.
		if runtime.GOOS == "linux" {
			if _, err := os.Stat(s.ports[key].port.Device); !errors.Is(err, os.ErrNotExist) {
				delete(missing, key)
			}
		}
	}
	return missing
}

func (a *attachment) watchAfterFailure(platform string) watchedReader {
	// A Mac can recycle all devfs identifiers between polls. Allow one early
	// scan after a working reader fails, but require an observed change if
	// a freshly opened, silent driver immediately fails again.
	age := float64(a.readFailedAt.UnixNano())/1e9 - a.started
	watch := watchedReader{
		port: a.port, until: a.readFailedAt.Add(briefInterruption),
		retrySame: platform == "darwin" && (a.bytes.Load() > 0 || age >= briefInterruption.Seconds()),
	}
	// Even a silent reader can be unplugged and replaced between polls.
	// Watch its registration until the original deadline, without reopening
	// an unchanged driver or following the previous board after a switch.
	if platform == "darwin" && !watch.retrySame && !a.readFailedAt.Before(a.switchDeadline()) {
		watch.failedCallout = a.callout
	}
	return watch
}

func (w reconnectWatch) changed(found []stationuart.Port, platform string) bool {
	reusable := platform == "windows" || platform == "darwin"
	changed := false
	for key, watch := range w {
		seen := false
		for _, p := range found {
			if p.Key != key {
				continue
			}
			seen = true
			if p.Identity != [3]uint64{} && (p.Identity != watch.port.Identity || watch.retrySame ||
				reusable && (watch.missing || p.Device != watch.port.Device)) {
				delete(w, key)
				changed = true
			}
			break
		}
		// Both the name and fingerprint may be reused. Let Scan observe
		// the disappearance once, even if both will be identical on return.
		if reusable && !seen && !watch.missing {
			watch.missing = true
			w[key] = watch
			changed = true
		}
	}
	return changed
}

func changedCalloutField(before, after string) bool {
	return before != "" && after != "" && before != after
}

// A Mac reader may disappear just after opening or during a retry. Check
// only the failed registrations, together, until the original deadline.
func (w reconnectWatch) replacedCallout(ctx context.Context, s *Station, found []stationuart.Port) bool {
	var same []stationuart.Port
	var until time.Time
	for _, p := range found {
		if watch := w[p.Key]; watch.failedCallout != "" && p == watch.port {
			same = append(same, p)
			if until.Before(watch.until) {
				until = watch.until
			}
		}
	}
	if len(same) == 0 || s.callouts == nil {
		return false
	}
	ctx, cancel := context.WithDeadline(ctx, until)
	defer cancel()
	current := s.callouts(ctx, same)
	for _, p := range same {
		if changedCalloutField(w[p.Key].failedCallout, current[p.Device].instance) {
			delete(w, p.Key)
			return true
		}
	}
	return false
}

// A 100 ms poll can skip the end of a two-second interruption. Only
// poll faster for an actually missing Mac node, never to repeat ioreg
// against an unchanged device.
func (w reconnectWatch) pollInterval(now time.Time, platform string) time.Duration {
	delay := 100 * time.Millisecond
	if platform == "darwin" {
		for _, d := range w {
			left := d.until.Sub(now)
			if !d.missing || left <= 0 {
				continue
			}
			if left <= 20*time.Millisecond {
				return time.Millisecond
			}
			if left <= 250*time.Millisecond {
				delay = 5 * time.Millisecond
			}
		}
	}
	return delay
}

func (w reconnectWatch) wait(ctx context.Context, s *Station, tick <-chan time.Time) {
	var retry <-chan time.Time
	var updates <-chan struct{}
	watching := false
	for {
		if len(w) > 0 && retry == nil {
			retry = time.After(w.pollInterval(time.Now(), runtime.GOOS))
		}
		if runtime.GOOS == "darwin" && !watching {
			for _, d := range w {
				if d.missing {
					watch, cancel := context.WithTimeout(ctx, briefInterruption)
					defer cancel()
					updates = calloutUpdates(watch, s.config.Directory)
					watching = true
					break
				}
			}
		}
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case <-s.ctx.Done():
			return
		case <-tick:
			return
		case watch := <-s.readerLost:
			if p := watch.port; p.Identity != [3]uint64{} && p.Key != "" {
				w[p.Key] = watch
			}
			continue
		case _, ok := <-updates:
			if !ok {
				updates = nil
				continue
			}
			now = time.Now()
		case now = <-retry:
			retry = nil
		}
		keys := make([]string, 0, len(w))
		timer := retry == nil
		ready := timer
		for key, d := range w {
			if now.Before(d.until) {
				keys = append(keys, key)
				if !ready && d.missing {
					info, err := os.Stat(filepath.Join(s.config.Directory, key))
					ready = err == nil && info.Mode()&os.ModeCharDevice != 0
				}
			} else {
				delete(w, key)
			}
		}
		if len(keys) == 0 || !ready {
			continue
		}
		// An unrelated directory write must not trigger a new ioreg query.
		// Keep the timer running so directory traffic cannot starve retries.
		found, err := stationuart.Discover(s.config.Directory, keys)
		if err == nil && (w.changed(found, runtime.GOOS) || timer && w.replacedCallout(ctx, s, found)) {
			return
		}
	}
}

// A Mac can spend a significant part of the reconnect window checking
// readers with lsof. Count the outage up to the first verified appearance,
// not the end of this check. This evidence is local to a single Scan.
type portArrival struct {
	at   time.Time
	link string
	info os.FileInfo
}

func macArrival(directory string, p stationuart.Port, observed observedCallout, now time.Time) portArrival {
	// For hardware, currentCallout verifies the exact registration again
	// after open. Without it, keep the stricter open-time deadline.
	if observed.instance != "" {
		return portArrival{at: now}
	}
	if !stationuart.MacCallout(p.Device) {
		// Custom slots may point to a virtual terminal with no USB parent.
		path := filepath.Join(directory, p.Key)
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 && !info.ModTime().After(now) {
			return portArrival{at: now, link: path, info: info}
		}
	}
	return portArrival{}
}

func (a portArrival) valid(now time.Time) bool {
	// A hung scan, suspend or backwards clock must not preserve evidence.
	if age := interruptionAge(now.Sub(a.at), now.Round(0).Sub(a.at)); age < 0 || age > briefInterruption {
		return false
	}
	if a.info == nil {
		return true
	}
	info, err := os.Lstat(a.link)
	return err == nil && os.SameFile(a.info, info) && a.info.ModTime().Equal(info.ModTime())
}

// Only a confirmed reader can supply a board for the first reopen after
// a measured interruption. A display hint can outlive that opportunity,
// but cannot turn a pending reader into a confirmed one.
type detachedPort struct {
	arrival        portArrival
	identity       [3]uint64
	usbPath        string
	usbInterface   string
	until          time.Time
	lost           time.Time
	confirmed      *board
	previousSerial string
	disconnectedAt float64
}

type briefReconnect struct {
	elapsedMS      int64
	previousSerial string
	disconnectedAt float64
}

func (d detachedPort) briefReconnect(now time.Time) briefReconnect {
	if !d.arrival.at.IsZero() {
		if !d.arrival.valid(now) {
			return briefReconnect{}
		}
		now = d.arrival.at
	}
	gap := interruptionAge(now.Sub(d.lost), now.Round(0).Sub(d.lost))
	if d.lost.IsZero() || gap <= 0 || gap > briefInterruption {
		return briefReconnect{}
	}
	return briefReconnect{max(1, gap.Milliseconds()), d.previousSerial, d.disconnectedAt}
}

func (d detachedPort) replacedBy(p stationuart.Port, now time.Time) bool {
	return now.Before(d.until) && d.identity != [3]uint64{} && p.Identity != [3]uint64{} && d.identity != p.Identity
}

func (d detachedPort) canResume(p stationuart.Port, now time.Time, platform string) bool {
	if d.confirmed == nil || d.confirmed.record.LastPath != p.Key || d.briefReconnect(now).elapsedMS == 0 ||
		d.identity == [3]uint64{} || p.Identity == [3]uint64{} {
		return false
	}
	switch platform {
	case "windows":
		// Windows fingerprints the adapter even if the COM number changes.
		return !transientCOM.MatchString(p.Key) && d.identity == p.Identity
	case "darwin":
		// The same callout name (or configured slot) is the anchor. A new
		// device node may have either the same or a different fingerprint.
		return true
	default:
		return d.replacedBy(p, now)
	}
}

// Called under scan after the reader and its last writer have released the line.
func (s *Station) rememberReader(a *attachment, observed stationuart.Port, missingSince time.Time) {
	lost := a.readFailedAt
	if !missingSince.IsZero() && (lost.IsZero() || missingSince.Before(lost)) {
		lost = missingSince
		notifyLoss(a.readerLost, watchedReader{port: a.port, until: lost.Add(briefInterruption), missing: true})
	}
	// Darwin may recycle a device node. Linux may still show the dying
	// tty in this scan. Keep a brief recovery candidate in both cases.
	unixLoss := !lost.IsZero() && (runtime.GOOS == "darwin" || runtime.GOOS == "linux")
	if a.port.Identity != [3]uint64{} && (a.port != observed || unixLoss) && a.portID == "" && a.controller == nil &&
		a.port.Key != "" && !(runtime.GOOS == "windows" && transientCOM.MatchString(a.port.Key)) {
		if s.detached == nil {
			s.detached = make(map[string]detachedPort)
		}
		d := detachedPort{identity: a.port.Identity, usbPath: a.usbPath, usbInterface: a.usbInterface, until: time.Now().Add(2 * time.Minute), lost: lost}
		if !d.lost.IsZero() {
			events := view{a: a}.captureEvents()
			if n := len(events); n > 0 && events[n-1].Event == "serial-reader-disconnected" {
				d.disconnectedAt = events[n-1].At
			}
			if a.lastIdentity.Load() == nil && a.conflict.Load() == nil && !time.Now().Before(a.switchDeadline()) && !s.degrading() {
				if a.board == nil {
					d.previousSerial = a.brief.previousSerial
				} else if s.boards[a.serial()] == a.board && text(a.board.info, "identity_status") == "confirmed" {
					d.previousSerial = a.serial()
					d.confirmed = a.board
				}
			}
		}
		s.detached[a.port.Key] = d
	}
	if runtime.GOOS == "darwin" && (a.callout == "" || a.conflict.Load() != nil || a.portID != "" || a.controller != nil) ||
		a.readFailedAt.IsZero() || a.port != observed || a.board == nil ||
		text(a.board.info, "identity_status") != "confirmed" || a.lastIdentity.Load() != nil ||
		time.Now().Before(a.switchDeadline()) || s.boards[a.serial()] != a.board || s.degrading() {
		return
	}
	if s.retries == nil {
		s.retries = make(map[string]readerRetry)
	}
	s.retries[a.port.Key] = readerRetry{
		port: a.port, callout: a.callout, board: a.board, lost: a.readFailedAt,
		banner: a.banners.last.Load(), screen: a.snapshot, grid: a.snapshotGeometry(),
	}
}

// Only an observed connection can select a board profile before opening.
// Last-path history and stale handoff records remain display hints.
func (s *Station) readerBoard(ctx context.Context, a *attachment, old detachedPort) (*board, *priorConnection, func() bool, error) {
	p := a.port
	if p.Identity == [3]uint64{} ||
		runtime.GOOS == "windows" && transientCOM.MatchString(p.Key) {
		return nil, nil, nil, nil
	}
	if s.degrading() {
		// A busy writer is not evidence that this port is unassigned.
		// Leave the handoff for the next scan instead of consuming it.
		return nil, nil, nil, stationtask.ErrRegistryLost
	}
	v, ok := s.prior.match(p, epoch(), uptime())
	if s.callouts != nil {
		// This applies only to cross-process adoption. A measured two-second
		// disconnect below may legitimately have a new registration.
		ok = ok && a.callout != "" && v.Callout == a.callout
	}
	eligible := func() bool { return s.prior.eligible(epoch(), uptime()) }
	if old.confirmed != nil {
		// Restore the board profile and archive only. The previous terminal,
		// its prompt, input owner and in-flight commands belong to the old ID.
		v = priorConnection{Serial: old.confirmed.record.Serial}
		eligible = func() bool { return old.canResume(p, time.Now(), runtime.GOOS) }
		ok = eligible() && s.boards[v.Serial] == old.confirmed
		if ok {
			_, controller := stationuart.ControllerCandidate(p.Device)
			ok = !controller
		}
	} else if r, retry := s.retries[p.Key]; retry {
		eligible = func() bool { return r.matches(p, time.Now()) }
		v = priorConnection{Serial: r.board.record.Serial, Callout: r.callout, Banner: r.banner, Screen: r.screen, Geometry: r.grid}
		ok = eligible() && s.boards[v.Serial] == r.board
	}
	b := s.boards[v.Serial]
	if !ok || b == nil {
		return nil, nil, nil, nil
	}
	for _, existing := range s.ports {
		if existing.serial() == v.Serial {
			return nil, nil, nil, nil
		}
	}
	row, err := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &v.Serial})
	if err != nil {
		return nil, nil, nil, err
	}
	if row.Record == nil || row.Record.Board == nil || row.Record.DetectedAt != nil ||
		old.confirmed != nil && row.Record.Board.LastPath != p.Key {
		return nil, nil, nil, nil
	}
	checkpoint := s.config.Checkpoint != "" && s.prior.path == s.config.Checkpoint
	if v.Key != "" && (checkpoint || s.callouts != nil) &&
		(row.Record.Board.LastPath != p.Key || row.Record.Board.LastDev != p.Device || text(b.info, "identity_status") != "confirmed") {
		return nil, nil, nil, nil
	}
	if checkpoint && v.Key != "" {
		// A board switch retires the old connection even if the USB adapter
		// never moved. Check the journal before selecting any board profile.
		if v.Previous == "" {
			return nil, nil, nil, nil
		}
		if bound, err := s.registry.ObservedAttachment(ctx, v.Serial, v.Previous); err != nil || !bound {
			return nil, nil, nil, err
		}
		v.Banner, v.Screen, v.Geometry = nil, nil, nil
	}
	valid := func() bool {
		// Attach rejects new writes while the registry is slow. Once inside
		// its transaction, the slow writer can only be Attach itself. Check
		// actual loss and the original evidence again, even after a long wait.
		return ctx.Err() == nil && s.ctx.Err() == nil && !s.registry.Lost() &&
			stationuart.Attached(s.config.Directory, p) && eligible()
	}
	return b, &v, valid, nil
}

// macOS may reuse a BSD name while the line is opening. Verify the instance
// just observed, not the one that preceded a legitimate brief reconnect.
func (s *Station) currentCallout(ctx context.Context, a *attachment) bool {
	if s.callouts == nil {
		return true
	}
	if a.callout == "" {
		return false
	}
	want := observedCallout{instance: a.callout, usbPath: a.usbPath, usbInterface: a.usbInterface}
	if a.controller != nil {
		want.controller = true
		want.controllerID = a.controller.identity
	}
	return s.callouts(ctx, []stationuart.Port{a.port})[a.port.Device] == want
}

func (s *Station) openReader(ctx context.Context, a *attachment, pending bool, old detachedPort) (*stationuart.Line, *priorConnection, error) {
	p := a.port
	if !pending {
		b, screen, valid, err := s.readerBoard(ctx, a, old)
		if err != nil {
			return nil, nil, err
		}
		if b != nil && valid() {
			line, err := s.openProfile(a, b.record.Serial)
			if err != nil {
				return nil, nil, err
			}
			if a.callout != "" && !s.currentCallout(ctx, a) {
				line.Close()
				delete(s.retries, p.Key)
				s.mu.Lock()
				delete(s.prior.byPath, p.Key)
				s.mu.Unlock()
				return nil, nil, errors.New("serial registration changed while opening")
			}
			reopened := time.Now()
			var port *stationtask.ReopenedPort
			if old.confirmed != nil {
				port = &stationtask.ReopenedPort{Path: p.Key, Device: p.Device}
			}
			// Registry checks for conflicts and calls valid again before commit.
			err = s.registry.Attach(ctx, b.record.Serial, a.id, port, valid)
			if err == nil {
				a.board = b
				if port != nil {
					b.reopened.Store(port)
					a.brief = old.briefReconnect(reopened)
				}
				return line, screen, nil
			}
			line.Close()
			var failure *stationtask.QueueFailure
			if !errors.As(err, &failure) || failure.Status != 409 {
				return nil, nil, err
			}
		}
	}
	// An expired or rejected connection must not keep board-specific line
	// settings. Always close the previous line before opening a pending one.
	delete(s.retries, p.Key)
	line, err := s.openProfile(a, "")
	return line, nil, err
}

var errControlPort = errors.New("serial port reserved for board control")

func (a *attachment) openLine() (*stationuart.Line, error) {
	// An adapter's by-id link can appear or move between discovery and
	// open, including a retry or a paused reader returning from a helper.
	reserved := func() bool {
		return a.management != nil && a.management.reservedPorts()(a.port.Device)
	}
	if reserved() {
		return nil, errControlPort
	}
	req := a.settings.request()
	req.Written = a.written
	line, err := stationuart.OpenLine(a.port, req)
	if reserved() {
		if line != nil {
			line.Close()
		}
		return nil, errControlPort
	}
	return line, err
}

func (s *Station) openProfile(a *attachment, serial string) (*stationuart.Line, error) {
	a.settings = s.localProfile(serial, a.port.Key).line
	a.management = &s.management
	line, err := a.openLine()
	if err != nil {
		if !errors.Is(err, errControlPort) {
			a.conflict.Store(stationuart.OpenConflict(err))
			s.noteOpenFailure(a)
		}
		return nil, err
	}
	if !stationuart.Attached(s.config.Directory, a.port) {
		line.Close()
		delete(s.retries, a.port.Key)
		return nil, errors.New("serial endpoint replaced")
	}
	return line, nil
}
