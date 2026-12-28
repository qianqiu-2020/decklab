package stationupdate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationrelease"
	"decklab/mcp-gateway/internal/stationsettings"
	"golang.org/x/sys/unix"
)

func privileged() bool  { return os.Geteuid() == 0 }
func quietInput() error { return errUnavailable }
func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}

func (s *Service) available() bool {
	if s.MacSubmit != nil {
		// The Web child has no activeMac. An inherited control connection
		// alone says nothing about Agent readiness during a restart.
		home, err := os.UserHomeDir()
		if err != nil || s.macParent == nil {
			return false
		}
		m := macPaths(home, s.Base)
		if m.root != s.Root {
			return false
		}
		state, err := m.load()
		if err != nil || state.Current.Version != s.Version || state.Pending.Hash != "" || state.Starting {
			return false
		}
		live, err := m.live(state.Current.Hash)
		return err == nil && live["agent_pid"] != nil && live["pid"] == json.Number(strconv.Itoa(s.macParent()))
	}
	rt := activeMac.Load()
	return rt != nil && rt.ready.Load() && rt.root == s.Root && rt.base == s.Base && rt.ctx.Err() == nil
}

func (m *macStation) operationPath() string { return filepath.Join(m.dir, "operation.lock") }

func (m *macStation) lock() (*stationowner.Lock, error) {
	l, err := stationowner.AcquireFile(m.operationPath())
	if errors.Is(err, stationowner.ErrBusy) {
		return nil, errBusy
	}
	return l, err
}

// A CLI can exit while its station keeps running. A pending swap, in
// contrast, legitimately outlives the updater. Check the journal and the
// ready instance under the operation lock; never edit status during a read.
func (s *Service) macInterrupted(receipt object) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	m := macPaths(home, s.Base)
	if m.root != s.Root || s.Base != filepath.Join(home, "Library", "Application Support", "DeckLab") ||
		!regular(m.operationPath()) {
		return false
	}
	release, err := readMacLock(m.operationPath())
	if err != nil {
		return false
	}
	defer release()
	state, err := m.load()
	if err != nil || state.Current.Version != s.Version || state.Pending.Hash != "" || state.Starting {
		return false
	}
	if live, err := m.live(state.Current.Hash); err != nil || live == nil {
		return false
	}
	latest := readObject(s.statusPath, 4096)
	return latest["state"] == receipt["state"] && latest["version"] == receipt["version"] &&
		latest["updated"] == receipt["updated"] && latest["component"] == nil
}

func (s *Service) submit(ctx context.Context, req request) error {
	if req.kind != "" || ctx.Err() != nil {
		return errUnavailable
	}
	if s.MacSubmit != nil {
		return s.MacSubmit(ctx, req.version, req.prepare)
	}
	rt := activeMac.Load()
	if rt == nil {
		return errUnavailable
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if ctx.Err() != nil || rt != activeMac.Load() || !s.available() {
		return errUnavailable
	}
	lock, err := rt.lock()
	if err != nil {
		return err
	}
	state, err := rt.load()
	if err != nil || state.Pending.Hash != "" || s.Version != state.Current.Version {
		lock.Close()
		return errMacPending
	}
	if err := s.record(req, req.initial(), nil); err != nil {
		lock.Close()
		return err
	}
	// Accepted requests outlive the browser connection. The process cannot
	// exit between retiring the old listeners and committing the swap.
	rt.jobs.Add(1)
	go func() {
		defer rt.jobs.Done()
		defer lock.Close()
		_, _ = rt.online(rt.ctx, s, state, req, rt)
	}()
	return nil
}

func (m *macStation) online(ctx context.Context, svc *Service, state macState, req request, self *macRuntime) (addr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	defer func() {
		if err != nil && !errors.Is(err, ErrUnconfirmed) {
			err = errors.Join(err, svc.record(req, "failed", err))
		}
	}()
	p, err := svc.resolveInstall(ctx, req)
	if err != nil {
		return "", err
	}
	return m.download(ctx, svc, state, req, p, self)
}

func (m *macStation) download(ctx context.Context, svc *Service, state macState, req request, p packages, self *macRuntime) (addr string, err error) {
	if req.kind != "" || p.main.Name != filename("darwin", "", req.version) || p.source.Internal() != svc.InternalEdition() {
		return "", errVersion
	}
	dir, err := m.beginDownload(req.version)
	if err != nil {
		return "", err
	}
	defer m.discardDownload()
	file, err := svc.downloadPackage(ctx, dir, p, p.main, true)
	if err != nil {
		return "", err
	}
	err = m.stage(ctx, file, p.main.SHA256, false, func(next macBundle) (bool, error) {
		if next.version != req.version || !stationrelease.Newer(next.version, state.Current.Version) {
			return false, errVersion
		}
		if req.prepare {
			old, err := m.inspect(state.Current)
			if err != nil || old.channel != next.channel {
				return false, errVersion
			}
			if err = m.planMenu(ctx, &state, next); err != nil {
				return false, err
			}
			if err = svc.savePrepared(dir, []artifact{p.main}); err != nil {
				return false, err
			}
			return false, svc.record(req, "prepared", nil)
		}
		keep, url, err := m.apply(ctx, state, next, self, false)
		addr = url
		return keep, err
	})
	return addr, err
}

func (m *macStation) fresh(state macState, next macBundle) error {
	// Check the preview's settings under both station locks, before
	// registering a login item that could otherwise fail on every start.
	addr, err := stationsettings.MacInstallAddress(m.base)
	if err != nil {
		return fmt.Errorf("未安装后台工位。%w。要沿用原数据，请在原解压目录按原命令前台启动", err)
	}
	// Avoid a KeepAlive crash loop on a port already in use. Only the
	// worker's later readiness signal counts as a successful startup.
	listener, err := m.listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("未安装后台工位。HTTP 地址 %s 不可用，请检查端口占用后重试。%w", addr, err)
	}
	if err = listener.Close(); err != nil {
		return err
	}
	retry := state.Operation == "install"
	var atRoot, agent bool
	if retry {
		atRoot, agent, err = m.localFiles(state)
		if err != nil {
			return err
		}
	} else {
		state.Operation = "install"
		state.Pending = next.ref()
		state.Current = state.Pending
		state.Current.Slot = filepath.Base(m.root)
		if err = m.save(state); err != nil {
			return err
		}
	}
	if !atRoot {
		if err = unix.RenamexNp(filepath.Join(m.apps, state.Pending.Slot), m.root, unix.RENAME_EXCL); err != nil {
			if !retry {
				err = errors.Join(err, os.Remove(m.statePath()))
			}
			return err
		}
	}
	if !agent {
		if err = m.publishAgent(); err != nil {
			return err
		}
	}
	return m.save(macState{Current: state.Current})
}

// apply is used by the extracted installer, the local CLI and the Web
// updater. The exclusive collector lease is deliberately taken after staging.
func (m *macStation) apply(ctx context.Context, state macState, next macBundle, self *macRuntime, localInstall bool) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if state.Operation != "install" && (state.Pending.Hash != "" || !macSlot.MatchString(next.ref().Slot)) {
		return false, "", errMacPending
	}
	if m.launch(ctx, "print", m.domain) != nil {
		return false, "", errMacSession
	}
	keep := false
	var err error
	if state.Operation == "install" {
		if self != nil || next.hash != state.Current.Hash || next.version != state.Current.Version {
			return false, "", errMacConflict
		}
		// The login item could already be registered after a reboot. Verify
		// its tree before unloading an inactive KeepAlive job.
		if _, _, e := m.localFiles(state); e != nil {
			return false, "", e
		}
		err = m.cutover(ctx, state, nil, nil, func() error { return m.fresh(state, next) })
	} else if state.Current.Hash == "" {
		loaded, checkErr := m.loaded(ctx)
		if checkErr != nil {
			return false, "", checkErr
		}
		if self != nil || loaded {
			return false, "", errMacConflict
		}
		err = m.offline(func() error { return m.fresh(state, next) })
	} else {
		current, e := m.inspect(state.Current)
		if e != nil || m.checkAgent() != nil {
			return false, "", errMacConflict
		}
		if current.hash == next.hash {
			addr, e := m.start(ctx, current.hash)
			return false, addr, e
		}
		if current.channel != next.channel {
			// Only a user running the new local installer may opt into the
			// shared release directory. Neither CLI/Web download nor --archive
			// is such consent, even when the updater runs outside the service.
			migrate := localInstall && stationrelease.MacUpdateParent(current.dir, next.dir)
			rollback := next.ref() == state.Previous && stationrelease.MacUpdateParent(next.dir, current.dir)
			if self != nil || !migrate && !rollback {
				return false, "", errVersion
			}
		}
		if stationrelease.Newer(current.version, next.version) && next.ref() != state.Previous {
			reason := fmt.Sprintf("所选安装包 %s 早于当前版本 %s，无法直接降级。", next.version, current.version)
			if state.Previous.Hash == "" {
				return false, "", errors.New(reason + "没有可回退的上一个安装包")
			}
			return false, "", errors.New(reason + "如需恢复上一个安装包，请在 ~/Applications/DeckLab Station 双击 Rollback-DeckLab.command")
		}
		if e = m.planMenu(ctx, &state, next); e != nil {
			return false, "", e
		}
		svc := New(m.root, m.base, current.version)
		req := request{version: next.version}
		// Publish "installing" only once the exclusive gate is ours.
		// Otherwise a rejected update could interrupt an active Web turn.
		err = m.cutover(ctx, state, self, func() error {
			return svc.record(req, "installing", nil)
		}, func() error {
			var e error
			keep, e = m.swap(state, next)
			return e
		})
		// A failed preflight, including an unconfirmed stop, never
		// performed the swap. Don't leave the Agent blocked by a stale
		// "installing" receipt after the supervisor restores the worker.
		if err != nil {
			err = errors.Join(err, svc.record(req, "failed", err))
		}
	}
	if err != nil || self != nil {
		// launchd restarts the managed process after its jobs drain.
		return keep, "", err
	}
	addr, err := m.start(ctx, next.hash)
	if keep && state.PendingMenu != "" && next.ref() == state.Previous && (err == nil || errors.Is(err, errMacRollback)) {
		err = m.confirmMenuRollback(state, err)
	}
	if keep && errors.Is(err, errMacSession) {
		// launchd refused the replacement before it even started. A
		// service that cannot start cannot recover the journal itself.
		// Never roll back a timed-out start or an already active copy.
		state.Pending = next.ref()
		recovery := m.inactive(func() error {
			disk, e := m.load()
			loaded, checkErr := m.loaded(ctx)
			if e != nil || disk != state || checkErr != nil || loaded || ctx.Err() != nil {
				return ErrUnconfirmed
			}
			return m.restore(disk)
		})
		err = errors.Join(err, recovery)
		if errors.Is(recovery, errMacRollback) {
			svc := New(m.root, m.base, state.Current.Version)
			err = errors.Join(err, svc.record(request{version: next.version}, "failed", err))
		}
	}
	return keep, addr, err
}
