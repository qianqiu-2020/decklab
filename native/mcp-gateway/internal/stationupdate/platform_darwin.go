package stationupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationrelease"
	"golang.org/x/sys/unix"
)

func privileged() bool  { return os.Geteuid() == 0 }
func quietInput() error { return errUnavailable }
func (s *Service) installWindows(context.Context, request, packages, func() error, bool) error {
	return errUnavailable
}

func (s *Service) available() bool {
	rt := activeMac.Load()
	return rt != nil && rt.root == s.Root && rt.base == s.Base && rt.ctx.Err() == nil
}

func (m *macStation) lock() (*stationowner.Lock, error) {
	l, err := stationowner.AcquireFile(filepath.Join(m.dir, "operation.lock"))
	if errors.Is(err, stationowner.ErrBusy) {
		return nil, errBusy
	}
	return l, err
}

func (s *Service) submit(ctx context.Context, req request) error {
	rt := activeMac.Load()
	if rt == nil || req.kind != "" {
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
	dir, err := os.MkdirTemp(m.dir, "download-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file, err := svc.downloadPackage(ctx, dir, p, p.main, true)
	if err != nil {
		return "", err
	}
	err = m.stage(ctx, file, p.main.SHA256, func(next macBundle) (bool, error) {
		if next.version != req.version || !stationrelease.Newer(next.version, state.Current.Version) {
			return false, errVersion
		}
		if req.prepare {
			old, err := m.inspect(state.Current)
			if err != nil || old.channel != next.channel {
				return false, errVersion
			}
			if err = svc.savePrepared(dir, []artifact{p.main}); err != nil {
				return false, err
			}
			return false, svc.record(req, "prepared", nil)
		}
		keep, url, err := m.apply(ctx, state, next, self)
		addr = url
		return keep, err
	})
	return addr, err
}

func (m *macStation) fresh(next macBundle) error {
	if err := unix.RenamexNp(next.dir, m.root, unix.RENAME_EXCL); err != nil {
		return err
	}
	current := next.ref()
	current.Slot = filepath.Base(m.root)
	if err := m.save(macState{Current: current}); err != nil {
		return errors.Join(err, unix.RenamexNp(m.root, next.dir, unix.RENAME_EXCL))
	}
	file, err := os.OpenFile(m.plist, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = file.Write(m.agent())
		err = errors.Join(err, file.Close())
		if err != nil {
			_ = os.Remove(m.plist)
		}
	}
	if err != nil {
		return errors.Join(err, os.Remove(m.statePath()), unix.RenamexNp(m.root, next.dir, unix.RENAME_EXCL))
	}
	return nil
}

// apply is used by the extracted installer, the local CLI and the Web
// updater. The exclusive collector lease is deliberately taken after staging.
func (m *macStation) apply(ctx context.Context, state macState, next macBundle, self *macRuntime) (bool, string, error) {
	if err := ctx.Err(); err != nil {
		return false, "", err
	}
	if state.Pending.Hash != "" || !macSlot.MatchString(next.ref().Slot) {
		return false, "", errMacPending
	}
	if m.launch(ctx, "print", m.domain) != nil {
		return false, "", errMacSession
	}
	keep := false
	var err error
	if state.Current.Hash == "" {
		if self != nil || m.loaded(ctx) {
			return false, "", errMacConflict
		}
		err = m.offline(func() error { return m.fresh(next) })
	} else {
		current, e := m.inspect(state.Current)
		if e != nil || m.checkAgent() != nil {
			return false, "", errMacConflict
		}
		if current.hash == next.hash {
			addr, e := m.start(ctx, current.hash)
			return false, addr, e
		}
		if current.channel != next.channel || (stationrelease.Newer(current.version, next.version) && next.ref() != state.Previous) {
			return false, "", errVersion
		}
		svc := New(m.root, m.base, current.version)
		req := request{version: next.version}
		if err = svc.record(req, "installing", nil); err != nil {
			return false, "", err
		}
		err = m.cutover(ctx, state, self, func() error {
			var e error
			keep, e = m.swap(state, next)
			return e
		})
		if err != nil && !errors.Is(err, ErrUnconfirmed) {
			err = errors.Join(err, svc.record(req, "failed", err))
		}
	}
	if err != nil || self != nil {
		// launchd restarts the managed process after its jobs drain.
		return keep, "", err
	}
	addr, err := m.start(ctx, next.hash)
	if keep && errors.Is(err, errMacSession) {
		// launchd refused the replacement before it even started. A
		// service that cannot start cannot recover the journal itself.
		// Never roll back a timed-out start or an already active copy.
		state.Pending = next.ref()
		recovery := m.inactive(func() error {
			disk, e := m.load()
			if e != nil || disk != state || m.loaded(ctx) || ctx.Err() != nil {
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
