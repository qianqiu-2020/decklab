//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"

	"decklab/mcp-gateway/internal/stationtask"
)

func (s *Station) checkBoardInput(r request, sn string) error {
	v, e := s.selectView("", sn, "")
	if e != nil {
		return e
	}
	if v.a != nil {
		if err := r.checkDesktopInput(v.a); err != nil {
			return err
		}
		if o := v.a.input.owner(); o != nil && !r.owns(o) {
			return problem(423, "board input is owned by another client")
		}
		if v.a.operation.Load() != nil || v.a.transfer.Load() != nil {
			return problem(409, "board has an active console operation")
		}
	}
	return nil
}

// Flash-All is also set for Web collaborators. Only an all-device maintenance
// grant may identify an unbound attachment on behalf of an agent.
func (r request) allDeviceUSBReader() bool {
	return r.allFlash && r.maintainerScope == "all" && r.canFlash()
}

func (r request) unboundUSBRead() bool {
	_, serial := r.data["serial"]
	_, lease := r.data["execution_lease"]
	return r.path == "flash-target" && r.allDeviceUSBReader() && !serial && !lease &&
		(r.data["action"] == nil || r.data["action"] == "eeprom-read")
}

func (s *Station) submittedFlash(r request) (flashRow, error) {
	if r.connection != "" {
		return flashRow{}, problem(403, "USB inspection requires board access")
	}
	id, gen := text(r.data, "target_id"), text(r.data, "target_generation")
	if gen == "" {
		return flashRow{}, problem(400, "USB target generation is required")
	}
	row, e := s.getFlash(r.ctx, id, &gen)
	if e != nil {
		return flashRow{}, e
	}
	serial := serialOf(row)
	if v, ok := r.data["serial"]; ok && v != nil && v != serial {
		return flashRow{}, problem(409, "USB flash target board identity changed")
	}
	if !r.owner && (serial == "" && !r.unboundUSBRead() || !r.allFlash && r.data["serial"] != serial) {
		return flashRow{}, problem(403, "USB target requires a verified board or permission to read its identity")
	}
	return row, nil
}

func (s *Station) handleFlashTarget(r request) (int, object, error) {
	switch text(r.data, "action") {
	case "sequence-list", "sequence-save", "sequence-delete", "sequence-run":
		return s.fastboot(r)
	case "eeprom-read", "eeprom-save":
		return s.startEEPROM(r)
	}
	for key := range r.data {
		switch key {
		case "target_id", "target_generation", "actor", "client_id", "serial", "execution_lease":
		default:
			return 400, nil, problem(400, "invalid USB capability detection request")
		}
	}
	row, e := s.submittedFlash(r)
	if e != nil {
		return 0, nil, e
	}
	if s.config.Flash == nil {
		return 0, nil, problem(503, "bundled flashing executor is unavailable")
	}
	q := stationtask.FlashProbe{Action: "accept", TaskID: randomID(), TargetID: row.ID, Generation: row.Generation, Actor: r.actor, ClientID: r.client, Serial: serialOf(row)}
	q.UnboundRead = q.Serial == "" && r.unboundUSBRead()
	if q.Proof, e = r.proof(); e != nil {
		return 0, nil, e
	}
	j := &job{s: s, r: r, kind: "flash-inspect", settled: make(chan error, 1)}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		if q.Serial != "" {
			if e := s.checkBoardInput(r, q.Serial); e != nil {
				return stationtask.Accepted{}, e
			}
		}
		accept := q
		accept.WorkerCapacity = &cap
		_, e := s.registry.Probe(r.ctx, accept)
		return stationtask.Accepted{TaskID: q.TaskID}, e
	}
	j.run = func(j *job) error { return j.probeUSB(q, row) }
	id, e := j.launch()
	if e != nil {
		if s.registry.Lost() {
			return 503, object{"task_id": q.TaskID}, problem(503, "USB capability probe outcome unknown; read the original task")
		}
		return 0, nil, e
	}
	select {
	case <-r.ctx.Done():
		return 0, object{"task_id": id}, r.ctx.Err()
	case e = <-j.settled:
		if s.registry.Lost() {
			return 503, object{"task_id": id}, problem(503, "USB capability probe outcome unknown; read the original task")
		}
	}
	receipt, readErr := s.readJob(r, id)
	task, _ := receipt["task"].(*stationtask.TaskReceipt)
	if e != nil {
		return 0, probeFailureReference(q, task), e
	}
	if readErr != nil {
		return 0, object{"task_id": id}, readErr
	}
	if task == nil {
		return 503, object{"task_id": id}, problem(503, "missing USB inspection receipt")
	}
	if task.State != "completed" {
		return 409, probeFailureReference(q, task), problem(409, task.Error)
	}
	row, e = s.getFlash(r.ctx, row.ID, &row.Generation)
	if e != nil {
		return 0, nil, e
	}
	if q.Serial != "" && q.Serial != serialOf(row) {
		return 409, nil, problem(409, "USB flash target board identity changed")
	}
	doc, e := usbDoc(row)
	if e != nil {
		return 0, nil, e
	}
	caps, e := s.inspectCapabilities(r, row, doc)
	if e != nil {
		return 0, nil, e
	}
	return 200, object{"ok": true, "target": s.presentFlash(row, doc), "capabilities": caps}, nil
}

// The browser stops inspecting other candidates when an error carries a
// task ID. Only the committed terminal receipt proves the probe released
// its holds. Missing or inconsistent evidence must keep the original ID.
func probeFailureReference(q stationtask.FlashProbe, task *stationtask.TaskReceipt) object {
	ref := object{"task_id": q.TaskID}
	if task == nil || task.ID != q.TaskID || task.Actor != q.Actor || task.Kind != "flash-inspect" ||
		len(task.FlashTargets) != 1 || task.FlashTargets[0].TargetID != q.TargetID || task.FlashTargets[0].Generation != q.Generation {
		return ref
	}
	if pendingRecovery(task) {
		ref["recovery_required"] = true
		return ref
	}
	var result, flash object
	if (task.State == "failed" || task.State == "cancelled") && string(task.Outcome) == `"not-issued"` &&
		json.Unmarshal(task.Result, &result) == nil && result["cleanup_confirmed"] == true &&
		json.Unmarshal(task.Flash, &flash) == nil && flash["phase"] == "inspection-stopped" &&
		flash["cleanup_confirmed"] == true && flash["recovery_required"] == false {
		return nil
	}
	return ref
}

func flashDetail(e error) string {
	if errors.Is(e, context.Canceled) {
		return "task cancelled"
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return "USB capability inspection timed out"
	}
	var failure *stationtask.QueueFailure
	if errors.As(e, &failure) {
		return clipped(failure.Detail, 512)
	}
	if !confirmedCleanup(e) {
		return "flashing process cleanup could not be confirmed"
	}
	return "USB capability inspection failed"
}

func (j *job) probeUSB(q stationtask.FlashProbe, row flashRow) error {
	s := j.s
	q.Action = "issue"
	durable := context.WithoutCancel(j.ctx)
	e := s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
	if e == nil && q.Serial != "" {
		e = s.checkBoardInput(j.r, q.Serial)
	}
	if e == nil {
		_, e = s.registry.Probe(j.ctx, q)
	}
	var facts probeFacts
	if e == nil {
		facts, e = s.inspectUSB(j.ctx, row, probeExpectation{unbound: q.Serial == ""})
	}
	if e == nil {
		e = s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
	}
	if e == nil {
		e = j.ctx.Err()
	}
	if s.registry.Lost() {
		return stationtask.ErrRegistryLost
	}
	q.Action, q.Cleanup, q.Proof = "finish", confirmedCleanup(e), nil
	if e != nil {
		q.Error, q.Cancelled = flashDetail(e), errors.Is(e, context.Canceled)
		if _, err := s.registry.Probe(durable, q); err != nil {
			s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
		if !q.Cleanup {
			return problem(503, q.Error)
		}
		if q.Cancelled {
			return problem(409, "USB capability inspection cancelled")
		}
		return e
	}
	if q.Serial == "" {
		q.VerifiedSerial = facts.strong
	}
	return s.commitProbe(durable, q, facts)
}

// The scan lock serializes local replacement with the registry's existing
// probe-link transaction. Neither a second identity write nor a second port
// interval is required after the transaction succeeds.
func (s *Station) commitProbe(ctx context.Context, q stationtask.FlashProbe, p probeFacts) error {
	sn := q.VerifiedSerial
	var echo view
	if sn != "" {
		s.scan.Lock()
		defer s.scan.Unlock()
		if link := child(p.doc, "uart_link"); link["state"] == "pending-bind" && link["serial"] == sn {
			live := []string{}
			views, _ := s.views()
			for _, v := range views {
				if !v.live() {
					continue
				}
				if v.serial() == sn {
					live = append(live, v.connection())
				}
				if v.b == nil && !v.byPort() && v.connection() == link["connection_id"] && v.a.port.Key == link["by_path"] {
					echo = v
				}
			}
			if echo.a == nil || !s.current(echo) {
				link["state"], link["reason"] = "bind-failed", "串口连接已变化，未自动绑定"
				echo = view{}
			} else {
				q.PortAlias = s.historyAlias(echo.a.port.Key)
				if len(live) <= 16 {
					q.LiveConsoleIDs = &live
				}
			}
		}
	}
	encoded, e := p.encode()
	if e != nil {
		q.Error = flashDetail(e)
		q.VerifiedSerial, q.PortAlias, q.LiveConsoleIDs = "", "", nil
	} else {
		q.Document = encoded
	}
	if _, err := s.registry.Probe(ctx, q); err != nil {
		// Never issue the terminal write again after a lost acknowledgement.
		s.registry.Fence()
		return stationtask.ErrRegistryLost
	}
	if e != nil || sn == "" {
		return e
	}
	row, e := s.getFlash(ctx, q.TargetID, &q.Generation)
	if e != nil || serialOf(row) != sn {
		return e
	}
	doc, e := usbDoc(row)
	if e != nil {
		return e
	}
	link := child(doc, "uart_link")
	return s.loadFlashBoard(ctx, sn, echo, link)
}

func (s *Station) loadFlashBoard(ctx context.Context, sn string, echo view, link object) error {
	q, e := s.registry.Directory(ctx, stationtask.DirectoryRequest{Action: "lookup", Serial: &sn})
	if e != nil {
		return e
	}
	if q.Record == nil || q.Record.Board == nil {
		return problem(409, "verified board disappeared")
	}
	record := q.Record.Board
	s.mu.RLock()
	old := s.boards[sn]
	s.mu.RUnlock()
	b, e := newBoard(*record, "")
	if e != nil {
		return e
	}
	if echo.a != nil && link["state"] == "linked" && link["connection_id"] == echo.connection() && s.current(echo) {
		return s.installBoard(ctx, echo, old, sn, text(b.info, "serial_source"), func() bool { return s.current(echo) }, func() (*stationtask.BoardRecord, error) { return record, nil })
	}
	if old == nil {
		s.mu.Lock()
		s.boards[sn] = b
		s.mu.Unlock()
	}
	return nil
}
