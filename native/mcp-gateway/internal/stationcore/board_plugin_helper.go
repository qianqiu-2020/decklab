//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"time"

	"decklab/mcp-gateway/internal/stationdriver"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
)

func (h *hardwareRoute) retainHelper(key string) error {
	j := h.managed.job
	if key != "" {
		j.s.management.blocked.Store(key, true)
	}
	if e := j.change("retain", nil, ""); e != nil {
		j.s.registry.Fence()
		return e
	}
	return problem(423, "controller process cleanup unverified; inspect original task")
}
func (h *hardwareRoute) commandHelper(ctx context.Context, s *Station, issue, check checkControl) (err error) {
	m := h.managed
	j, c := m.job, m.config
	v := j.target
	device, path := "", ""
	if v.live() {
		device, path = v.a.port.Device, v.a.port.Key
	}
	args, e := c.Expand(h.serial, device, path)
	if e != nil {
		return problem(409, e.Error())
	}
	clean := true
	// An exclusive helper releases the reader. macOS may then assign the
	// same device node (including inode and rdev) to another USB instance.
	// Private PTYs have no IORegistry entry.
	checkInstance := c.Exclusive && v.a != nil && (v.a.callout != "" || stationuart.MacCallout(device))
	if c.Exclusive {
		if !v.live() {
			return problem(409, "exclusive serial requires an active collector")
		}
		a := v.a
		if !a.write.TryLock() {
			return problem(423, "serial input busy")
		}
		defer a.write.Unlock()
		if a.operation.Load() != nil || a.transfer.Load() != nil {
			return problem(423, "serial operation in progress")
		}
		a.dispatch.Lock()
		busy := a.private != nil
		a.dispatch.Unlock()
		if busy {
			return problem(423, "serial capture in use")
		}
		if e := check(); e != nil {
			return e
		}
		var reopen func() bool
		if checkInstance {
			if !s.currentCallout(ctx, a) {
				return staleWiring()
			}
			// A cancelled job still needs to restore the original reader.
			reopen = func() bool { return s.currentCallout(s.ctx, a) }
		}
		done := a.begin(ctx, j.stop, j.kind, j.r.actor, c.Timeout)
		defer done()
		finish, e := a.pauseChecked(ctx, s.config.Directory, reopen)
		if e != nil {
			return e
		}
		defer func() {
			if e := finish(clean); err == nil {
				err = e
			}
		}()
	}
	if checkInstance && !s.currentCallout(ctx, v.a) {
		return staleWiring()
	}
	verify := func() error {
		if ctx.Err() != nil {
			return problem(504, "hardware helper timed out")
		}
		if v.a != nil && !stationuart.Attached(s.config.Directory, v.a.port) {
			return staleWiring()
		}
		return check()
	}
	if e = verify(); e != nil {
		return e
	}
	cmd := exec.Command(args[0], args[1:]...)
	if e = stationowner.InheritTask(j.ctx, cmd); e != nil {
		return problem(503, "cannot secure the board helper")
	}
	if e = issue(); e != nil {
		return e
	}
	// Recording the issue may block. Revalidate once at launch, not on
	// each 50 ms watchdog tick.
	if checkInstance {
		if !s.currentCallout(ctx, v.a) {
			return staleWiring()
		}
		if e = verify(); e != nil {
			return e
		}
	}
	kill, e := stationflash.StartBoardHelper(cmd)
	if e != nil {
		return problem(502, "cannot start hardware helper")
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	defer func() {
		clean = kill()
		if !clean {
			key := ""
			if c.Exclusive {
				key = device
			}
			err = h.retainHelper(key)
		}
	}()
	watch := time.NewTicker(50 * time.Millisecond)
	defer watch.Stop()
	for {
		select {
		case <-ctx.Done():
			return problem(504, "hardware helper stopped or timed out")
		case <-watch.C:
			if e = verify(); e != nil {
				return e
			}
		case e = <-waited:
			if e != nil {
				return problem(502, "hardware helper failed")
			}
			return verify()
		}
	}
}

func (h *hardwareRoute) externalHelper(ctx context.Context, s *Station, key string, issue, check checkControl, result object) (err error) {
	c, j := h.managed.config, h.managed.job
	argv := c.Driver.Argv
	cmd := exec.Command(argv[0], argv[1:]...)
	failure := problem(502, "installed board driver unavailable or invalid")
	stdin, in, e := os.Pipe()
	if e != nil {
		return failure
	}
	defer stdin.Close()
	defer in.Close()
	out, stdout, e := os.Pipe()
	if e != nil {
		return failure
	}
	defer out.Close()
	defer stdout.Close()
	cmd.Stdin, cmd.Stdout = stdin, stdout
	if e = check(); e != nil {
		return e
	}
	if e = stationowner.InheritTask(j.ctx, cmd); e != nil {
		return problem(503, "cannot secure the board helper")
	}
	stop, e := stationflash.StartBoardHelper(cmd)
	if e != nil {
		return failure
	}
	stdin.Close()
	stdout.Close()
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	// A blocked pipe is interruptible even when the driver never replies.
	cancelPipe := context.AfterFunc(ctx, func() { in.Close(); out.Close() })
	defer func() {
		cancelPipe()
		in.Close()
		out.Close()
		clean := stop()
		select {
		case <-waited:
		case <-time.After(time.Second):
			clean = false
		}
		if !clean {
			err = h.retainHelper(key)
		}
	}()
	b := stationdriver.Binding{Driver: c.Driver.ID, Actions: c.Driver.Actions, Serial: h.serial, Controller: c.Controller, Port: c.Port, Slot: c.Slot, Action: h.action}
	receipt, e := b.Exchange(in, out, issue, func(done, total int) error {
		if e := check(); e != nil {
			return e
		}
		return j.progress(object{"phase": "sending-board-control", "done": done, "total": total, "stages": j.stages})
	})
	if e != nil {
		var denied *stationtask.QueueFailure
		if errors.As(e, &denied) {
			return denied
		}
		return failure
	}
	if receipt != "" {
		h.managed.receipt["driver_receipt_id"] = receipt
		result["driver_receipt_id"] = receipt
	}
	return nil
}
