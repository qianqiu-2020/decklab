//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationlog"
	"decklab/mcp-gateway/internal/stationpath"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationuart"
	"encoding/json"
	"errors"
)

type identityFailure struct{ serial, reason string }

type observations struct {
	conflicts map[string]float64
	records   map[string]*board
}

func (s *Station) observations(ctx context.Context, ev stationuart.IdentityEvidence) (observations, error) {
	o := observations{map[string]float64{}, map[string]*board{}}
	for _, id := range []string{ev.Reported, ev.SoC, ev.Marker, ev.EEPROM} {
		if _, ok := o.conflicts[id]; ok || !stationuart.UsableSerial(id) {
			continue
		}
		res, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &id})
		if e != nil {
			return o, e
		}
		o.conflicts[id] = 0
		if res.Record.DetectedAt != nil {
			o.conflicts[id] = *res.Record.DetectedAt
		}
		if record := res.Record.Board; record != nil {
			var adb string
			if old := s.boards[id]; old != nil {
				adb = old.rememberedADB()
			}
			b, e := newBoard(*record, adb)
			if e != nil {
				return o, e
			}
			o.records[id] = b
		}
	}
	return o, nil
}
func (o observations) pick(ev stationuart.IdentityEvidence, resolved string) stationuart.BoardIdentity {
	conflict := func(id string) bool { return id != resolved && o.conflicts[id] > 0 }
	ev.ReportedConflict = conflict(ev.Reported)
	ev.EEPROMConflict = conflict(ev.EEPROM)
	ev.SoCConflict = conflict(ev.SoC)
	ev.SoCKnown = o.records[ev.SoC] != nil
	if marker := o.records[ev.Marker]; marker != nil && text(marker.info, "serial_source") == "boot-marker" {
		ev.MarkerKnown = true
		for _, v := range []string{ev.Reported, ev.SoC} {
			if v != ev.Marker && !conflict(v) && o.records[v] != nil {
				return stationuart.BoardIdentity{Failure: "copied-marker"}
			}
		}
	}
	id := stationuart.SelectIdentity(ev)
	if prev := o.records[id.Serial]; prev != nil && text(prev.info, "identity_status") == "confirmed" {
		switch id.Source {
		case "device-tree", "soc-sysfs", "boot-marker":
			id.Source, id.Status = text(prev.info, "serial_source"), "confirmed"
		}
	}
	return id
}
func (j *job) otherOnline(id string, includeCandidate bool) bool {
	for _, other := range j.s.ports {
		if other == j.target.a || other.stopping.Load() {
			continue
		}
		if other.serial() == id {
			return true
		}
		if includeCandidate && other.board == nil {
			if failure := other.lastIdentity.Load(); failure != nil && failure.serial == id {
				return true
			}
		}
	}
	return false
}
func (j *job) offer(o observations, ev stationuart.IdentityEvidence) error {
	id := ev.EEPROM
	if id == "" {
		id = ev.Reported
	}
	old := o.records[id]
	refusal := problem(409, "board identity cannot be verified")
	if j.automatic || old == nil || j.admission.Association != nil || j.target.b != nil || o.conflicts[id] == 0 || j.otherOnline(id, true) || o.pick(ev, id).Serial != id || j.admission.Identify.BootMarker != "" {
		return refusal
	}
	record := old.record
	offer := object{"nonce": randomID() + randomID(), "serial": id, "label": old.name(), "hostname": text(old.info, "hostname"), "last_seen": record.LastSeen, "last_dev": record.LastDev, "last_path": record.LastPath, "detected_at": o.conflicts[id], "expires_at": epoch() + 600, "connection_id": j.target.connection()}
	if e := j.change("association-offer", offer, ""); e != nil {
		return e
	}
	return refusal
}
func (j *job) blocked(e error) (string, error) {
	var q *stationtask.QueueFailure
	if e == nil || !errors.As(e, &q) || q.Status != 423 || j.admission.Identify == nil || j.admission.Identify.BootMarker != "" {
		return "board identity could not be confirmed", e
	}
	detail := object{}
	reason := stationtask.IdentityInputHeld
	if id := stationtask.BlockingTask(e); id != "" {
		detail["blocking_task_id"] = id
		reason = stationtask.IdentityTaskHeld
	} else if q.Detail == "execution lease requires recovery" {
		detail["lease_block"] = "lease-recovery"
		reason = stationtask.IdentityLeaseRecovery
	} else {
		detail["lease_block"] = "input-owned"
	}
	if !j.automatic {
		if err := j.change("identity-blocked", detail, ""); err != nil {
			return reason, err
		}
	}
	return reason, e
}

// Bind under the same writer order as hotplug. The console command has already
// released its write lock, so an endpoint retired during probing can drain.
func (j *job) bind(info object, ev stationuart.IdentityEvidence) error {
	var pairing object
	if e := j.bindIdentity(info, ev, &pairing); e != nil {
		return e
	}
	if pairing != nil && !j.automatic {
		// The identity transaction has committed. Release the attachment and
		// inventory locks before starting the independent settings transaction.
		receipt := j.s.savePairing(j.r, pairing, text(info, "serial"), j.id)
		if e := j.change("slot-binding", object{"slot_binding": receipt}, ""); e != nil && j.s.registry.Lost() {
			return e
		}
	}
	return nil
}

func (j *job) bindIdentity(info object, ev stationuart.IdentityEvidence, pairing *object) (err error) {
	s, v := j.s, j.target
	a := v.a
	s.scan.Lock()
	defer s.scan.Unlock()
	valid := func() bool {
		return j.ctx.Err() == nil && !s.degrading() && s.current(v) && (s.config.simulated || stationuart.Attached(s.config.Directory, a.port))
	}
	if !valid() {
		return problem(409, "serial attachment changed")
	}
	if !a.write.TryLock() {
		return problem(423, "terminal active")
	}
	defer a.write.Unlock()
	o, e := s.observations(j.ctx, ev)
	if e != nil {
		return e
	}
	var resolved string
	if req := j.admission.Association; req != nil {
		resolved = req.Serial
	}
	id := o.pick(ev, resolved)
	reported := ev.Reported
	if ev.EEPROM != "" {
		reported = ev.EEPROM
	}
	reason := "board identity could not be confirmed"
	defer func() {
		if err != nil {
			a.lastIdentity.Store(&identityFailure{reported, reason})
		}
	}()
	if id.Failure != "" || id.Serial == "" {
		return j.offer(o, ev)
	}
	serial := id.Serial
	if v.serial() != "" && serial != v.serial() {
		if j.admission.Identify.BootMarker == "" {
			if e = j.change("mismatch", nil, ""); e != nil {
				return e
			}
		}
		return problem(409, "identity mismatch")
	}
	if j.otherOnline(serial, false) {
		if _, e = s.registry.Bind(j.ctx, stationtask.IdentityRequest{Action: "mark-conflict", Serial: serial}, valid); e != nil {
			return e
		}
		return problem(409, "another live console reported this identity")
	}
	if o.conflicts[serial] != 0 && serial != resolved {
		return j.offer(o, ev)
	}
	old := o.records[serial]
	if ev.EEPROM != "" && old == nil {
		for _, alias := range []string{ev.Reported, ev.Marker, ev.SoC} {
			b := o.records[alias]
			if b == nil || text(b.info, "identity_status") != "provisional" {
				continue
			}
			// Only a fresh automatic probe can promote a boot marker on its
			// original port. Manual tasks cannot merge existing archives.
			if !j.automatic || resolved != "" || id.Source != "eeprom-onie" || alias != ev.Marker ||
				text(b.info, "serial_source") != "boot-marker" || b.record.LastPath != a.port.Key ||
				o.conflicts[alias] != 0 || j.otherOnline(alias, true) || j.otherOnline(serial, true) {
				return problem(409, "archive promotion requires identity verification")
			}
			old = b
		}
	}
	info["reported_serial"], info["serial"], info["serial_source"], info["identity_status"] = ev.Reported, serial, id.Source, id.Status
	raw, e := json.Marshal(info)
	if e != nil {
		return e
	}
	q := stationtask.IdentityRequest{Action: "bind-uart-identify", Serial: serial, Path: a.port.Key, Device: a.port.Device, ConnectionID: &a.id, IdentifyTaskID: j.id, Info: raw, PortAlias: s.historyAlias(a.port.Key)}
	if j.automatic {
		q.Action = "bind"
		if old != nil && old.record.Serial != serial {
			q.Action, q.OldSerial = "promote", old.record.Serial
		}
	}
	if resolved != "" {
		if resolved != serial || o.conflicts[serial] == 0 || j.otherOnline(serial, true) {
			return problem(409, "stale identity confirmation")
		}
		q.ConflictResolution = &stationtask.ConflictResolution{Serial: serial, Actor: j.r.actor, DetectedAt: o.conflicts[serial], Reason: j.admission.Association.Reason}
	}
	reason, err = j.blocked(s.installBoard(j.ctx, v, old, q.Serial, id.Source, valid, func() (*stationtask.BoardRecord, error) {
		reply, e := s.registry.Bind(j.ctx, q, valid)
		if e == nil && reply.Pairing != nil {
			p := reply.Pairing
			entities := object{}
			if p.Entities != nil {
				entities["reset"] = p.Entities.Reset
				entities["enter-download"] = p.Entities.EnterDownload
			}
			*pairing = object{"slot_digest": p.SlotDigest, "origin": p.Origin, "key": p.SlotKey, "name": p.Name, "area": p.Area, "entities": entities}
		}
		return reply.Board, e
	}))
	return err
}

type boardPublisher func(*stationtask.BoardRecord) error

// Only slot control commits a completed task in the board binding itself.
func (s *Station) installBoard(ctx context.Context, v view, old *board, serial, source string, valid func() bool, commit func() (*stationtask.BoardRecord, error)) error {
	return s.publishBinding(ctx, v, old, serial, source, valid, func(publish boardPublisher) error {
		record, err := commit()
		if err != nil {
			return err
		}
		return publish(record)
	})
}

func (s *Station) publishBinding(ctx context.Context, v view, old *board, serial, source string, valid func() bool, commit func(boardPublisher) error) error {
	if v.byPort() {
		return portModeIdentityError()
	}
	a := v.a
	path, e := stationpath.ArchiveComponent(serial, source)
	if e != nil {
		return e
	}
	log := &a.log
	log.mu.Lock()
	defer log.mu.Unlock()
	log.flush(nil, true)
	if log.file != nil {
		e = log.file.Close()
		log.file = nil
		if e != nil {
			return e
		}
	}
	move, e := stationlog.Prepare(s.logs, path)
	if e != nil {
		return e
	}
	outcome := stationlog.RolledBack
	defer func() {
		if move.Finish(outcome) != nil {
			log.problem = "log relocation requires review"
		}
	}()
	var adb string
	if old != nil {
		adb = old.rememberedADB()
		if e = move.Stage(ctx, old.archive, ""); e != nil {
			return e
		}
	}
	if e = move.Stage(ctx, log.directory, "serial-"+a.id+"-"); e != nil {
		return e
	}
	// The scan lock keeps the port settings stable until publication. Read
	// them before BindAndPublish takes the registry token.
	p, e := s.probeProfile(ctx, a.port.Key, s.localProfile(serial, a.port.Key))
	if e != nil {
		p.probe, p.command, p.automatic = "manual", "", false
	}
	if !valid() {
		return problem(409, "serial attachment changed")
	}
	e = commit(func(record *stationtask.BoardRecord) error {
		outcome = stationlog.Uncertain
		if record == nil || record.Serial != serial {
			s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
		b, e := newBoard(*record, adb)
		if e != nil || b.archive != path {
			s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
		s.mu.Lock()
		if old != nil && old.record.Serial != serial {
			delete(s.boards, old.record.Serial)
		}
		s.boards[serial] = b
		a.board = b
		a.captures.bind(b)
		b.offline.Store(nil)
		a.probeEdited.Store(true)
		a.lastIdentity.Store(nil)
		a.metadata.Store(nil)
		a.profile.Store(&p)
		log.directory = path
		log.name = ""
		s.mu.Unlock()
		outcome = stationlog.Committed
		return nil
	})
	if errors.Is(e, stationtask.ErrRegistryLost) {
		outcome = stationlog.Uncertain
	}
	if a.watch != nil && outcome != stationlog.RolledBack {
		a.watch.bound.Store(e == nil && outcome == stationlog.Committed && text(a.board.info, "identity_status") == "confirmed")
	}
	return e
}
