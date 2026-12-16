//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"io"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
)

func (w *writeAttempt) publishNOR(j *job, phase string, raw, inspection, plan object) (object, error) {
	dir := text(w.recorded, "workspace")
	if !stationflash.OwnedWorkspace(j.s.flashRoot(), dir) {
		return nil, problem(409, "NOR snapshot workspace changed")
	}
	writes, _ := plan["writes"].([]any)
	id := w.q.TaskID
	snap, e := stationflash.OpenNOR(j.ctx, dir, id, phase, raw, stationflash.NORPlan{Profile: w.profile, Inspection: inspection, Writes: writes})
	if e != nil {
		return nil, e
	}
	defer snap.Close()
	o := stationartifact.Owner{Actor: w.q.Actor, Serial: &w.q.Serial}
	store := j.s.artifacts
	file, e := store.CreatePrivate(j.ctx, o, "nor-"+id+"-"+phase+".bin", snap.Size, id)
	if e != nil {
		return nil, e
	}
	sealed := false
	defer func() {
		if !sealed && !j.s.registry.Lost() {
			store.Fail(context.WithoutCancel(j.ctx), file.ID, id)
		}
	}()
	buf := make([]byte, stationartifact.ChunkLimit)
	for offset := int64(0); offset < snap.Size; {
		if e = w.check(j); e != nil {
			return nil, e
		}
		n, e := io.ReadFull(snap, buf[:min(int64(len(buf)), snap.Size-offset)])
		if e != nil {
			return nil, problem(502, "NOR snapshot incomplete")
		}
		if _, e = store.Append(j.ctx, file.ID, o, id, offset, buf[:n]); e != nil {
			return nil, e
		}
		offset += int64(n)
	}
	done, e := store.Seal(j.ctx, file.ID, o, id, text(raw, "sha256"))
	if e != nil {
		return nil, e
	}
	sealed = true
	return object{"artifact": object{"id": file.ID, "name": file.Name, "size": file.Size, "sha256": done.SHA256, "state": done.State},
		"layout_digest": raw["layout_digest"], "partitions": snap.Parts, "phase": phase}, nil
}

func (w *writeAttempt) snapshot(j *job) (object, error) {
	req := w.binding()
	req["workspace"], req["mode"] = w.recorded["workspace"], "partitions"
	req["task_id"], req["attempt_id"] = w.q.TaskID, w.q.TaskID
	snap, e := j.flashCall("snapshot-nor", req, time.Hour, func() error { return w.check(j) }, w.event(j, ""))
	if e != nil {
		return nil, e
	}
	if snap["ok"] != true || child(snap, "snapshot") == nil {
		return nil, problem(502, "whole NOR backup did not complete; storage was not written")
	}
	return snap, nil
}
func (w *writeAttempt) backupBefore(j *job, inspection, snapshot object) (object, error) {
	if snapshot == nil {
		var e error
		snapshot, e = w.snapshot(j)
		if e != nil {
			return nil, e
		}
	}
	stores, _ := inspection["storages"].([]any)
	raw := child(snapshot, "snapshot")
	var disk object
	if len(stores) == 1 {
		disk, _ = stores[0].(object)
	}
	if disk == nil || !stationflash.SameCapacity(disk, raw) || text(raw, "layout_digest") != text(inspection, "layout_digest") {
		return nil, problem(502, "NOR backup does not cover the checked live storage")
	}
	backup, e := w.publishNOR(j, "before", raw, inspection, nil)
	if e != nil {
		return nil, e
	}
	if w.storage {
		w.recorded["nor_before"] = backup
		q := w.record("workspace-snapshot")
		q.Details, e = flashDocument(object{"inspection": stationflash.Public(inspection), "nor_before": backup}, 64<<10)
		if e == nil {
			e = w.persist(j, q)
		}
	} else {
		e = w.details(j, object{"nor_before": backup})
	}
	if e != nil {
		return nil, e
	}
	return object{"id": child(backup, "artifact")["id"], "path": raw["path"], "size": raw["size"], "sha256": raw["sha256"]}, nil
}
