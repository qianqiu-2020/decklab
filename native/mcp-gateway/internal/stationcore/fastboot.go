//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

func (r request) sequenceOwner() (string, bool) {
	if r.connection != "" {
		return "", false
	}
	if r.owner {
		return "", true
	}
	if r.flashMaintainer {
		if r.actor != "web" {
			return r.actor, true
		}
		if id := text(r.member, "id"); id != "" {
			return "collaborator/" + id, true
		}
	}
	return "", false
}

func (s *Station) fastboot(r request) (int, object, error) {
	owner, ok := r.sequenceOwner()
	if !ok {
		return 403, nil, problem(403, "自定义 Fastboot 需要主访问身份或维护者授权")
	}
	m := maps.Clone(r.data)
	op := text(m, "action")
	for _, k := range []string{"actor", "client_id", "action"} {
		delete(m, k)
	}
	bad := problem(400, "invalid Fastboot sequence request")
	if op == "sequence-run" {
		if !fieldsOnly(m, "id", "revision", "target_id", "target_generation", "serial", "request_id", "execution_lease") {
			return 400, nil, bad
		}
		return s.startSequence(r, owner)
	}
	if op == "sequence-list" || m["example_id"] != nil {
		dir := ""
		if s.config.Loaders != "" {
			dir = filepath.Dir(filepath.Dir(s.config.Loaders))
		}
		examples, e := stationflash.Examples(dir)
		if e != nil {
			return 0, nil, flashError(e)
		}
		if op == "sequence-list" {
			if len(m) != 0 {
				return 400, nil, bad
			}
			rows, e := s.artifacts.Presets(owner)
			if e != nil {
				return 0, nil, e
			}
			return 200, object{"ok": true, "presets": rows, "examples": examples}, nil
		}
		if op != "sequence-save" || !fieldsOnly(m, "example_id", "serial") {
			return 400, nil, bad
		}
		for _, item := range examples {
			if item.ID == m["example_id"] {
				p, e := s.artifacts.CopyExample(r.ctx, r.actor, owner, text(m, "serial"), randomID(), item)
				if e != nil {
					return 0, nil, e
				}
				return 200, object{"ok": true, "preset": p}, nil
			}
		}
		return 404, nil, problem(404, "此工位没有该 Fastboot 示例")
	}
	create, remove := m["id"] == nil, op == "sequence-delete"
	p := stationartifact.Preset{Owner: owner, ID: text(m, "id"), Revision: text(m, "revision"), Name: text(m, "name"), Script: text(m, "script")}
	if create {
		p.ID = randomID()
	} else if !taskID.MatchString(p.ID) {
		return 400, nil, bad
	}
	if remove {
		if create || !fieldsOnly(m, "id", "revision") {
			return 400, nil, bad
		}
	} else {
		if !fieldsOnly(m, "id", "revision", "name", "script", "files") {
			return 400, nil, bad
		}
		if v, ok := m["files"]; ok {
			files, ok := v.(object)
			if !ok {
				return 400, nil, bad
			}
			p.Files = map[string]string{}
			for k := range files {
				p.Files[k] = text(files, k)
			}
		}
	}
	saved, e := s.artifacts.EditPreset(r.ctx, r.actor, p, create, remove)
	if e != nil {
		return 0, nil, e
	}
	result := object{"ok": true}
	if !remove {
		result["preset"] = saved
	}
	return 200, result, nil
}

type sequenceRun struct {
	q     stationtask.FlashProbe
	row   flashRow
	steps []stationflash.Step
	files map[string]object
	owner stationartifact.Owner
}

func (s *Station) startSequence(r request, owner string) (int, object, error) {
	d := r.data
	for _, k := range []string{"id", "target_id", "target_generation"} {
		if !taskID.MatchString(text(d, k)) {
			return 409, nil, problem(409, "请选择 USB 下载设备和已保存的命令序列")
		}
	}
	digest := object{}
	for _, k := range []string{"id", "revision", "target_id", "target_generation", "serial"} {
		digest[k] = d[k]
	}
	q := stationtask.FlashProbe{Action: "sequence-match", Actor: r.actor, RequestID: text(d, "request_id"), InputDigest: stationflash.CompactDigest(digest)}
	old, e := s.registry.Probe(r.ctx, q)
	if e != nil {
		return 0, nil, e
	}
	if old.TaskID != nil {
		return s.acceptedFlash(r, *old.TaskID)
	}
	p, e := s.artifacts.Preset(owner, text(d, "id"), text(d, "revision"))
	if e != nil {
		return 0, nil, e
	}
	row, e := s.submittedFlash(r)
	if e != nil {
		return 0, nil, e
	}
	doc, e := usbDoc(row)
	if e != nil {
		return 0, nil, e
	}
	device := child(doc, "device")
	for _, k := range []string{"vendor_id", "product_id", "usb_address"} {
		if device[k] == nil || device[k] == json.Number("0") {
			return 409, nil, problem(409, "USB 连接已变化，请重新选择此设备")
		}
	}
	if !s.flashFeatures(r.ctx)["custom_fastboot_sequence"] {
		return 409, nil, problem(409, "请安装支持自定义 Fastboot 的刷机执行器")
	}
	steps, script, e := stationflash.ParseSequence(p.Script, p.Files)
	if e != nil {
		return 0, nil, flashError(e)
	}
	config := stationtask.FlashSequence{Name: p.Name, Revision: p.Revision, Script: script, Steps: len(steps)}
	q.TargetID, q.Generation, q.Serial, q.TaskID, q.ClientID = row.ID, row.Generation, serialOf(row), randomID(), r.client
	if q.Serial != "" {
		if q.Proof, e = r.proof(); e != nil {
			return 0, nil, e
		}
	}
	run := &sequenceRun{row: row, steps: steps, files: map[string]object{}, owner: stationartifact.Owner{Actor: r.actor, Serial: optional(q.Serial)}}
	refs := map[string]bool{}
	for _, step := range steps {
		if step.File != "" {
			refs[step.File] = true
		}
	}
	for _, id := range slices.Sorted(maps.Keys(refs)) {
		record, e := s.artifacts.Get(r.ctx, id, run.owner)
		if e != nil {
			return 0, nil, e
		}
		if record.Direction != "upload" || record.State != "ready" || record.Size <= 0 || record.Size > 1<<30 || !stationtask.ValidDigest(record.SHA256) {
			return 409, nil, problem(409, "请重新选取工作区文件")
		}
		config.Sources = append(config.Sources, stationtask.SequenceSource{ID: id, Size: record.Size, SHA256: record.SHA256})
	}
	run.q = stationtask.FlashProbe{Actor: q.Actor, TaskID: q.TaskID, TargetID: q.TargetID, Generation: q.Generation, Serial: q.Serial, ClientID: q.ClientID}
	j := &job{s: s, r: r, kind: "flash-inspect"}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		if q.Serial != "" {
			if e := s.checkBoardInput(r, q.Serial); e != nil {
				return stationtask.Accepted{}, e
			}
		}
		q.Action, q.Sequence, q.WorkerCapacity = "accept", &config, &cap
		v, e := s.registry.Probe(r.ctx, q)
		return flashAccepted(stationtask.PrepareReply{TaskID: v.TaskID, Replayed: v.Replayed}, e)
	}
	j.run = func(j *job) error {
		issue := run.q
		issue.Action, issue.Proof = "issue", q.Proof
		err := run.execute(j, config, issue)
		if s.registry.Lost() {
			return stationtask.ErrRegistryLost
		}
		finish := run.q
		finish.Action, finish.Cleanup = "finish", confirmedCleanup(err)
		if err != nil {
			finish.Error = flashFailure(err)
			finish.Cancelled = errors.Is(err, context.Canceled) || finish.Error == "task cancelled"
		} else {
			finish.Document, _ = json.Marshal(object{"steps_completed": len(steps)})
		}
		if _, e := s.registry.Probe(context.WithoutCancel(j.ctx), finish); e != nil {
			s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
		return err
	}
	return j.launchFlash(q.TaskID)
}

func (run *sequenceRun) execute(j *job, plan stationtask.FlashSequence, issue stationtask.FlashProbe) error {
	for _, src := range plan.Sources {
		r, f, e := j.s.artifacts.Read(j.ctx, src.ID, run.owner, j.id)
		if e != nil {
			return e
		}
		defer f.Close()
		if r.State != "claimed" || r.SHA256 != src.SHA256 || r.Size != src.Size {
			return problem(409, "Fastboot file changed")
		}
		run.files[src.ID] = object{"path": filepath.Join(j.s.config.Base, "transfers", src.ID+".bin"), "name": r.Name, "size": r.Size, "sha256": r.SHA256}
	}
	if e := j.flashCheck(); e != nil {
		return e
	}
	if _, e := j.s.registry.Probe(j.ctx, issue); e != nil {
		return e
	}
	return run.segments(j)
}
