//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationtask"
)

type batchRow struct {
	slot    int
	attempt slotAttempt
	receipt *stationtask.BatchReceipt
	restore *stationtask.BatchRestore
}
type identificationBatch struct {
	*job
	rows                    []*batchRow
	done                    int
	allow, restoreOS, clean bool
	seen                    map[usbIdentity]bool
	consoles                map[string]bool
}

func (s *Station) identifyBatch(r request) (object, error) {
	if !r.owner || r.actor != "web" {
		return nil, problem(403, "只有主访问身份可以批量识别")
	}
	if s.degrading() {
		return nil, stationtask.ErrRegistryLost
	}
	m := r.data
	id, scanID := text(m, "request_id"), text(m, "scan")
	keys, _ := m["slots"].([]any)
	allow, restore := true, false
	if v, exists := m["allow_agent"]; exists {
		b, ok := v.(bool)
		if !ok {
			return nil, problem(400, "请选择是否允许 Agent 控制")
		}
		allow = b
	}
	if v, exists := m["restore_os"]; exists {
		b, ok := v.(bool)
		if !ok {
			return nil, problem(400, "请选择是否恢复系统")
		}
		restore = b
	}
	if !requestPattern.MatchString(id) || scanID == "" || len(keys) == 0 || len(keys) > 4 || !fieldsOnly(m, "scan", "slots", "actor", "request_id", "client_id", "revision", "allow_agent", "restore_os") {
		return nil, problem(400, "请选择要批量识别的槽位")
	}
	seen := map[string]bool{}
	controller := ""
	for _, raw := range keys {
		key, _ := raw.(string)
		name, n, _ := strings.Cut(key, "/")
		if !haKey.MatchString(key) || n > "3" || seen[key] || controller != "" && name != controller {
			return nil, problem(400, "批量识别的槽位必须属于同一个控制器且不能重复")
		}
		seen[key], controller = true, name
	}
	if r.client == "" {
		sum := sha256.Sum256([]byte(id))
		r.client = "batch-" + hex.EncodeToString(sum[:12])
	}
	digest, e := s.registry.Digest(r.ctx, object{"action": "identify-batch", "scan": scanID, "slots": keys, "allow_agent": allow, "restore_os": restore})
	if e != nil {
		return nil, e
	}
	q := stationtask.BatchRequest{Action: "match", Actor: "web", RequestID: id, InputDigest: digest}
	old, e := s.registry.Batch(r.ctx, q, nil)
	if e != nil {
		return nil, e
	}
	if old.TaskID != nil {
		return s.readJob(r, *old.TaskID)
	}
	if !s.flashFeatures(r.ctx)["eeprom_identity"] {
		return nil, problem(409, "请安装支持板载身份读取的刷机执行器")
	}
	cfg, e := stationconfig.Load(s.settingsPath())
	if e != nil || cfg.Revision != text(m, "revision") {
		return nil, staleWiring()
	}
	scan, e := s.scans.get(scanID, cfg.Revision)
	if e != nil {
		return nil, e
	}
	w, e := s.wiringSnapshot(cfg)
	if e != nil {
		return nil, e
	}
	live := s.wiring.Load()
	if live == nil || !reflect.DeepEqual(*live, w.hardware) {
		return nil, staleWiring()
	}
	b := &identificationBatch{job: &job{s: s, r: r, kind: "hardware-enter-download"}, allow: allow, restoreOS: restore, clean: true, seen: map[usbIdentity]bool{}, consoles: map[string]bool{}}
	for key := range seen {
		p, e := networkSlot(w, scan, key, live)
		if e != nil {
			return nil, e
		}
		p.admission.AnyUART = true
		p.route.name = controller
		b.rows = append(b.rows, &batchRow{slot: p.route.slot, attempt: slotAttempt{plan: p, batch: b}})
	}
	slices.SortFunc(b.rows, func(x, y *batchRow) int { return x.slot - y.slot })
	for _, row := range b.rows {
		a := row.attempt.plan.admission
		q.Slots = append(q.Slots, stationtask.BatchSlot{Slot: row.slot, SlotDigest: a.SlotDigest, PriorSerial: a.PriorSerial})
	}
	q.Action, q.ClientID, q.Controller, q.AllowAgent, q.RestoreOS = "accept", r.client, controller, &allow, restore
	b.accept = func(j *job, c stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		q.Capacity = &c
		out, err := s.registry.Batch(r.ctx, q, func() bool { return s.wiring.Load() == live })
		if err != nil {
			return stationtask.Accepted{}, err
		}
		if out.TaskID == nil || out.Replayed == nil {
			return stationtask.Accepted{}, stationtask.ErrRegistryLost
		}
		return stationtask.Accepted{TaskID: *out.TaskID, Replayed: *out.Replayed}, nil
	}
	b.job.run = b.runBatch
	tid, e := b.launch()
	if e != nil {
		return s.slotConflict(r, stationtask.BlockingTask(e), e)
	}
	return s.readJob(r, tid)
}

func (b *identificationBatch) check() error {
	// requestCancellation holds jobs.mu from the journal update through
	// stop(). A slow writer must not let the next slot issue a command
	// while cancellation is pending. Release the lock before any I/O.
	b.s.jobs.mu.Lock()
	err := b.ctx.Err()
	b.s.jobs.mu.Unlock()
	if err != nil {
		return err
	}
	if b.s.degrading() {
		return stationtask.ErrRegistryLost
	}
	p := b.rows[0].attempt.plan
	if b.s.wiring.Load() != p.route.wiring {
		return staleWiring()
	}
	cfg, e := stationconfig.Load(b.s.settingsPath())
	if e != nil || cfg.Revision != p.revision {
		return staleWiring()
	}
	return nil
}

func (b *identificationBatch) step(q stationtask.BatchRequest) (stationtask.BatchReply, error) {
	q.TaskID, q.Actor = b.id, "web"
	return b.s.registry.Batch(context.WithoutCancel(b.ctx), q, nil)
}

func (b *identificationBatch) progress(row *batchRow, phase string) error {
	if e := b.ctx.Err(); e != nil {
		return e
	}
	b.stages = append(b.stages, object{"phase": phase, "at_ms": time.Now().UnixMilli()})
	if len(b.stages) > 16 {
		b.stages = b.stages[len(b.stages)-16:]
	}
	rows := []object{}
	for _, item := range b.rows {
		if t := item.receipt; t != nil {
			v := object{"slot": item.slot, "status": t.Status, "serial": t.Serial, "port_alias": t.PortAlias}
			if item.restore != nil {
				v["restore"] = item.restore
			}
			rows = append(rows, v)
		}
	}
	data := object{"done": b.done, "total": len(b.rows), "slots": rows, "phase": phase, "stages": b.stages}
	if row != nil {
		data["slot"] = row.slot
	}
	raw, _ := json.Marshal(data)
	if len(raw) > 4096 {
		delete(data, "stages")
		raw, _ = json.Marshal(data)
	}
	_, e := b.step(stationtask.BatchRequest{Action: "update", Progress: raw})
	return e
}

func batchMessage(e error, token string) string {
	if e == nil {
		return ""
	}
	msg := flashFailure(e)
	if token != "" {
		msg = strings.ReplaceAll(msg, token, "[redacted]")
	}
	msg = strings.Map(func(ch rune) rune {
		if unicode.IsControl(ch) {
			return ' '
		}
		return ch
	}, msg)
	for n := range msg {
		if n >= 253 {
			return msg[:n]
		}
	}
	return msg
}

func (b *identificationBatch) runBatch(j *job) error {
	durable := context.WithoutCancel(j.ctx)
	started, e := b.s.registry.Queue(durable, stationtask.QueueRequest{TaskID: j.id, Operation: "claim", TracksOutcome: true})
	if e != nil || !started {
		if e != nil {
			j.s.registry.Fence()
		}
		return e
	}
	e = b.identify()
	if e == nil {
		e = b.ctx.Err()
	}
	if e == nil {
		_, e = b.step(stationtask.BatchRequest{Action: "complete"})
		if e == nil {
			return nil
		}
	}
	if b.s.registry.Lost() || errors.Is(e, stationtask.ErrRegistryLost) {
		return e
	}
	msg := batchMessage(e, b.rows[0].attempt.plan.route.network.Token)
	if b.ctx.Err() != nil {
		msg = "task cancelled"
	}
	if _, err := b.step(stationtask.BatchRequest{Action: "fail", Error: msg, CleanupStated: &b.clean}); err != nil {
		b.s.registry.Fence()
		return err
	}
	return e
}
