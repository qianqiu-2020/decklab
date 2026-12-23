//go:build decklab_registry_slice

package stationcore

import "decklab/mcp-gateway/internal/stationtask"

// Match the controller's identity, not the USB location it last occupied.
// A replacement at a saved location cannot silently turn a wired slot into
// an empty one. A controller that moved retains its own bindings.
func (w *wiring) serialSlotOwner(key, identity string, slot int) (string, error) {
	owner := ""
	for name := range child(w.hardware, "boards") {
		b := serialBinding(w.hardware, name)
		n, ok := boundedInt(b["slot"], 0, 3)
		if !ok || n != slot {
			continue
		}
		if b["controller_identity"] != identity {
			if b["controller_key"] == key {
				return "", staleWiring()
			}
			continue
		}
		if owner != "" {
			return "", staleWiring()
		}
		owner = name
	}
	return owner, nil
}

// A physical button press does not require a console or a flash executor.
// Reuse the regular hardware job, including board/port holds when assigned.
// Never fall back to another controller or take a pending UART as identity.
func (s *Station) startSerialSlotControl(r request, p *slotPlan, w *wiring, owner, digest string) (object, error) {
	h := &p.route
	h.action = text(r.data, "command")
	v := view{a: p.port}
	if _, ok := r.data["port_connections"]; ok && !stationtask.IsPortControlKey(owner) {
		return nil, staleWiring()
	}
	switch {
	case owner == "":
		p.admission.ControlOnly = true
	case stationtask.IsPortControlKey(owner):
		v = w.ports[owner]
		pins := child(r.data, "port_connections")
		if !v.byPort() || !v.live() || len(pins) != 1 || pins[owner] != v.connection() {
			return nil, staleWiring()
		}
	default:
		board, err := s.selectView("", owner, "")
		if err != nil {
			return nil, err
		}
		v = board
	}
	if err := p.check(s, r); err != nil {
		return nil, err
	}
	if err := r.checkControlInput(v); err != nil {
		return nil, err
	}
	j := &job{r: r, s: s, kind: "hardware-" + h.action, boardControl: h, target: v}
	j.run = func(j *job) error {
		return j.runCheckedHardware(func() error { return p.check(s, j.r) })
	}
	a := &j.admission
	a.Serial, a.ConnectionID, a.Port, a.Offline = v.serial(), v.connection(), v.portTarget(), !v.live()
	a.Actor, a.ClientID, a.RequestID, a.Kind, a.InputDigest = r.actor, r.client, text(r.data, "request_id"), j.kind, digest
	if p.admission.ControlOnly {
		a.SlotControl = &p.admission
	}
	id, err := j.launch()
	if err != nil {
		return s.slotConflict(r, stationtask.BlockingTask(err), err)
	}
	return s.readJob(r, id)
}
