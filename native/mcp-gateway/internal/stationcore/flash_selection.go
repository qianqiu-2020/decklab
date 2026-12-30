//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"errors"
	"strings"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
	"decklab/mcp-gateway/internal/strictjson"
)

func (s *Station) selectFlash(r request) (int, object, error) {
	if !r.canFlash() {
		return 403, nil, problem(403, "flash selection requires a board maintainer grant")
	}
	m := r.data
	if !r.only("id", "layout_digest", "selections", "preview", "plan_id", "target_id", "target_generation", "artifact_id", "firmware_artifact_id", "firmware_table", "mode", "target_storage", "verify", "reset_after", "skip_ec", "retain_backup") || !taskID.MatchString(text(m, "id")) || m["connection_id"] != nil || m["kind"] != nil {
		return 400, nil, problem(400, "invalid flash selection request")
	}
	for _, key := range []string{"retain_backup", "preview"} {
		if v, ok := m[key]; ok {
			if _, ok := v.(bool); !ok {
				return 400, nil, problem(400, "invalid flash selection option")
			}
		}
	}
	preview := m["preview"] == true
	q := stationtask.FlashPrepare{Action: "execute-select", TaskID: text(m, "id"), Actor: r.actor, TargetID: text(m, "target_id"), Generation: text(m, "target_generation"), LayoutDigest: text(m, "layout_digest"), PlanID: text(m, "plan_id"), RequestID: text(m, "request_id"), RetainBackup: m["retain_backup"] == true}
	if preview && q.RetainBackup || !preview && (!taskID.MatchString(q.PlanID) || !requestPattern.MatchString(q.RequestID)) {
		return 400, nil, problem(400, "invalid flash confirmation")
	}
	if _, e := s.readJob(r, q.TaskID); e != nil {
		return 0, nil, e
	}
	s.jobs.mu.Lock()
	j := s.jobs.active[q.TaskID]
	s.jobs.mu.Unlock()
	if j != nil && j.selection != nil && j.r.actor == r.actor {
		ws := j.selection
		ws.mu.Lock()
		defer ws.mu.Unlock()
		if ws.open {
			if e := ws.ready(); e != nil {
				return 0, nil, e
			}
			q.Proof = ws.w.q.Proof
			if preview {
				q.Action = "execute-selection-check"
				if _, e := s.registry.Prepare(r.ctx, q); e != nil {
					return 0, nil, e
				}
				out, e := ws.preview(r, q)
				if !confirmedCleanup(e) {
					ws.open, ws.failed = false, e
					close(ws.selected)
				}
				var failure *stationflash.Failure
				if errors.As(e, &failure) {
					e = flashError(e)
				}
				return 200, out, e
			}
			if e := ws.confirm(r.ctx, q); e != nil {
				return 0, nil, e
			}
			receipt, e := s.readJob(r, q.TaskID)
			return 200, receipt, e
		}
	}
	if preview {
		return 409, nil, problem(409, "flash task is not waiting for partition selection")
	}
	// A retry after an accepted confirmation is read-only. With no digest
	// or plan document this command can only match a sealed receipt.
	if _, e := s.registry.Prepare(r.ctx, q); e != nil {
		return 0, nil, e
	}
	receipt, e := s.readJob(r, q.TaskID)
	return 200, receipt, e
}

func (ws *storageWorkspace) load(ctx context.Context, q stationtask.FlashPrepare) (object, error) {
	q.Action = "execute-selection-load"
	reply, e := ws.j.s.registry.Prepare(ctx, q)
	if e != nil {
		return nil, e
	}
	value, e := strictjson.Decode(reply.Plan)
	m, ok := value.(object)
	if e != nil || !ok || m["plan_id"] != q.PlanID || !stationtask.ValidDigest(text(m, "digest")) || m["binding_digest"] != ws.binding || !stationflash.SelectionLayout(ws.inspection, m, q.LayoutDigest) {
		return nil, problem(409, "flash selection layout differs from prepared target")
	}
	return m, nil
}

func (ws *storageWorkspace) confirm(ctx context.Context, q stationtask.FlashPrepare) error {
	plan, e := ws.load(ctx, q)
	if e != nil {
		return e
	}
	q.PlanDigest = text(plan, "digest")
	q.Details, e = flashDocument(stationflash.Preview(plan, q.PlanID, q.PlanDigest), 48<<10)
	if e != nil {
		return e
	}
	if e = ws.ready(); e != nil {
		return e
	}
	ids := stationflash.SourceIDs(child(plan, "intent"))
	e = ws.j.s.artifacts.WithClaims(ids, false, func() error { _, err := ws.j.s.registry.Prepare(ctx, q); return err })
	if e != nil {
		return e
	}
	ws.w.recorded = plan
	ws.w.claimed = ids
	ws.open = false
	close(ws.selected)
	return nil
}

func (ws *storageWorkspace) selectionIntent(r request) (object, error) {
	m := r.data
	d := object{"mode": "partitions", "verify": stationflash.DefaultVerification(text(m, "mode"), "required"), "selections": []any{}}
	for _, k := range []string{"selections", "verify", "reset_after", "skip_ec", "mode", "artifact_id", "target_storage", "firmware_artifact_id", "firmware_table"} {
		if v, ok := m[k]; ok {
			d[k] = v
		}
	}
	if text(m, "artifact_id") == "" {
		for _, k := range []string{"mode", "target_storage", "firmware_artifact_id", "firmware_table"} {
			if _, ok := m[k]; ok {
				return nil, problem(400, "companion firmware and target storage require a workspace image preview")
			}
		}
		list, _ := m["selections"].([]any)
		if len(list) == 0 {
			return nil, problem(400, "select at least one target partition")
		}
		entry, _ := list[0].(object)
		d["artifact_id"] = entry["artifact_id"]
	}
	in, e := stationflash.Intent(d)
	if e != nil {
		return nil, e
	}
	selected := in["selections"].([]any)
	if ws.w.profile["ram_loader_protocol"] == stationflash.K1NOR && (in["mode"] != "partitions" || in["verify"] != "required" || in["target_storage"] != "" || len(selected) != 1 || selected[0].(object)["storage"] != "active" || selected[0].(object)["partition"] != "opensbi") {
		return nil, problem(409, "K1 NOR 工作区仅支持 OpenSBI 单分区与强制回读校验")
	}
	if text(m, "artifact_id") == "" {
		for _, entry := range selected {
			id := text(entry.(object), "artifact_id")
			file, e := ws.j.s.artifacts.Get(r.ctx, id, ws.w.owner())
			if e != nil {
				return nil, e
			}
			for _, ext := range []string{".tar.gz", ".tgz", ".tar", ".zip"} {
				if strings.HasSuffix(strings.ToLower(file.Name), ext) {
					in["artifact_id"] = file.ID
					return in, nil
				}
			}
		}
	}
	return in, nil
}

func (ws *storageWorkspace) preview(r request, q stationtask.FlashPrepare) (value object, err error) {
	in, e := ws.selectionIntent(r)
	if e != nil {
		return nil, e
	}
	if q.PlanID != "" && text(r.data, "artifact_id") != "" {
		old, e := ws.load(r.ctx, q)
		if e != nil {
			return nil, e
		}
		prev := child(old, "intent")
		for _, k := range []string{"artifact_id", "firmware_artifact_id", "firmware_table", "mode", "verify", "target_storage", "skip_ec"} {
			if prev[k] != in[k] && (k != "skip_ec" || prev[k] == true || in[k] == true) {
				return nil, problem(409, "source image preview changed or expired")
			}
		}
	}
	j := ws.j
	// Image preparation uses a content-addressed directory. Do not replace
	// the NOR workspace held until final cleanup, nor claim inputs yet.
	a := *ws.w.diskAttempt
	sources, e := a.previewSources(j, in)
	defer sources.close()
	defer sources.timing.finish(&err)
	if e != nil {
		return nil, e
	}
	p := imagePlan{a: &a, j: j, sources: sources, issued: true}
	p.norPayloads = text(r.data, "artifact_id") == "" && a.profile["ram_loader_protocol"] == stationflash.K3RAM
	result, e := p.plan(in)
	if e != nil {
		return nil, e
	}
	result["execution_device"] = a.device
	plan, e := stationflash.PlanRecord(q.Actor, a.binding(), ws.binding, in, result, q.TaskID)
	if e != nil {
		return nil, e
	}
	if plan["requires_prepare"] == true || !stationflash.SelectionLayout(ws.inspection, plan, q.LayoutDigest) {
		return nil, problem(409, "flash target layout changed during preview")
	}
	meta, _ := plan["payload_metadata"].([]any)
	if len(meta) > 0 && stationflash.SnapshotInspection(plan) != nil {
		id := text(child(ws.backup, "artifact"), "id")
		_, reader, e := j.s.artifacts.Read(r.ctx, id, a.owner(), q.TaskID)
		if e != nil {
			return nil, e
		}
		defer reader.Close()
		if e = stationflash.CompareSnapshot(r.ctx, reader.File, ws.backup, text(a.profile, "ram_loader_protocol"), meta); e != nil {
			return nil, e
		}
	}
	if e = ws.ready(); e != nil {
		return nil, e
	}
	q.Action, q.PlanID = "execute-selection-plan", randomID()
	q.PlanDocument = stationconfig.CompactASCII(plan)
	if len(q.PlanDocument) > 1<<20 {
		return nil, problem(413, "flash metadata too large")
	}
	q.PlanDigest = fingerprint(q.PlanDocument)
	if _, e = j.s.registry.Prepare(r.ctx, q); e != nil {
		return nil, e
	}
	return object{"ok": true, "plan": stationflash.Preview(plan, q.PlanID, q.PlanDigest), "inspection": stationflash.Public(plan["inspection"]), "payload_candidates": stationflash.Public(plan["payload_candidates"])}, nil
}
