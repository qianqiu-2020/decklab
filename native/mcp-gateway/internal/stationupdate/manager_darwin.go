package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationsettings"
)

// Only the managed, single-user station can switch itself. A portable ZIP,
// demo or another data directory never acquires this capability.
type macRuntime struct {
	*macStation
	ctx    context.Context
	stop   context.CancelFunc
	exited chan struct{}
	mu     sync.Mutex
	jobs   sync.WaitGroup
}

var activeMac atomic.Pointer[macRuntime]

type macServe func(context.Context, func(string)) error

func (m *macStation) running() (bool, error) {
	lock, err := stationowner.AcquireFile(filepath.Join(m.dir, "running.lock"))
	if errors.Is(err, stationowner.ErrBusy) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, lock.Close()
}

func (m *macStation) instance() string { return filepath.Join(m.dir, "instance.json") }

func (m *macStation) live(hash string) (object, error) {
	// A status poll during bootstrap must not win the service's flock.
	// A stale instance file alone is never enough to claim readiness.
	if _, err := os.Lstat(m.instance()); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	held, err := m.running()
	if err != nil || !held {
		return nil, err
	}
	data := readObject(m.instance(), 4096)
	pid, _ := data["pid"].(json.Number)
	id, err := strconv.Atoi(pid.String())
	u, parseErr := url.Parse(get(data, "url"))
	if err != nil || id <= 1 || data["sha256"] != hash || parseErr != nil || u.Scheme != "http" || u.User != nil ||
		net.ParseIP(u.Hostname()) == nil || u.Port() == "" || u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errMacRunning
	}
	return data, nil
}

func (m *macStation) run(ctx context.Context, serve macServe) error {
	lock, err := stationowner.AcquireFile(filepath.Join(m.dir, "running.lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	_ = os.Remove(m.instance())
	defer os.Remove(m.instance())
	state, err := m.load()
	if err != nil || state.Current.Hash == "" || m.checkAgent() != nil {
		return errMacConflict
	}
	b, err := macDirectory(m.root, "")
	if err != nil {
		return err
	}
	svc := New(m.root, m.base, b.version)
	next := state.Pending
	if next.Hash != "" {
		svc.Version = state.Current.Version
		switch {
		case b.hash == state.Current.Hash:
			// The process exited after saving intent but before swapping.
			err = m.abort(state)
		case b.hash != next.Hash:
			return errMacConflict
		case state.Starting:
			// The new executable previously exited without a ready signal.
			err = m.restore(state)
		default:
			state.Starting = true
			err = m.save(state)
		}
		if err != nil {
			return errors.Join(err, svc.record(request{version: next.Version}, "failed", err))
		}
	} else if b.ref() != state.Current {
		return errMacConflict
	} else if err = svc.interrupted(); err != nil {
		return err
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	rt := &macRuntime{macStation: m, ctx: ctx, stop: stop, exited: make(chan struct{})}
	ready := false
	var notifyErr error
	runErr := serve(work, func(addr string) {
		// Web can be restarted independently after a settings change.
		if !ready && next.Hash != "" {
			if notifyErr = m.finish(state); notifyErr != nil {
				stop()
				return
			}
			ready = true
			if notifyErr = svc.record(request{version: b.version}, "installed", nil); notifyErr != nil {
				stop()
				return
			}
			svc.prunePrepared(nil)
		}
		settings := stationsettings.New(m.base, "web").Environment()
		if settings["BASE"] != m.base || !filepath.IsAbs(settings["SOCKET"]) {
			notifyErr = errMacConflict
			stop()
			return
		}
		notifyErr = write(m.instance(), object{"pid": os.Getpid(), "url": addr, "sha256": b.hash, "collector": settings["SOCKET"]})
		if notifyErr != nil {
			stop()
			return
		}
		ready = true
		activeMac.Store(rt)
	})
	rt.mu.Lock()
	activeMac.CompareAndSwap(rt, nil)
	close(rt.exited)
	rt.mu.Unlock()
	rt.jobs.Wait()
	if !ready && next.Hash != "" {
		err = m.restore(state)
		return errors.Join(err, svc.record(request{version: next.Version}, "failed", err))
	}
	return errors.Join(notifyErr, runErr)
}

func (m *macStation) waitFor(ctx context.Context, hash string, running bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if running {
			if status, err := m.live(hash); err == nil && status != nil {
				return get(status, "url"), nil
			}
			if state, err := m.load(); err == nil && state.Pending.Hash == "" && hash != state.Current.Hash {
				return "", errMacRollback
			}
		} else if held, err := m.running(); err == nil && !held && !m.loaded(ctx) && ctx.Err() == nil {
			// The old process can release its lock just before launchd
			// removes the job. Bootstrap must not race that removal.
			return "", nil
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return "", ErrUnconfirmed
		}
	}
}

func (m *macStation) loaded(ctx context.Context) bool {
	return m.launch(ctx, "print", m.domain+"/"+macLabel) == nil
}

func (m *macStation) start(ctx context.Context, hash string) (string, error) {
	if m.checkAgent() != nil {
		return "", errMacConflict
	}
	if status, err := m.live(hash); err != nil || status != nil {
		return get(status, "url"), err
	}
	if !m.loaded(ctx) {
		// A portable copy may have started since the managed job stopped.
		// Do not register a KeepAlive job competing for the same services.
		if err := m.offline(func() error { return nil }); err != nil {
			return "", err
		}
		if m.launch(ctx, "bootstrap", m.domain, m.plist) != nil && !m.loaded(ctx) {
			if ctx.Err() != nil {
				return "", ErrUnconfirmed
			}
			return "", errMacSession
		}
	}
	return m.waitFor(ctx, hash, true)
}

// For manual stops, offline upgrades and Web-initiated upgrades the final
// cutover uses the same collector gate and the same Agent idle check. The
// lease remains open until the old station has actually returned.
func (m *macStation) stopRunning(ctx context.Context, current macCopy, self *macRuntime) (bool, error) {
	status, err := m.live(current.Hash)
	if err != nil {
		return false, err
	}
	if status == nil {
		if self != nil {
			return false, errMacRunning
		}
		if !m.loaded(ctx) {
			return false, ctx.Err()
		}
		// A failed KeepAlive job may be waiting to restart. It has no
		// collector lease to ask for. Only unload it while all three
		// ownership locks are free and the installed job still matches.
		return false, m.inactive(func() error {
			if err := m.launch(ctx, "bootout", m.domain, m.plist); err != nil {
				return ErrUnconfirmed
			}
			return nil
		})
	}
	if m.checkAgent() != nil || !m.loaded(ctx) {
		return false, errMacConflict
	}
	pid, _ := strconv.Atoi(status["pid"].(json.Number).String())
	svc := Service{collector: get(status, "collector")}
	lease, err := svc.acquireLease(ctx, func(check context.Context) bool {
		return nativeAgentIdle(check, filepath.Join(m.base, "agent.sock"), pid)
	})
	if err != nil {
		return false, err
	}
	defer lease.Close()
	if self != nil {
		if activeMac.Load() != self || pid != os.Getpid() {
			return false, errMacConflict
		}
		self.stop()
		select {
		case <-self.exited:
			return true, nil
		case <-ctx.Done():
			return false, ErrUnconfirmed
		}
	}
	if err := m.launch(ctx, "bootout", m.domain, m.plist); err != nil && m.loaded(ctx) {
		return false, ErrUnconfirmed
	}
	_, err = m.waitFor(ctx, current.Hash, false)
	return true, err
}

func (m *macStation) inactive(change func() error) error {
	lock, err := stationowner.AcquireFile(filepath.Join(m.dir, "running.lock"))
	if err != nil {
		return errMacRunning
	}
	defer lock.Close()
	if m.checkAgent() != nil {
		return errMacConflict
	}
	return m.offline(change)
}

func (m *macStation) offline(change func() error) error {
	collector, err := stationowner.Acquire(m.base)
	if err != nil {
		return errMacRunning
	}
	defer collector.Close()
	web, err := stationowner.AcquireWeb(m.base)
	if err != nil {
		return errMacRunning
	}
	defer web.Close()
	return change()
}

// A macOS LaunchAgent and the local CLI belong to the same account. Hold a
// short exclusive lock across stopping AND swapping, including offline use.
func (m *macStation) cutover(ctx context.Context, state macState, self *macRuntime, change func() error) error {
	gate, err := stationowner.AcquireFile(filepath.Join(m.dir, "cutover.lock"))
	if err != nil {
		return errBusy
	}
	defer gate.Close()
	running, err := m.stopRunning(ctx, state.Current, self)
	if err != nil {
		return err
	}
	err = m.offline(change)
	if err != nil && running && self == nil {
		_, restartErr := m.start(ctx, state.Current.Hash)
		return errors.Join(err, restartErr)
	}
	return err
}
