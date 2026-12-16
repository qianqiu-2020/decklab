//go:build decklab_registry_slice

package stationcore

import (
	"bytes"
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Feed the existing serial reader into a small set of one-shot, read-only
// USB link challenges. A read spanning two connection generations cannot
// form a match. No additional serial descriptors or command writes.
type echoWatch struct {
	active  atomic.Bool
	mu      sync.Mutex
	waiting map[*echoProbe]struct{}
}
type echoProbe struct {
	marker []byte
	tails  map[*attachment][]byte
	hits   map[*attachment]bool
	first  chan struct{}
}

func (w *echoWatch) begin(nonce string) *echoProbe {
	p := &echoProbe{marker: []byte("decklab-link-" + nonce), tails: map[*attachment][]byte{}, hits: map[*attachment]bool{}, first: make(chan struct{})}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waiting == nil {
		w.waiting = make(map[*echoProbe]struct{})
	}
	w.waiting[p] = struct{}{}
	w.active.Store(true)
	return p
}
func (w *echoWatch) cancel(p *echoProbe) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.waiting, p)
	w.active.Store(len(w.waiting) != 0)
}
func (w *echoWatch) feed(a *attachment, chunk []byte) {
	if !w.active.Load() {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for p := range w.waiting {
		if p.hits[a] {
			continue
		}
		tail := p.tails[a]
		n := len(p.marker) - 1
		if bytes.Contains(chunk, p.marker) || bytes.Contains(append(tail, chunk[:min(n, len(chunk))]...), p.marker) {
			p.hits[a] = true
			if len(p.hits) == 1 {
				close(p.first)
			}
			delete(p.tails, a)
			continue
		}
		if len(chunk) >= n {
			p.tails[a] = append(tail[:0], chunk[len(chunk)-n:]...)
		} else {
			b := append(tail, chunk...)
			p.tails[a] = b[max(0, len(b)-n):]
		}
	}
}

func (s *Station) finishEcho(ctx context.Context, p *echoProbe, serial string) (object, error) {
	select {
	case <-p.first:
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(1500 * time.Millisecond):
		return nil, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(300 * time.Millisecond):
	}
	s.echo.mu.Lock()
	defer s.echo.mu.Unlock()
	if len(p.hits) != 1 {
		return object{"state": "ambiguous", "consoles": len(p.hits), "seen": epoch()}, nil
	}
	for a := range p.hits {
		s.mu.RLock()
		current := s.ports[a.port.Key] == a && !a.stopping.Load()
		uart := a.serial()
		s.mu.RUnlock()
		if !current {
			return nil, problem(409, "serial attachment changed during USB probe")
		}
		if a.portID != "" {
			return nil, nil // USB may be observed independently, never bind this UART.
		}
		link := object{"connection_id": a.id, "by_path": a.port.Key, "serial": uart, "seen": epoch()}
		switch {
		case serial != "" && uart != "" && serial != uart:
			link["state"], link["usb_serial"] = "mismatch", serial
		case serial != "" && uart == "":
			link["state"], link["serial"] = "pending-bind", serial
		case uart != "":
			link["state"] = "linked"
		default:
			link["state"] = "paired"
		}
		return link, nil
	}
	return nil, nil
}
