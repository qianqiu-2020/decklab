//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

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
	port   stationuart.Port
	board  *board
	until  time.Time
	banner *banner
	screen json.RawMessage
	grid   json.RawMessage
}

func (r readerRetry) matches(p stationuart.Port, now time.Time) bool {
	return r.board != nil && r.port == p && now.Before(r.until)
}

// Called under scan after the reader and its last writer have released the line.
func (s *Station) rememberReader(a *attachment, observed stationuart.Port) {
	if a.readFailedAt.IsZero() || a.port != observed || a.board == nil ||
		text(a.board.info, "identity_status") != "confirmed" || a.lastIdentity.Load() != nil ||
		time.Now().Before(a.armedUntil) || s.boards[a.serial()] != a.board || s.degrading() {
		return
	}
	if s.retries == nil {
		s.retries = make(map[string]readerRetry)
	}
	s.retries[a.port.Key] = readerRetry{
		port: a.port, board: a.board, until: a.readFailedAt.Add(adoptionSeconds * time.Second),
		banner: a.banners.last.Load(), screen: a.snapshot, grid: a.snapshotGeometry(),
	}
}

// Only an observed connection can select a board profile before opening.
// Last-path history and stale handoff records remain display hints.
func (s *Station) readerBoard(ctx context.Context, p stationuart.Port) (*board, *priorConnection, func() bool, error) {
	if p.Identity == [3]uint64{} || runtime.GOOS == "windows" && transientCOM.MatchString(p.Key) || s.degrading() {
		return nil, nil, nil, nil
	}
	v, ok := s.prior.match(p, epoch(), uptime())
	eligible := func() bool { return s.prior.eligible(epoch(), uptime()) }
	if r, retry := s.retries[p.Key]; retry {
		eligible = func() bool { return r.matches(p, time.Now()) }
		v.Serial, v.Banner, v.Screen, v.Geometry = r.board.record.Serial, r.banner, r.screen, r.grid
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
	if row.Record == nil || row.Record.Board == nil || row.Record.DetectedAt != nil {
		return nil, nil, nil, nil
	}
	valid := func() bool {
		return ctx.Err() == nil && !s.degrading() && stationuart.Attached(s.config.Directory, p) && eligible()
	}
	return b, &v, valid, nil
}

func (s *Station) openReader(ctx context.Context, a *attachment, pending bool) (*stationuart.Line, *priorConnection, error) {
	p := a.port
	if !pending {
		b, screen, valid, err := s.readerBoard(ctx, p)
		if err != nil {
			return nil, nil, err
		}
		if b != nil && valid() {
			line, err := s.openProfile(a, b.record.Serial)
			if err != nil {
				return nil, nil, err
			}
			// Registry checks for conflicts and calls valid again before commit.
			err = s.registry.Attach(ctx, b.record.Serial, a.id, valid)
			if err == nil {
				a.board = b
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

func (s *Station) openProfile(a *attachment, serial string) (*stationuart.Line, error) {
	a.settings = s.localProfile(serial, a.port.Key).line
	line, err := stationuart.OpenLine(a.port, a.settings.request())
	if err != nil {
		a.conflict.Store(stationuart.OpenConflict(err))
		s.noteOpenFailure(a)
		return nil, err
	}
	if !stationuart.Attached(s.config.Directory, a.port) {
		line.Close()
		delete(s.retries, a.port.Key)
		return nil, errors.New("serial endpoint replaced")
	}
	return line, nil
}
