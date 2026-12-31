//go:build decklab_registry_slice

package stationcore

import (
	"errors"
	"time"

	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
)

// Track only direct claims made against this live attachment. Keep neither
// the proof nor a reference to the device after disconnect.
type leaseDeadline struct {
	owner                stationtask.LeaseOwner
	connection, keyboard string
}

func (s *Station) trackLease(v view, q stationtask.LeaseRequest, result stationtask.LeaseReply) {
	if result.ReleasedLease != nil {
		s.leaseDeadlines.Delete(result.ReleasedLease.ID)
		return
	}
	o := result.InputOwner
	if o == nil || v.a == nil || q.FleetClaim != nil || q.ManagementID != "" {
		return
	}
	switch q.Action {
	case "claim":
		d := &leaseDeadline{owner: *o, connection: v.connection()}
		if o.Channel == "" {
			d.keyboard = text(v.a.input.owner(), "id")
		}
		s.leaseDeadlines.Store(o.ID, d)
	case "renew":
		// A renewal may shorten the timeout. Keep the earliest wake-up;
		// out-of-order replies cannot postpone a more recent deadline.
		s.updateLease(o.ID, func(d *leaseDeadline) bool {
			if o.Expires >= d.owner.Expires {
				return false
			}
			d.owner.Expires = o.Expires
			return true
		})
	}
}

func (s *Station) updateLease(id string, change func(*leaseDeadline) bool) {
	for {
		prev, ok := s.leaseDeadlines.Load(id)
		if !ok {
			return
		}
		next := *prev.(*leaseDeadline)
		if !change(&next) || s.leaseDeadlines.CompareAndSwap(id, prev, &next) {
			return
		}
	}
}

// A caller may claim the keyboard before or after reserving the board.
// Track only its first keyboard, never a replacement or a takeover.
func (s *Station) trackLeaseKeyboard(r request, keyboard object) {
	proof, err := r.proof()
	if err != nil || proof == nil || proof.Channel != "" || r.data["takeover"] == true || keyboard["return_controller"] != nil || !r.owns(keyboard) {
		return
	}
	s.updateLease(proof.ID, func(d *leaseDeadline) bool {
		if d.keyboard != "" || d.owner.Generation != proof.Generation || d.connection != keyboard["connection_id"] ||
			!(request{actor: d.owner.Actor, client: d.owner.ClientID}).owns(keyboard) {
			return false
		}
		d.keyboard = text(keyboard, "id")
		return d.keyboard != ""
	})
}

func (s *Station) expireLeases() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-tick.C:
			s.expireDueLeases(epoch())
		}
	}
}

func (s *Station) expireDueLeases(now float64) {
	if s.degrading() {
		return
	}
	s.leaseDeadlines.Range(func(key, value any) bool {
		d := value.(*leaseDeadline)
		if d.owner.Expires <= now && s.tryExpireLease(d) {
			s.leaseDeadlines.CompareAndDelete(key, d)
		}
		return s.ctx.Err() == nil
	})
}

// A busy path is retried after its writer leaves. A retired attachment or
// superseded generation must never be followed to a replacement device.
func (s *Station) tryExpireLease(d *leaseDeadline) bool {
	o := d.owner
	v, err := s.selectView("", o.Serial, d.connection)
	if err != nil || !v.live() {
		return true
	}
	a := v.a
	if stationlease.SharedChannel(o.Channel) {
		unlock, e := a.prepareRemote(o.Channel, o.Generation)
		if e != nil {
			return false
		}
		defer unlock()
	} else {
		if !a.write.TryLock() {
			return false
		}
		defer a.write.Unlock()
		if o.Channel == "" {
			if !a.remoteInput.TryLock() {
				return false
			}
			defer a.remoteInput.Unlock()
		}
		if a.transfer.Load() != nil {
			return false
		}
		// Desktop and PTY dispatches hold remoteInput for the duration of
		// actual I/O. An open window must not pin an expired reservation.
	}
	if s.degrading() {
		return false
	}
	if !s.current(v) {
		return true
	}
	expiry, err := s.registry.ExpireIdleLease(s.ctx, o, d.connection)
	if err != nil {
		var conflict *stationtask.QueueFailure
		return errors.As(err, &conflict) && conflict.Status == 409
	}
	if expiry.Next > 0 {
		next := *d
		next.owner.Expires = expiry.Next
		s.leaseDeadlines.CompareAndSwap(o.ID, d, &next)
		return false
	}
	if expiry.Released {
		switch o.Channel {
		case "":
			// A new keyboard or a takeover with a pending return belongs
			// to its own handoff. Neither extends the board reservation.
			a.input.mu.Lock()
			if a.input.previous == nil && d.ownsKeyboard(a.input.current) {
				a.input.current = nil
			}
			a.input.mu.Unlock()
			// Stop only this lease's controller. The normal stream/worker
			// teardown releases held keys before retiring its input owner.
			if c := a.desktopInput.Load(); c != nil && c.leaseID == o.ID && c.generation == o.Generation {
				c.session.cancel()
			}
			a.commandSSH.Drop("")
		case "ssh":
			a.commandSSH.DropLease(o.Generation)
		}
	}
	return true
}

func (d *leaseDeadline) ownsKeyboard(k object) bool {
	return d.keyboard != "" && k["id"] == d.keyboard && k["connection_id"] == d.connection &&
		(request{actor: d.owner.Actor, client: d.owner.ClientID}).owns(k)
}
