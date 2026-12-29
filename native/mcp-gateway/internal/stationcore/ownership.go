//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationaccess"
	"errors"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtitanx"
	"decklab/mcp-gateway/internal/stationuart"
)

type serialInput struct {
	mu                sync.Mutex
	current, previous object
}

func (i *serialInput) owner() object {
	i.mu.Lock()
	defer i.mu.Unlock()
	return maps.Clone(i.current)
}
func (i *serialInput) drop(actor string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if text(i.previous, "actor") == actor {
		i.previous = nil
		delete(i.current, "return_controller")
	}
	if text(i.current, "actor") == actor {
		i.current, i.previous = i.previous, nil
	}
}
func (r request) owns(owner object) bool {
	return owner["actor"] == r.actor && (r.actor != "web" || text(owner, "client_id") == r.client)
}
func (i *serialInput) handoff(r request, connection string, permitted func(string) bool) (object, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	prior := i.current
	if r.path == "input-release" {
		if prior == nil || prior["id"] != r.data["id"] {
			return nil, problem(404, "serial input ownership ended")
		}
		if !r.owns(prior) {
			return nil, problem(403, "only the current input owner can release it")
		}
		if i.previous != nil && !permitted(text(i.previous, "actor")) {
			i.previous = nil
		}
		i.current, i.previous = i.previous, nil
		return maps.Clone(i.current), nil
	}
	takeover, _ := r.data["takeover"].(bool)
	if r.data["takeover"] != nil && r.data["takeover"] != takeover {
		return nil, problem(400, "invalid takeover")
	}
	if r.owns(prior) {
		return maps.Clone(prior), nil
	}
	if expected, ok := r.data["expected_owner"]; ok && expected != text(prior, "id") {
		return nil, problem(409, "serial input ownership changed")
	}
	if prior != nil && !takeover {
		return nil, problem(423, "serial input already owned")
	}
	if takeover {
		if r.owns(i.previous) {
			i.previous = nil
		} else if i.previous == nil && prior != nil && (text(prior, "actor") != "web" || text(prior, "client_id") != "") {
			i.previous = prior
		}
	}
	i.current = object{"id": randomID(), "actor": r.actor, "client_id": r.client, "connection_id": connection, "since": epoch()}
	if i.previous != nil {
		i.current["return_controller"] = object{"actor": i.previous["actor"], "client_id": i.previous["client_id"]}
	}
	return maps.Clone(i.current), nil
}

func (r request) proof() (*stationlease.Proof, error) {
	if r.temporary != nil {
		return r.temporary, nil
	}
	if r.data["execution_lease"] == nil {
		return nil, nil
	}
	p, ok := r.data["execution_lease"].(object)
	generation, e := intField(p, "generation", 0, 1, 1<<63-1)
	channel := text(p, "channel")
	_, scoped := p["channel"]
	if !ok || e != nil || generation < 1 || !scoped && len(p) != 3 || scoped && (len(p) != 4 || !stationlease.ValidChannel(channel)) || text(p, "id") == "" || text(p, "token") == "" {
		return nil, problem(400, "invalid execution lease proof")
	}
	if scoped {
		switch r.path {
		case "input-renew", "input-release":
			if r.data["scope"] != "channel" || r.data["channel"] != channel {
				return nil, problem(423, "channel ownership changed")
			}
		case "task-start":
			if r.data["kind"] != channel+"-command" || r.data["titanx"] != nil || r.data["serial_case"] != nil {
				return nil, problem(423, "channel lease only covers commands on its own transport")
			}
		default:
			return nil, problem(423, "this operation requires board ownership")
		}
	}
	return &stationlease.Proof{ID: text(p, "id"), Token: text(p, "token"), Generation: generation, Channel: channel}, nil
}

// Hold only until durable admission, when the task's own resource takes
// over. A competing release of the same generation must not race a probe.
func (a *attachment) prepareRemote(channel string, generation int64) (func(), error) {
	key := struct {
		channel    string
		generation int64
	}{channel, generation}
	if _, busy := a.preparing.LoadOrStore(key, true); busy {
		return nil, problem(423, "command session is preparing a command")
	}
	return func() { a.preparing.Delete(key) }, nil
}

func (s *Station) owners(ctx context.Context, v view) (stationtask.LeaseReply, error) {
	if v.b == nil {
		return stationtask.LeaseReply{}, nil
	}
	return s.registry.Lease(ctx, stationtask.LeaseRequest{Action: "status", Serial: v.serial(), Actor: "service"})
}

func visibleOwner(status stationtask.LeaseReply, v view, serial bool) any {
	if status.InputOwner != nil {
		return status.InputOwner
	}
	if serial {
		if owners := status.ChannelOwners["serial"]; len(owners) != 0 {
			return owners[0]
		}
		if v.a != nil {
			if owner := v.a.input.owner(); owner != nil {
				return owner
			}
		}
	}
	return nil
}

func (s *Station) ownership(ctx context.Context, v view, serial bool) (any, error) {
	status, e := s.owners(ctx, v)
	return visibleOwner(status, v, serial), e
}

// Direct serial transfers and desktop connections register in memory.
// Call after publishing their in-progress entry, before any device I/O.
// A racing claim must either see that entry or commit before this read.
func (s *Station) checkChannelReservations(ctx context.Context, v view) error {
	if v.b == nil {
		return nil
	}
	if v.a != nil {
		v.a.channelAdmission.Lock()
		defer v.a.channelAdmission.Unlock()
	}
	status, err := s.owners(ctx, v)
	if err != nil {
		return err
	}
	if len(status.ChannelOwners) != 0 {
		return problem(423, "a command channel is reserved or requires recovery")
	}
	return nil
}

func (s *Station) boardLease(r request, v view) (object, error) {
	if v.serial() == "" || r.connection != "" {
		return nil, problem(409, "choose an identified board")
	}
	proof, e := r.proof()
	if e != nil {
		return nil, e
	}
	q := stationtask.LeaseRequest{Actor: r.actor, ClientID: r.client, Serial: v.serial(), Proof: proof, Stopped: r.data["process_stopped_confirmed"] == true, Reason: text(r.data, "reason")}
	if _, hasName := r.data["session_name"]; hasName {
		q.SessionName = text(r.data, "session_name")
		if r.path != "input-claim" || r.data["scope"] != "channel" || !stationlease.ValidSessionName(text(r.data, "channel"), q.SessionName) {
			return nil, problem(400, "session_name requires an ADB or SSH channel claim")
		}
	}
	if r.data["scope"] == "channel" {
		q.Channel = text(r.data, "channel")
		if !stationlease.ValidChannel(q.Channel) || r.data["fleet_claim"] != nil || v.byPort() {
			return nil, problem(400, "choose serial, adb or ssh for a channel lease")
		}
		if r.path != "input-release" {
			if !v.live() || r.data["connection_id"] != v.connection() {
				return nil, problem(409, "current board connection required for a channel lease")
			}
			q.ConnectionID = v.connection()
		}
	}
	// Renewals update only the expiry of the matching proof in the registry.
	// Taking the UART mutex would block an in-flight command or its renewal.
	if v.a != nil && r.path != "input-renew" {
		if !stationlease.SharedChannel(q.Channel) {
			if r.path == "input-claim" {
				leave, err := s.admitAfterMaintenance(r, &v)
				if err != nil {
					return nil, err
				}
				defer leave()
			}
			if !v.a.write.TryLock() {
				return nil, problem(423, "serial input busy")
			}
			defer v.a.write.Unlock()
		}
		if q.Channel != "" && r.path == "input-claim" {
			v.a.channelAdmission.Lock()
			defer v.a.channelAdmission.Unlock()
			if v.a.transfer.Load() != nil || s.desktops.get(v.serial()) != nil {
				return nil, problem(423, "file transfer or desktop session is active")
			}
		}
		if q.Channel == "" && r.path == "input-claim" {
			if !v.a.remoteInput.TryLock() {
				return nil, problem(423, "terminal input busy")
			}
			defer v.a.remoteInput.Unlock()
		}
	}
	if !s.current(v) {
		return nil, problem(409, "board connection changed")
	}
	switch r.path {
	case "input-claim", "input-renew":
		ttl, e := intField(r.data, "ttl", 300, 30, 3600)
		if e != nil {
			return nil, e
		}
		q.TTL = int(ttl)
		q.Action = "renew"
		if r.path == "input-claim" {
			if _, ok := r.data["request_id"]; ok {
				return nil, problem(400, "claim is not replayable")
			}
			if r.data["fleet_claim"] != nil {
				grant, ok := r.data["fleet_claim"].(*stationlease.Allocation)
				if !ok || r.data["serial"] != v.serial() || r.data["connection_id"] != v.connection() {
					return nil, problem(403, "center allocation requires a trusted grant")
				}
				q.FleetClaim = grant
			}
			if e := s.checkClaimBinding(r, v, &q); e != nil {
				return nil, e
			}
			q.Action, q.ConnectionID = "claim", v.connection()
		}
	case "input-release":
		q.Action = "release"
		if proof == nil {
			n, e := intField(r.data, "expected_generation", 0, 1, 1<<63-1)
			if e != nil {
				return nil, e
			}
			var holder string
			if r.principal != nil {
				lease, err := s.registry.Lease(r.ctx, stationtask.LeaseRequest{Action: "status", Serial: v.serial(), Actor: "web", Channel: q.Channel, ExpectedGeneration: n})
				if err != nil {
					return nil, err
				}
				if lease.InputOwner != nil {
					holder = lease.InputOwner.Actor
				}
			}
			if e = s.authorizeRecovery(r, []string{v.serial()}, "", holder); e != nil {
				return nil, e
			}
			q.Actor = "web"
			q.Action, q.ExpectedGeneration = "recover", n
			q.LocalBusy = (q.Channel == "" || q.Channel == "serial") && v.a != nil && v.a.input.owner() != nil
		}
	}
	generation := q.ExpectedGeneration
	if proof != nil {
		generation = proof.Generation
	}
	if v.a != nil && r.path == "input-release" && stationlease.SharedChannel(q.Channel) {
		unlock, err := v.a.prepareRemote(q.Channel, generation)
		if err != nil {
			return nil, err
		}
		defer unlock()
	}
	result, e := s.applyBoardLease(r, v, q)
	if e != nil {
		return nil, e
	}
	if v.a != nil && r.path == "input-release" {
		switch q.Channel {
		case "":
			v.a.commandSSH.Drop("")
		case "ssh":
			v.a.commandSSH.DropLease(generation)
		}
	}
	data := object{"input_owner": result.InputOwner, "execution_scope": "collector", "cross_platform_exclusive": false}
	if q.Channel != "" {
		data["channel"] = q.Channel
	}
	if q.Action == "recover" {
		kind := "board-lease"
		if q.Channel != "" {
			kind = q.Channel + "-lease"
		}
		s.noteRecovery(r, []string{v.serial()}, kind, strconv.FormatInt(q.ExpectedGeneration, 10), data)
	}
	if result.ReleasedLease != nil {
		data["released_lease"] = result.ReleasedLease
	}
	if result.ExecutionLease != nil {
		data["execution_lease"] = result.ExecutionLease
		if q.Action == "claim" && result.VisualDevice != "" {
			station := stationtitanx.Station{Workbench: s.config.workbench}
			if station.PersonalWorker(r.ctx, s.grants, r.actor, v.serial(), result.VisualDevice, result.VisualOrigin) {
				data["titanx_visual_device"] = result.VisualDevice
			}
		}
	}
	return data, nil
}

func (s *Station) serialAllowed(ctx context.Context, r request, v view, checkInput bool) error {
	return s.checkUART(ctx, r, v, checkInput, "")
}
func (s *Station) checkUART(ctx context.Context, r request, v view, checkInput bool, task string) error {
	if s.degrading() {
		return stationtask.ErrRegistryLost
	}
	if !v.live() || !s.current(v) || !(s.config.simulated || stationuart.Attached(s.config.Directory, v.a.port)) {
		return problem(409, "serial connection changed")
	}
	if e := s.grants.CheckActor(ctx, r.actor, r.generation); e != nil {
		return e
	}
	if checkInput {
		if owner := v.a.input.owner(); owner != nil && !r.owns(owner) {
			return problem(423, "serial input already owned")
		}
	}
	proof, e := r.proof()
	if e != nil {
		return e
	}
	q := stationtask.LeaseRequest{Action: "serial-access", TaskID: task, Serial: v.serial(), Actor: "service", ConnectionID: v.connection(), UARTPath: v.a.port.Key}
	if task == "" && v.serial() != "" && r.actor == "web" {
		q.Action, q.Actor, q.ClientID, q.Proof = "serial-write-access", r.actor, r.client, proof
	} else {
		if _, e := s.registry.Lease(ctx, q); e != nil {
			return e
		}
		if v.serial() == "" {
			return nil
		}
		q = stationtask.LeaseRequest{Action: "check", Serial: v.serial(), Actor: r.actor, ClientID: r.client, Proof: proof, ConnectionID: v.connection()}
	}
	if proof == nil || proof.Channel == "serial" {
		q.Channel = "serial"
	}
	_, e = s.registry.Lease(ctx, q)
	return e
}

func (s *Station) control(r request, v view) (object, error) {
	if r.path == "input-renew" || r.path == "input-claim" || r.path == "input-release" {
		_, channel := r.data["channel"]
		_, named := r.data["session_name"]
		if (channel || named) && r.data["scope"] != "channel" {
			return nil, problem(400, "channel and session_name require channel scope")
		}
		if r.path == "input-renew" || r.data["scope"] == "board" || r.data["scope"] == "channel" {
			return s.boardLease(r, v)
		}
	}
	if !v.live() {
		return nil, problem(409, "terminal is offline")
	}
	if sid := text(r.data, "sid"); sid != "" && sid != "serial" {
		return nil, problem(404, "no such terminal")
	}
	a := v.a
	if r.path == "session-resize" {
		// Do not take the writer away from an existing reservation just
		// to discover it. resizeSerial checks again under the writer.
		if err := s.serialAllowed(r.ctx, r, v, true); err != nil {
			return nil, err
		}
		finish := a.consoleTurns.tryMaintenance()
		if finish == nil {
			return nil, problem(423, "serial input busy")
		}
		defer finish()
	}
	if !a.write.TryLock() {
		return nil, problem(423, "serial input busy")
	}
	defer a.write.Unlock()
	if r.path == "input-claim" || r.path == "input-release" {
		if r.path == "input-claim" {
			if e := s.serialAllowed(r.ctx, r, v, false); e != nil {
				return nil, e
			}
		}
		owner, e := a.input.handoff(r, a.id, func(actor string) bool { return s.grants.CheckActor(r.ctx, actor, 0) == nil })
		return object{"input_owner": owner}, e
	}
	if r.path == "session-resize" {
		return s.resizeSerial(r, v)
	}
	data, ok := r.data["data"].(string)
	if r.path == "session-send" {
		data, ok = terminalInput(r.data, 32768)
	}
	if r.path == "probe" {
		data, ok = "\r", true
	}
	if !ok || len(data) > 32768 {
		return nil, problem(400, "invalid serial input")
	}
	ctx, stop := context.WithTimeout(r.ctx, 10*time.Second)
	defer stop()
	guard := func(ctx context.Context) error { return s.serialAllowed(ctx, r, v, true) }
	audit, e := s.prepareInput(ctx, v.serial(), r.actor, "serial")
	if e != nil {
		return object{"code": "input-audit-unavailable"}, problem(503, "input audit unavailable; nothing was sent")
	}
	a.preventProbe()
	var before int64
	n, e := a.device.Write(ctx, []byte(data), stationuart.WriteGuards{BeforeOpen: func(c context.Context) error {
		if err := guard(c); err != nil {
			return err
		}
		return a.inputs.begin(r)
	}, BeforeWrite: func(c context.Context, off int) error {
		if err := guard(c); err != nil {
			return err
		}
		if off == 0 {
			a.dispatch.Lock()
			before = a.bytes.Load()
			a.display.inputPending = true
			a.display.submission.begin(data, r.owner && r.actor == "web" && r.share == "" && r.member == nil)
			a.dispatch.Unlock()
		}
		return nil
	}})
	if errors.Is(e, errInputRepeated) {
		return object{"outcome": "unknown"}, e
	}
	if n > 0 {
		a.lastTerminalInput = time.Now()
	}
	if e != nil || n != len(data) {
		a.dispatch.Lock()
		a.display.submission = serialSubmission{}
		a.dispatch.Unlock()
	}
	if e != nil {
		var rejected *stationtask.QueueFailure
		if n == 0 && (errors.As(e, &rejected) || errors.Is(e, stationaccess.ErrDenied) || errors.Is(e, stationtask.ErrRegistryLost)) {
			// Pending identification receipts are owner-only. The lease
			// check already matched the exact attachment, without another
			// potentially slow registry read under the terminal write lock.
			if r.owner && r.actor == "web" && r.principal == nil && r.connection == "" && v.serial() == "" {
				if id := stationtask.BlockingTask(e); id != "" {
					return object{"blocking_task_id": id}, e
				}
			}
			return nil, e
		}
		return object{"written": n, "outcome": "unknown"}, problem(502, "serial input unconfirmed; inspect the original terminal")
	}
	if r.path == "probe" && n == 1 {
		a.probes.Add(1)
		defer a.serialNote("手动探测:已发送回车")
	}
	changed := false
	if n > 0 && audit != nil {
		tail := a.stream.read(s.ctx, 0, "tail", 2048, 0)
		changed, e = audit(a.commands.lines(r.actor, r.client, string(tail.Data), data))
		if e != nil {
			return object{"written": n, "code": "input-audit-unconfirmed", "outcome": "unknown"}, problem(503, "input audit unconfirmed; inspect the original terminal")
		}
	}
	// On an unidentified port there is no command history. Only count a
	// complete line in this write, never the probe key or a partial keystroke.
	wholeLine := audit == nil && (strings.HasSuffix(data, "\n") || strings.HasSuffix(data, "\r")) && strings.TrimSpace(data) != ""
	if n > 0 && n == len(data) && (changed || wholeLine) {
		a.uart.action.Store(&uartAction{kind: "command", at: epoch(), rx: before})
	}
	return object{"written": n, "dev": a.port.Device, "error": "", "commands_changed": changed}, nil
}
