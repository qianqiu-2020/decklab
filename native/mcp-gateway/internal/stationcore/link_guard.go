//go:build decklab_registry_slice

package stationcore

import (
	"context"

	"decklab/mcp-gateway/internal/stationtask"
)

// The registry checks reservations, tasks and both ends of file copies.
// Bridge the gap between checking live input and committing the link lease.
// Keep observers, unrelated transports and other attachments independent.
func (s *Station) guardLinkAcquisition(ctx context.Context, lease stationtask.LinkLease) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if lease.Serial == "" {
		return func() {}, nil
	}
	var unlock []func()
	release := func() {
		for i := len(unlock) - 1; i >= 0; i-- {
			unlock[i]()
		}
	}
	found := false
	views, _ := s.views()
	for _, v := range views {
		if v.a == nil || v.controlKey() != lease.Serial || lease.ConnectionID != "" && v.connection() != lease.ConnectionID {
			continue
		}
		found = true
		if err := v.a.guardLinkInput(lease, &unlock); err != nil {
			release()
			return nil, err
		}
	}
	if !found && lease.ConnectionID != "" || stationtask.IsPortControlKey(lease.Serial) && lease.ConnectionID == "" {
		release()
		return nil, problem(409, "channel connection changed")
	}
	return release, nil
}

func (a *attachment) guardLinkInput(lease stationtask.LinkLease, unlock *[]func()) error {
	if lease.Blocks("serial") {
		// Direct file transfers keep the UART writer for their full lifetime.
		if !a.write.TryLock() {
			return problem(423, "serial input busy")
		}
		*unlock = append(*unlock, a.write.Unlock)
		if a.input.owner() != nil {
			return problem(423, "serial input already owned")
		}
	}
	if lease.Blocks("desktop") {
		if !a.desktopClaim.TryLock() {
			return problem(423, "desktop input busy")
		}
		*unlock = append(*unlock, a.desktopClaim.Unlock)
		if a.desktopInput.Load() != nil {
			return problem(423, "desktop input already owned")
		}
	}
	adb, ssh := lease.Blocks("adb"), lease.Blocks("ssh")
	if !adb && !ssh {
		return nil
	}
	// A connect job is durable until its new PTY joins the set. Prevent
	// that handover racing admission while checking its input controller.
	set := &a.shells
	for _, path := range []string{"adb", "ssh"} {
		if !lease.Blocks(path) {
			continue
		}
		use := set.transport(path)
		if !use.TryLock() {
			return problem(423, path+" transport busy")
		}
		*unlock = append(*unlock, use.Unlock)
	}
	for _, h := range set.all() {
		if !lease.Blocks(h.kind) {
			continue
		}
		if !h.control.TryLock() {
			return problem(423, h.kind+" input busy")
		}
		*unlock = append(*unlock, h.control.Unlock)
		if h.controller != nil {
			return problem(423, h.kind+" input already owned")
		}
	}
	return nil
}

// A desktop tunnel or an SSH host-key probe may need a second transport
// outside its primary task reservation. Pin that transport for just the
// time it is in use. This cannot authorize a command or a board takeover.
func (s *Station) borrowTransport(ctx context.Context, v view, path string) (func(), error) {
	if !v.live() || v.controlKey() == "" || (path != "adb" && path != "ssh") {
		return nil, problem(409, "channel connection changed")
	}
	use := v.a.shells.transport(path)
	use.RLock()
	if err := s.registry.CheckLinkConflicts(ctx, v.controlKey(), path); err != nil {
		use.RUnlock()
		return nil, err
	}
	return use.RUnlock, nil
}
