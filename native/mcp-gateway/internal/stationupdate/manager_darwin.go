package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
)

// Only the managed, single-user station can switch itself. A portable ZIP,
// demo or another data directory never acquires this capability.
type macRuntime struct {
	*macStation
	ctx      context.Context
	stop     context.CancelFunc
	exited   chan struct{}
	mu       sync.Mutex
	jobs     sync.WaitGroup
	ready    atomic.Bool
	agentPID int
	publish  func()
}

var activeMac atomic.Pointer[macRuntime]

// MacAgentPID records the managed Agent child. Zero explicitly withdraws
// readiness until a replacement is listening. Report zero before the first
// Web URL if the Agent is still starting. Older combined launchers
// never report a child and use their own PID.
func MacAgentPID(pid int) {
	rt := activeMac.Load()
	if rt == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if activeMac.Load() != rt {
		return
	}
	if pid <= 1 {
		pid = 0
	}
	rt.agentPID = pid
	rt.publish()
}

type macServe func(context.Context, func(string, string)) error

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

func macAgentID(status object) int {
	value, split := status["agent_pid"]
	if !split {
		value = status["pid"]
	}
	number, _ := value.(json.Number)
	id, err := strconv.ParseInt(number.String(), 10, 32)
	if err != nil {
		return 0
	}
	return int(id)
}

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
	if macAgentID(data) <= 1 {
		return nil, ErrUnconfirmed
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
	if err != nil || state.Operation != "" || state.Current.Hash == "" || m.checkAgent() != nil {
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
	} else if operation, e := m.lock(); e == nil {
		// launchd can restart during a CLI download. Only finalize an
		// abandoned receipt when no command still owns the operation.
		_ = m.clearStage()
		_ = m.discardDownload()
		err = svc.interrupted()
		operation.Close()
		if err != nil {
			return err
		}
	} else if !errors.Is(e, errBusy) {
		return e
	}
	work, stop := context.WithCancel(ctx)
	defer stop()
	rt := &macRuntime{macStation: m, ctx: ctx, stop: stop, exited: make(chan struct{}), agentPID: -1}
	committed := false
	var notifyErr error
	var instance object
	var webReady bool
	// Web and Agent may independently return in either order. Publish their
	// current generation together, but finish a staged upgrade only once.
	rt.publish = func() {
		if instance == nil || work.Err() != nil {
			return
		}
		switch {
		case !webReady:
			instance["agent_pid"] = 0
		case rt.agentPID >= 0:
			instance["agent_pid"] = rt.agentPID
		default:
			delete(instance, "agent_pid")
		}
		rt.ready.Store(false)
		if webReady && rt.agentPID != 0 && !committed && next.Hash != "" {
			if notifyErr = m.finish(state); notifyErr != nil {
				stop()
				return
			}
			committed = true
			if notifyErr = svc.record(request{version: b.version}, "installed", nil); notifyErr != nil {
				stop()
				return
			}
			svc.prunePrepared(nil)
			// Only the accepted new generation can install its CA. Never
			// prompt on Web/Agent reconnects, login, rollback or failed swaps.
			// Use the rollback slot as well as the digest. Reinstalling the
			// same release from a new archive must check the keychain again.
			if next != state.Previous {
				if _, e := os.Lstat(filepath.Join(m.root, macCAFile)); e == nil {
					m.saveCAStatus(b.hash, "checking")
					rt.jobs.Add(1)
					go func() {
						defer rt.jobs.Done()
						m.checkInstalledCA(work, b.hash)
					}()
				}
			}
		}
		if err := write(m.instance(), instance); err != nil {
			_ = os.Remove(m.instance())
			if !committed {
				notifyErr = err
				stop()
			}
			return
		}
		if webReady && rt.agentPID != 0 {
			committed = true
			rt.ready.Store(true)
		}
	}
	activeMac.Store(rt)
	runErr := serve(work, func(addr, collector string) {
		rt.mu.Lock()
		defer rt.mu.Unlock()
		if work.Err() != nil || activeMac.Load() != rt {
			return
		}
		webReady = addr != ""
		if !webReady {
			rt.publish()
			return
		}
		// A proposal on disk can differ from the running collector.
		// Never use that proposal to decide which station is idle.
		if !filepath.IsAbs(collector) {
			notifyErr = errMacConflict
			stop()
			return
		}
		instance = object{"pid": os.Getpid(), "url": addr, "sha256": b.hash, "collector": collector}
		rt.publish()
	})
	rt.mu.Lock()
	activeMac.CompareAndSwap(rt, nil)
	close(rt.exited)
	rt.mu.Unlock()
	stop()
	rt.jobs.Wait()
	if !committed && next.Hash != "" {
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
		} else if held, err := m.running(); err == nil && !held {
			// The old process can release its lock just before launchd
			// removes the job. Bootstrap must not race that removal.
			loaded, err := m.loaded(ctx)
			if err != nil || !loaded {
				return "", err
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			return "", ErrUnconfirmed
		}
	}
}

func (m *macStation) loaded(ctx context.Context) (bool, error) {
	err := m.launch(ctx, "print", m.domain+"/"+macLabel)
	if ctx.Err() != nil {
		return false, ErrUnconfirmed
	}
	if err == nil {
		return true, nil
	}
	// launchctl print reports a missing job with 113. A timeout, a
	// permission failure or a missing executable cannot confirm removal.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 113 {
		return false, nil
	}
	return false, ErrUnconfirmed
}

func (m *macStation) start(ctx context.Context, hash string) (string, error) {
	if m.checkAgent() != nil {
		return "", errMacConflict
	}
	if status, err := m.live(hash); err != nil || status != nil {
		return get(status, "url"), err
	}
	loaded, err := m.loaded(ctx)
	if err != nil {
		return "", err
	}
	if !loaded {
		// A portable copy may have started since the managed job stopped.
		// Do not register a KeepAlive job competing for the same services.
		if err := m.offline(func() error { return nil }); err != nil {
			return "", err
		}
		if m.launch(ctx, "print", m.domain) != nil {
			if ctx.Err() != nil {
				return "", ErrUnconfirmed
			}
			return "", errMacSession
		}
		if m.launch(ctx, "bootstrap", m.domain, m.plist) != nil {
			if loaded, err := m.loaded(ctx); err != nil {
				return "", err
			} else if !loaded {
				return "", errMacSession
			}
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
	loaded, err := m.loaded(ctx)
	if err != nil {
		return false, err
	}
	if status == nil {
		if self != nil {
			return false, errMacRunning
		}
		if !loaded {
			return false, nil
		}
		// A failed KeepAlive job may be waiting to restart. It has no
		// collector lease to ask for. Only unload it while all
		// ownership locks are free and the installed job still matches.
		err = m.inactive(func() error {
			if err := m.launch(ctx, "bootout", m.domain, m.plist); err != nil {
				return ErrUnconfirmed
			}
			return nil
		})
		if err == nil {
			_, err = m.waitFor(ctx, current.Hash, false)
		}
		return false, err
	}
	if m.checkAgent() != nil || !loaded {
		return false, errMacConflict
	}
	pid, _ := strconv.Atoi(status["pid"].(json.Number).String())
	svc := Service{collector: get(status, "collector")}
	lease, err := svc.acquireLease(ctx, func(check context.Context) bool {
		return nativeAgentIdle(check, filepath.Join(m.base, "agent.sock"), macAgentID(status))
	})
	if err != nil {
		return false, err
	}
	defer lease.Close()
	// The child may have exited while its idle reply was in flight.
	latest, err := m.live(current.Hash)
	if err != nil || latest["pid"] != status["pid"] || latest["agent_pid"] != status["agent_pid"] || latest["collector"] != status["collector"] {
		return false, ErrUnconfirmed
	}
	if self != nil {
		if activeMac.Load() != self || !self.ready.Load() || pid != os.Getpid() {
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
	if err := m.launch(ctx, "bootout", m.domain, m.plist); err != nil {
		if loaded, err := m.loaded(ctx); err != nil || loaded {
			return false, ErrUnconfirmed
		}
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
	station, err := stationowner.AcquireMac(m.base)
	if err != nil {
		return errMacRunning
	}
	defer station.Close()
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
	agent, err := stationowner.AcquireFile(filepath.Join(m.base, "agent.sock.lock"))
	if err != nil {
		return errMacRunning
	}
	defer agent.Close()
	return change()
}

// A macOS LaunchAgent and the local CLI belong to the same account. Hold a
// short exclusive lock across stopping AND swapping, including offline use.
func (m *macStation) cutover(ctx context.Context, state macState, self *macRuntime, beforeStop, change func() error) error {
	gate, err := stationowner.AcquireFile(filepath.Join(m.dir, "cutover.lock"))
	if err != nil {
		return errBusy
	}
	defer gate.Close()
	if beforeStop != nil {
		if err := beforeStop(); err != nil {
			return err
		}
	}
	running, err := m.stopRunning(ctx, state.Current, self)
	if err != nil {
		return err
	}
	err = m.offline(change)
	if err != nil && running && self == nil {
		// Once a local uninstall is committed to disk launchd must not
		// resurrect a job whose login item is about to disappear.
		if disk, e := m.load(); e == nil && disk.Operation != "" {
			return err
		}
		_, restartErr := m.start(ctx, state.Current.Hash)
		return errors.Join(err, restartErr)
	}
	return err
}
