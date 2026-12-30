//go:build decklab_registry_slice

package stationcore

import (
	"math"
	"sync"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
)

// The job owns the original serial, generation, lease and loader. The only
// handoff to the writer is a durable selection on that same job.
type storageWorkspace struct {
	mu                 sync.Mutex
	j                  *job
	w                  *writeAttempt
	selected           chan struct{}
	deadline           time.Time
	inspection, backup object
	binding            string
	open               bool
	failed             error
}

func (a *diskAttempt) openStorage(s *Station, r request) (int, object, error) {
	family, rom := text(a.profile, "chip_family"), len(child(a.profile, "bootrom_identity")) != 0
	if a.profile["id"] != "auto-spacemit-gpt-v1" || family != "k3" && !(family == "k1" && rom) || !a.canReadNOR(s) {
		return 409, nil, problem(409, "NOR backup requires a verified USB target with its managed NOR loader")
	}
	if family == "k1" && r.data["read_system"] == true {
		return 409, nil, problem(409, "system storage metadata requires an updated executor")
	}
	a.prefix, a.storage = "execute-", true
	if r.actor != "web" {
		a.q.ClientID = ""
	}
	var e error
	a.q.Details, e = flashDocument(object{"read_system": r.data["read_system"] == true, "temporary_snapshot": r.data["temporary_snapshot"] == true}, 512)
	if e != nil {
		return 0, nil, e
	}
	return a.launch(s, r, nil)
}

func (ws *storageWorkspace) run(j *job) error {
	result, e := ws.execute()
	return ws.w.complete(j, result, e)
}

func (ws *storageWorkspace) prepare() (object, error) {
	j, w := ws.j, ws.w
	if e := w.check(j); e != nil {
		return nil, e
	}
	if e := w.makeLoader(j, "nor"); e != nil {
		return nil, e
	}
	if len(child(w.profile, "bootrom_identity")) > 0 {
		protocol := stationflash.K3RAM
		if w.profile["chip_family"] == "k1" {
			protocol = stationflash.K1NOR
		}
		if w.profile["ram_loader_protocol"] != protocol {
			return nil, problem(409, "NOR backup requires the managed RAM loader for this chip")
		}
		if e := w.event(j, "")(object{"event": "phase", "phase": "preparing-loader"}); e != nil {
			return nil, e
		}
		// A K3 booted from UFS can have an independent NOR and no valid GPT.
		// Check the loader identity here and the physical map in snapshot-nor.
		if e := w.loadRAM(j, protocol == stationflash.K3RAM); e != nil {
			return nil, e
		}
		if e := w.publishLoader(j, protocol); e != nil {
			return nil, e
		}
	}
	w.recorded = object{"workspace": w.workspace}
	snap, e := w.snapshot(j)
	if e != nil {
		return nil, e
	}
	inspection := child(snap, "inspection")
	baseline, e := w.backupBefore(j, inspection, snap)
	if e != nil {
		return nil, e
	}
	ws.inspection, ws.backup = inspection, child(w.recorded, "nor_before")
	if j.r.data["read_system"] == true {
		inventory, e := w.inventoryAtLoader(j)
		if e != nil {
			return nil, e
		}
		if e = w.details(j, object{"storage_inventory": inventory}); e != nil {
			return nil, e
		}
	}
	return baseline, nil
}

func (ws *storageWorkspace) begin() error {
	j, w := ws.j, ws.w
	ws.mu.Lock()
	defer ws.mu.Unlock()
	q := w.record("begin-selection")
	q.LayoutDigest = text(ws.inspection, "layout_digest")
	ws.binding = stationflash.BindingDigest(w.binding(), []string{j.s.config.FlashProgram})
	q.InputDigest = ws.binding
	var e error
	q.Details, e = flashDocument(object{"confirmation_mode": "partitions", "payload_candidates": []object{}, "prepared_plan": nil}, 512)
	if e != nil {
		return e
	}
	reply, e := j.s.registry.Prepare(j.ctx, q)
	if e != nil {
		return e
	}
	ws.deadline = time.UnixMicro(int64(reply.Deadline * 1e6))
	ws.open = true
	return nil
}
func (ws *storageWorkspace) execute() (object, error) {
	baseline, e := ws.prepare()
	if e != nil {
		return nil, e
	}
	if e = ws.begin(); e != nil {
		return nil, e
	}
	j, w := ws.j, ws.w
	timer := time.NewTimer(time.Until(ws.deadline))
	defer timer.Stop()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ws.selected:
		case <-timer.C:
			e = problem(408, "flash partition selection timed out; storage was not written")
		case <-j.ctx.Done():
			e = j.ctx.Err()
		case <-ticker.C:
			if e = w.check(j); e == nil {
				continue
			}
		}
		// An in-flight preview must have stopped, or be fenced as unknown,
		// before its inputs and the backup may be reclaimed.
		ws.mu.Lock()
		confirmed := !ws.open && ws.failed == nil
		ws.open = false
		if ws.failed != nil {
			e = ws.failed
		}
		ws.mu.Unlock()
		if !confirmed || e != nil && !confirmedCleanup(e) {
			return nil, e
		}
		if child(w.recorded, "execution_profile")["system_storage"] != nil {
			baseline = nil
		}
		return w.write(j, baseline)
	}
}
func (ws *storageWorkspace) ready() error {
	if !ws.open || !time.Now().Before(ws.deadline) {
		return problem(409, "flash partition selection is no longer available")
	}
	return ws.w.check(ws.j)
}
func (ws *storageWorkspace) upload(r request) (int, object, error) {
	ws.mu.Lock()
	defer ws.mu.Unlock()
	if e := ws.ready(); e != nil {
		return 0, nil, e
	}
	w := ws.w
	if !r.canFlash() || r.actor != w.q.Actor {
		return 403, nil, problem(403, "flash upload requires board maintainer access")
	}
	m := r.data
	if m["target_id"] != w.q.TargetID || m["target_generation"] != w.q.Generation || m["serial"] != nil && m["serial"] != w.q.Serial {
		return 409, nil, problem(409, "flash selection USB target changed")
	}
	q := w.record("selection-check")
	q.TargetID, q.LayoutDigest = w.q.TargetID, text(ws.inspection, "layout_digest")
	if _, e := ws.j.s.registry.Prepare(r.ctx, q); e != nil {
		return 0, nil, e
	}
	size, e := intField(m, "size", -1, 0, math.MaxInt64)
	if e != nil || size < 0 {
		return 413, nil, problem(413, "invalid artifact direction or size")
	}
	a, e := ws.j.s.artifacts.Create(r.ctx, stationartifact.Owner{Actor: r.actor, Serial: &w.q.Serial}, "upload", text(m, "name"), size, nil)
	if e != nil {
		return 0, nil, e
	}
	return 200, object{"ok": true, "artifact": a}, nil
}
