//go:build decklab_registry_slice

package stationcore

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationtask"
)

// Never wait for SQLite on the reader. Keep transitions in memory even if
// the archive and registry share a full disk. A retry is idempotent because
// the terminal journal deduplicates each original event.
type captureJournal struct {
	mu    sync.Mutex
	queue []stationtask.CaptureRecord
	wake  chan struct{}
	done  <-chan struct{}
}

type captureHistory struct {
	mu      sync.Mutex
	journal *captureJournal
	serial  string
	events  []stationtask.CaptureDetail
	failed  bool
}

func (s *Station) startCapture(a *attachment) {
	a.readerLost = s.readerLost
	a.roundTrip.due = time.Now().Add(time.Hour)
	a.captures = &captureHistory{journal: &s.journal}
	a.captures.bind(a.board)
	a.health.Store(time.Now().UnixNano())
	a.captureEvent("serial-capture-started")
}

func (h *captureHistory) bind(b *board) {
	if h == nil || b == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	b.captures.Store(h)
	if h.serial == b.record.Serial {
		return
	}
	h.serial = b.record.Serial
	for _, e := range h.events {
		h.journal.enqueue(h.serial, e)
	}
}

func (j *captureJournal) enqueue(serial string, event stationtask.CaptureDetail) {
	if serial == "" {
		return
	}
	j.mu.Lock()
	if len(j.queue) == 512 {
		j.queue = j.queue[1:]
	}
	j.queue = append(j.queue, stationtask.CaptureRecord{Serial: serial, Event: event})
	j.mu.Unlock()
	select {
	case j.wake <- struct{}{}:
	default:
	}
}

func (s *Station) flushCapture() error {
	j := &s.journal
	j.mu.Lock()
	rows := j.queue
	j.queue = nil
	j.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	_, err := s.registry.Terminal(context.Background(), stationtask.TerminalRequest{Action: "capture-log", Capture: rows})
	if err != nil {
		j.mu.Lock()
		rows = append(rows, j.queue...)
		j.queue = rows[max(0, len(rows)-512):]
		j.mu.Unlock()
	}
	return err
}

func (s *Station) runCaptureJournal() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.journal.wake:
			for s.flushCapture() != nil {
				select {
				case <-s.ctx.Done():
					return
				case <-time.After(15 * time.Second):
				}
			}
		}
	}
}

func (a *attachment) captureEvent(event string) {
	h := a.captures
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := stationtask.CaptureDetail{Event: event, ConnectionID: a.id, Received: a.bytes.Load(), At: epoch()}
	if event == "serial-capture-started" && a.brief.elapsedMS != 0 {
		entry.ReconnectMS = a.brief.elapsedMS
		entry.DisconnectedAt = a.brief.disconnectedAt
	}
	if len(h.events) == 16 {
		h.events = h.events[1:]
	}
	h.events = append(h.events, entry)
	h.journal.enqueue(h.serial, entry)
}

func (a *attachment) observeArchive() {
	// Serialized by dispatch, or by the final reader flush after writers exit.
	if h := a.captures; h != nil {
		failed := a.log.snapshot().Error != ""
		if failed != h.failed {
			h.failed = failed
			if failed {
				a.captureEvent("serial-archive-write-failed")
			} else {
				a.captureEvent("serial-archive-write-resumed")
			}
		}
	}
}
func (a *attachment) stopCapture() {
	a.log.close()
	a.observeArchive()
	if h := a.captures; h != nil {
		select {
		case <-h.journal.done:
			a.captureEvent("serial-collector-stopped")
		default:
			a.captureEvent("serial-reader-disconnected")
		}
	}
}

func (v view) captureEvents() []stationtask.CaptureDetail {
	var h *captureHistory
	if v.a != nil {
		h = v.a.captures
	} else if v.b != nil {
		h = v.b.captures.Load()
	}
	if h == nil {
		return []stationtask.CaptureDetail{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]stationtask.CaptureDetail{}, h.events...)
}

func (s *Station) captureTimeline(r request, v view) (object, error) {
	events := v.captureEvents()
	if r.connection != "" {
		events = slices.DeleteFunc(events, func(e stationtask.CaptureDetail) bool { return e.ConnectionID != r.connection })
	} else if v.b != nil {
		saved, e := s.registry.Terminal(r.ctx, stationtask.TerminalRequest{Action: "capture", Serial: v.serial()})
		if e != nil {
			return nil, e
		}
		if saved.Capture != nil {
			for _, raw := range *saved.Capture {
				var event stationtask.CaptureDetail
				if json.Unmarshal(raw, &event) == nil && event.ConnectionID != "" && event.At > 0 {
					events = append(events, event)
				}
			}
		}
	}
	slices.SortFunc(events, func(a, b stationtask.CaptureDetail) int {
		return cmp.Or(cmp.Compare(b.At, a.At), cmp.Compare(a.ConnectionID, b.ConnectionID), cmp.Compare(a.Event, b.Event))
	})
	events = slices.CompactFunc(events, func(a, b stationtask.CaptureDetail) bool {
		return a.At == b.At && a.Event == b.Event && a.ConnectionID == b.ConnectionID
	})
	return object{"capture_events": events[:min(len(events), 24)]}, nil
}

// The caller holds write. Display collector notices without counting them as
// received UART data or admitting them as proof of a new shell prompt.
func (a *attachment) serialNote(message string) {
	a.dispatch.Lock()
	defer a.dispatch.Unlock()
	if a.stopping.Load() || a.private != nil {
		return
	}
	data := []byte("\r\n*** " + message + " ***\r\n")
	a.screen.Feed(data, a.stream.cursor()+int64(len(data)), false)
	a.stream.append(data)
	a.log.append(data)
	a.observeArchive()
}
