//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"io"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

// The original reader performs both close and reopen. No second capture
// goroutine can run while an exclusive command owns this attachment.
type boardPause struct {
	mu      sync.Mutex
	pulse   chan struct{}
	request *serialHandoff
}
type serialHandoff struct {
	directory string
	verify    func() bool
	released  chan struct{}
	resume    chan bool
	done      chan error
}

func (r *serialHandoff) attached(p stationuart.Port) bool {
	return (r.verify == nil || r.verify()) && stationuart.Attached(r.directory, p)
}

func (p *boardPause) interrupt() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pulse != nil {
		close(p.pulse)
		p.pulse = nil
	}
}
func (a *attachment) capturePaused() bool {
	if a == nil {
		return false
	}
	p := &a.pause
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.request != nil
}

func (a *attachment) readManaged(buf []byte) (int, bool, error) {
	p := &a.pause
	for {
		p.mu.Lock()
		if a.stopping.Load() {
			p.mu.Unlock()
			return 0, false, io.EOF
		}
		if req := p.request; req != nil {
			a.captureEvent("serial-capture-paused")
			a.device.Close()
			a.device = nil
			close(req.released)
			p.mu.Unlock()
			permit := <-req.resume
			var err error
			if permit && !a.stopping.Load() && req.attached(a.port) {
				a.device, err = stationuart.OpenLine(a.port, a.settings.request())
				if err == nil && !req.attached(a.port) {
					a.device.Close()
					a.device = nil
				}
			}
			if a.device == nil {
				a.halt()
				err = problem(409, "serial capture could not be resumed on the original attachment")
			}
			p.mu.Lock()
			p.request = nil
			p.mu.Unlock()
			if err == nil {
				a.captureEvent("serial-capture-started")
			}
			req.done <- err
			if err != nil {
				return 0, false, err
			}
			continue
		}
		if p.pulse == nil {
			p.pulse = make(chan struct{})
		}
		pulse := p.pulse
		p.mu.Unlock()
		n, healthy, err := a.device.Read(buf, pulse)
		if n == 0 && err == io.EOF && !a.stopping.Load() {
			select {
			case <-pulse:
				continue
			default:
			}
		}
		return n, healthy, err
	}
}

// The caller holds a.write until the matching reader acknowledges resume.
func (a *attachment) pauseForHelper(ctx context.Context, directory string) (func(bool) error, error) {
	return a.pauseChecked(ctx, directory, nil)
}

// On a platform which recycles device numbers, verify the USB registration
// on the reader itself, before and after open, including cancellation.
func (a *attachment) pauseChecked(ctx context.Context, directory string, verify func() bool) (func(bool) error, error) {
	p := &a.pause
	req := &serialHandoff{directory, verify, make(chan struct{}), make(chan bool, 1), make(chan error, 1)}
	p.mu.Lock()
	if p.request != nil || a.stopping.Load() {
		p.mu.Unlock()
		return nil, staleWiring()
	}
	p.request = req
	p.mu.Unlock()
	p.interrupt()
	finish := func(permit bool) error { req.resume <- permit; return <-req.done }
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	select {
	case <-req.released:
		return finish, nil
	case <-ctx.Done():
	case <-timeout.C:
	case <-a.stop:
	}
	p.mu.Lock()
	select {
	case <-req.released:
		p.mu.Unlock()
		_ = finish(true)
	default:
		p.request = nil
		p.mu.Unlock()
	}
	return nil, problem(409, "collector serial release was not confirmed")
}
