//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/stationtransfer"
)

type filePlan struct {
	cleanupUnknown      bool
	inputAbsent         bool
	singleInput         bool
	source, destination fileEndpoint
	owner               stationartifact.Owner
	artifact            string
	overwrite           bool
}

var errTransferCleanupUnknown = errors.New("暂存文件清理未确认")

// Use the validated endpoint selections of active jobs. A board copy may
// use a different transport on each end. Never copy paths or artifact IDs.
func (p *jobPool) transferActivity() map[string]object {
	if !p.mu.TryLock() {
		return nil
	}
	defer p.mu.Unlock()
	out := map[string]object{}
	for _, j := range p.active {
		if j.transfer == nil {
			continue
		}
		for i, target := range j.transfer.Targets {
			key := "channel"
			if j.kind == "file-copy" {
				if i == 0 {
					key = "source_channel"
				} else {
					key = "destination_channel"
				}
			}
			channel := text(j.r.data, key)
			if channel == "" {
				channel = "serial"
			}
			out[target.ConnectionID] = object{"channel": channel, "actor": j.transfer.Actor, "client_id": j.transfer.ClientID}
		}
	}
	return out
}

func (s *Station) submitTransfer(r request) (object, error) {
	m := r.data
	kind := text(m, "kind")
	// A copy receipt has two targets. The source serial in the request
	// selects the first endpoint, not a single-board visibility filter.
	read := func(id string) (object, error) {
		lookup := r
		if kind == "file-copy" {
			lookup.data = maps.Clone(r.data)
			delete(lookup.data, "serial")
		}
		return s.readJob(lookup, id)
	}
	q := &stationtask.TransferAdmission{Kind: kind, Actor: r.actor, ClientID: r.client}
	if _, has := m["request_id"]; has {
		id := text(m, "request_id")
		if !requestPattern.MatchString(id) {
			return nil, problem(400, "invalid request ID")
		}
		digest, e := s.registry.Digest(r.ctx, r.operationInput())
		if e != nil {
			return nil, e
		}
		prior, e := s.registry.MatchTransfer(r.ctx, stationtask.Prior{RequestID: id, Actor: r.actor, InputDigest: digest})
		if e != nil {
			return nil, e
		}
		if prior != nil {
			return read(*prior)
		}
		q.RequestID, q.InputDigest = &id, &digest
	}
	v, e := r.target(s)
	if e != nil {
		return nil, e
	}
	if !v.live() || v.connection() != text(m, "connection_id") {
		return nil, problem(409, "device connection changed")
	}
	q.Proof, e = r.proof()
	if e != nil {
		return nil, e
	}
	serial := v.serial()
	p := &filePlan{artifact: text(m, "artifact_id"), owner: stationartifact.Owner{Actor: r.actor, Serial: &serial}, overwrite: m["overwrite"] == true}
	endpoint := func(dest *fileEndpoint, v view, channel, path string) error {
		chanName := text(m, channel)
		if _, ok := m[channel]; !ok {
			chanName = "serial"
		}
		if chanName != "serial" && chanName != "adb" && chanName != "ssh" {
			return problem(400, "不支持的文件传输通路")
		}
		if chanName != "serial" && v.serial() == "" {
			return problem(409, "通过 ADB 或 SSH 传输文件须先核实板卡序列号")
		}
		if !stationtransfer.ValidPath(text(m, path)) {
			return problem(400, "invalid board path")
		}
		if !s.current(v) || !v.live() {
			return problem(409, "device connection changed")
		}
		if chanName == "serial" {
			if v.a.transfer.Load() != nil {
				return problem(423, "file transfer in progress")
			}
			if own := v.a.input.owner(); own != nil && !r.owns(own) {
				return problem(423, "serial input already owned")
			}
		}
		*dest = fileEndpoint{v: v, channel: chanName, path: text(m, path)}
		q.Targets = append(q.Targets, stationtask.TransferTarget{Serial: v.serial(), ConnectionID: v.connection()})
		return nil
	}
	if kind == "file-copy" {
		if r.connection != "" {
			return nil, problem(403, "board access required for copy")
		}
		other, e := s.selectView(text(m, "to_key"), text(m, "to_serial"), text(m, "to_connection_id"))
		if e != nil || !other.live() || v.a == other.a || other.connection() != text(m, "to_connection_id") || other.serial() != m["to_serial"] {
			return nil, problem(409, "destination device connection changed or invalid")
		}
		if e = endpoint(&p.source, v, "source_channel", "path"); e != nil {
			return nil, e
		}
		if e = endpoint(&p.destination, other, "destination_channel", "to_path"); e != nil {
			return nil, e
		}
	} else {
		board := &p.source
		if kind == "file-upload" {
			board = &p.destination
			a, e := s.artifacts.Get(r.ctx, p.artifact, p.owner)
			if e != nil {
				return nil, e
			}
			if a.Direction != "upload" || a.State != "ready" {
				return nil, problem(409, "upload artifact is not ready")
			}
		}
		if e = endpoint(board, v, "channel", "path"); e != nil {
			return nil, e
		}
	}
	j := &job{s: s, r: r, target: v, kind: kind, transfer: q, run: p.run}
	j.admission.Proof = q.Proof
	id, e := j.launch()
	if e != nil {
		return nil, e
	}
	return read(id)
}

// The progress document is shared by browser history, API and MCP. It tracks
// bytes attempted separately from bytes accepted and finally verified.
type fileReceipt struct {
	data, channels, source, destination object
	stages                              []object
	phase, side, op                     string
	total                               int64
	last                                time.Time
	update                              func(object) error
}

func newFileReceipt(direction string, src, dst, channels object, update func(object) error) *fileReceipt {
	for _, m := range []object{src, dst} {
		m["state"], m["bytes"], m["verified_bytes"] = "waiting", int64(0), int64(0)
	}
	dst["attempted_bytes"] = int64(0)
	return &fileReceipt{source: src, destination: dst, channels: channels, phase: "checking", data: object{"direction": direction, "source": src, "destination": dst, "total_bytes": nil}, update: update}
}
func (x *fileReceipt) step(side, op string) { x.side, x.op = side, op }
func (x *fileReceipt) size(v int64)         { x.total, x.data["total_bytes"] = v, v }
func (x *fileReceipt) start(side string) error {
	m := x.data[side].(object)
	m["state"], m["started_at"] = "running", epoch()
	x.step(side, "preparing")
	return x.report("")
}
func (x *fileReceipt) complete(side string) {
	m := x.data[side].(object)
	m["state"], m["verified_bytes"], m["finished_at"] = "complete", m["bytes"], epoch()
}
func (x *fileReceipt) report(phase string) error {
	if phase != "" {
		x.phase = phase
	}
	if len(x.stages) == 0 || x.stages[len(x.stages)-1]["phase"] != x.phase {
		x.stages = append(x.stages, object{"phase": x.phase, "at": epoch()})
		x.data["stages"] = x.stages
	}
	x.last = time.Now()
	doc := maps.Clone(x.channels)
	doc["done"], doc["total"], doc["phase"], doc["transfer"] = x.destination["bytes"], x.total, x.phase, x.data
	return x.update(doc)
}
func (x *fileReceipt) failure(cancelled bool) {
	if x.side == "" {
		return
	}
	x.data["failed_side"], x.data["failed_operation"] = x.side, x.op
	for _, side := range []string{"source", "destination"} {
		m := x.data[side].(object)
		if m["state"] == "running" {
			state := "stopped"
			if x.side == side {
				state = "failed"
				if cancelled {
					state = "cancelled"
				}
			}
			m["state"], m["finished_at"] = state, epoch()
		}
	}
	_ = x.report("")
}

func (j *job) transferEvent(event string, doc object) error {
	ctx := j.ctx
	var q stationtask.TransferTransition
	q.TaskID, q.Event = j.id, event
	if event == "issue" {
		q.Proof = j.admission.Proof
	} else {
		raw, e := json.Marshal(doc)
		if e != nil {
			return e
		}
		if event == "update" {
			q.Progress = raw
		} else {
			q.Result = raw
		}
		ctx = context.WithoutCancel(ctx)
	}
	ok, e := j.s.registry.ChangeTransfer(ctx, q)
	if e != nil {
		return e
	}
	if !ok {
		return problem(409, "file transfer task changed")
	}
	return nil
}
func (p *filePlan) run(j *job) (err error) {
	if e := j.transferEvent("issue", nil); e != nil {
		return e
	}
	result, e := p.execute(j, strings.TrimPrefix(j.kind, "file-"), func(doc object) error { return j.transferEvent("update", doc) })
	if e != nil {
		if p.cleanupUnknown {
			return errors.Join(e, errTransferCleanupUnknown)
		}
		return e
	}
	return j.transferEvent("complete", result)
}
func (p *filePlan) execute(j *job, direction string, update func(object) error) (object, error) {
	src, dst := p.source.description(), p.destination.description()
	channel := p.source.channel
	if channel == "" {
		channel = p.destination.channel
	}
	chans := object{"channel": channel}
	if direction == "copy" {
		chans = object{"source_channel": p.source.channel, "destination_channel": p.destination.channel}
	}
	if direction == "download" {
		name := strings.ReplaceAll(p.source.path[strings.LastIndexByte(p.source.path, '/')+1:], "\\", "_")
		if name == "" {
			name = "board-file"
		}
		name = name[:min(len(name), 255)]
		for !utf8.ValidString(name) {
			name = name[:len(name)-1]
		}
		dst["name"] = name
	}
	receipt := newFileReceipt(direction, src, dst, chans, update)
	started := time.Now()
	result, err := p.copy(j, receipt)
	if err != nil {
		receipt.failure(j.ctx.Err() != nil)
		return nil, err
	}
	receipt.complete("destination")
	receipt.data["sha256"] = result["sha256"]
	if e := receipt.report("completed"); e != nil {
		return nil, e
	}
	elapsed := time.Since(started)
	rate := result["rate_diagnostics"].(object)
	rate["total_s"], rate["effective_kib_s"] = math.Round(elapsed.Seconds()*1000)/1000, fileRate(receipt.total, elapsed)
	result["transfer"], result["ok"] = receipt.data, true
	if proof := j.admission.Proof; direction == "upload" && channel == "adb" && proof != nil {
		result["artifact_id"], result["overwrite"] = p.artifact, p.overwrite
		result["reservation_id"], result["lease_generation"] = proof.ID, proof.Generation
		result["boot_id"] = p.destination.remote.device.BootID
	}
	maps.Copy(result, chans)
	return result, nil
}
func fileRate(size int64, t time.Duration) float64 {
	return math.Round(100*float64(size)/max(t.Seconds(), 0.001)/1024) / 100
}

// Upload, download and copy follow the same bounded stream. The destination
// can only publish after the source re-checks its size and complete digest.
func (p *filePlan) copy(j *job, x *fileReceipt) (object, error) {
	ctx := j.ctx
	store := j.s.artifacts
	var incoming, outgoing *stationtransfer.Transfer
	var artifact *stationartifact.Record
	var input *stationartifact.Reader
	var err error
	var readTime, writeTime time.Duration
	var saved, corrupt bool
	src, dst := &p.source, &p.destination
	defer src.close()
	defer dst.close()
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if input != nil {
			input.Close()
		}
		if incoming != nil {
			incoming.Stop()
		}
		if outgoing != nil {
			p.cleanupUnknown = outgoing.Abort(cleanup) != nil
		}
		if artifact != nil && !saved && !j.s.registry.Lost() {
			if artifact.Direction == "upload" && !corrupt {
				_ = store.Finish(cleanup, artifact.ID, j.id, false)
			} else {
				_ = store.Fail(cleanup, artifact.ID, j.id)
			}
		}
	}()
	if e := x.start("source"); e != nil {
		return nil, e
	}
	if err = src.open(j); err != nil {
		return nil, err
	}
	var expected string
	if src.channel == "" {
		artifact, err = store.Claim(ctx, p.artifact, p.owner, j.id)
		if err != nil {
			return nil, err
		}
		x.size(artifact.Size)
		expected = artifact.SHA256
		x.source["name"] = artifact.Name
		_, input, err = store.Read(ctx, artifact.ID, p.owner, j.id)
		if err != nil {
			return nil, err
		}
	} else {
		incoming, err = stationtransfer.Start(ctx, src.link, "download", src.path, 0, false)
		if err != nil {
			return nil, err
		}
		x.size(incoming.Size)
		expected = incoming.SHA256
	}
	if err = x.start("destination"); err != nil {
		return nil, err
	}
	if err = dst.open(j); err != nil {
		return nil, err
	}
	phase := "copying"
	var sealed []byte
	if dst.channel == "" {
		artifact, err = store.Create(ctx, p.owner, "download", text(x.destination, "name"), x.total, &j.id)
		phase = "downloading"
	} else if p.singleInput && input != nil && x.total > 0 && x.total <= serialInputBatch {
		// K1 command stdin only. Verify the entire sealed source before
		// dispatch so the board can write and publish in a single frame.
		phase = "uploading"
		sealed = make([]byte, x.total)
	} else {
		outgoing, err = stationtransfer.Start(ctx, dst.link, "upload", dst.path, x.total, p.overwrite)
		if src.channel == "" {
			phase = "uploading"
		}
	}
	if err != nil {
		return nil, err
	}
	if err = x.report(phase); err != nil {
		return nil, err
	}
	digest := sha256.New()
	for offset := int64(0); offset < x.total; {
		x.step("source", "reading")
		before := time.Now()
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		var data []byte
		if incoming != nil {
			if err = src.guard(ctx, j); err != nil {
				return nil, err
			}
			data, err = incoming.Read(ctx, offset)
			if err != nil {
				return nil, err
			}
		} else {
			data = sealed
			if data == nil {
				data = make([]byte, min(x.total-offset, int64(outgoing.BatchSize)))
			}
			if _, err = io.ReadFull(input, data); err != nil {
				corrupt = true
				return nil, problem(409, "staged upload length changed")
			}
			digest.Write(data)
		}
		if len(data) == 0 || int64(len(data)) > x.total-offset {
			return nil, problem(409, "unexpected source length")
		}
		readTime += time.Since(before)
		x.source["bytes"] = offset + int64(len(data))
		if sealed != nil {
			break
		}
		x.step("destination", "writing")
		before = time.Now()
		for len(data) != 0 {
			n := min(len(data), stationartifact.ChunkLimit)
			if outgoing != nil {
				n = min(n, outgoing.BatchSize)
			}
			x.destination["attempted_bytes"] = offset + int64(n)
			if outgoing != nil {
				if err = dst.guard(ctx, j); err != nil {
					return nil, err
				}
				err = outgoing.Write(ctx, offset, data[:n], true)
			} else {
				_, err = store.Append(ctx, artifact.ID, p.owner, j.id, offset, data[:n])
			}
			if err != nil {
				return nil, err
			}
			data = data[n:]
			offset += int64(n)
			x.destination["bytes"] = offset
			if time.Since(x.last) >= time.Second {
				if err = x.report(""); err != nil {
					return nil, err
				}
			}
		}
		writeTime += time.Since(before)
	}
	x.step("source", "verifying")
	if sealed == nil {
		if err = x.report("verifying"); err != nil {
			return nil, err
		}
	}
	if incoming != nil {
		if err = incoming.Finish(ctx, expected); err != nil {
			return nil, err
		}
		incoming = nil
	} else {
		var extra [1]byte
		_, end := input.Read(extra[:])
		if end != io.EOF || hex.EncodeToString(digest.Sum(nil)) != expected {
			corrupt = true
			return nil, problem(409, "staged upload checksum changed")
		}
		if err = input.Close(); err != nil {
			return nil, err
		}
		input = nil
	}
	x.complete("source")
	if sealed != nil {
		x.step("destination", "writing")
		if err = dst.guard(ctx, j); err != nil {
			return nil, err
		}
		x.destination["attempted_bytes"] = x.total
		if err = x.report(""); err != nil {
			return nil, err
		}
		outgoing, err = stationtransfer.PutInput(ctx, dst.link, dst.path, sealed, expected)
		if err != nil {
			p.inputAbsent = stationtransfer.InputAbsent(err)
			p.cleanupUnknown = outgoing == nil && !p.inputAbsent
			return nil, err
		}
		x.destination["bytes"] = x.total
	}
	x.step("destination", "verifying")
	if err = x.report("verifying"); err != nil {
		return nil, err
	}
	rate := object{}
	result := object{"size": x.total, "sha256": expected, "rate_diagnostics": rate}
	if outgoing == nil {
		a, e := store.Seal(ctx, artifact.ID, p.owner, j.id, expected)
		if e != nil {
			return nil, e
		}
		result["artifact_id"], result["name"], result["path"] = a.ID, a.Name, src.path
	} else {
		if sealed == nil {
			if err = outgoing.Finish(ctx, expected); err != nil {
				return nil, err
			}
		}
		outgoing = nil
		result["path"] = dst.path
		if src.channel == "" {
			saved = true
			if e := store.Finish(context.WithoutCancel(ctx), artifact.ID, j.id, true); e != nil {
				return nil, e
			}
		} else {
			rate["source_kib_s"], rate["destination_kib_s"] = fileRate(x.total, readTime), fileRate(x.total, writeTime)
			result["source_device"], result["destination_device"] = text(x.source, "device"), text(x.destination, "device")
		}
	}
	saved = true
	return result, nil
}
