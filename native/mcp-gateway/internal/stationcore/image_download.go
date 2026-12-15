//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationimage"
	"decklab/mcp-gateway/internal/stationtask"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

func (s *Station) downloadScope(r request) (string, error) {
	if r.connection != "" {
		return "", problem(403, "image download requires board access")
	}
	m := r.data
	if text(m, "task_id") != "" {
		return "", problem(503, "the native registry does not support waiting flash payload selection")
	}
	if text(m, "target_id") != "" {
		row, e := s.submittedFlash(r)
		if e != nil {
			return "", e
		}
		return serialOf(row), nil
	}
	if text(m, "key") != "" {
		v, e := r.target(s)
		if e != nil {
			return "", e
		}
		return v.serial(), nil
	}
	if text(m, "serial") != "" || text(m, "connection_id") != "" || r.actor != "web" && !r.allFlash {
		return "", problem(400, "image download target is required")
	}
	return "", nil
}

func (s *Station) startImageDownload(r request) (int, object, error) {
	m := r.data
	if !r.only("url", "name", "sha256", "target_id", "target_generation", "task_id", "lookup_only") || m["kind"] != nil || m["execution_lease"] != nil || !requestPattern.MatchString(text(m, "request_id")) {
		return 400, nil, problem(400, "invalid image download request")
	}
	lookup, ok := m["lookup_only"].(bool)
	if _, has := m["lookup_only"]; has && !ok {
		return 400, nil, problem(400, "invalid image download operation")
	}
	if lookup && (!r.owner || r.actor != "web" || text(m, "key")+text(m, "serial")+text(m, "connection_id")+text(m, "target_id")+text(m, "target_generation")+text(m, "task_id") != "") {
		return 403, nil, problem(403, "only the station owner can look up a controller download")
	}
	link := text(m, "url")
	if _, e := stationimage.ImageURL(link); e != nil {
		return 400, nil, problem(400, e.Error())
	}
	sources, e := s.sources()
	if e != nil {
		return 400, nil, e
	}
	if strings.HasPrefix(r.actor, "fleet/") && !stationimage.FleetDownload(sources, link) {
		return 403, nil, problem(403, "中心任务只能下载工位镜像商店中的镜像")
	}
	serial, e := s.downloadScope(r)
	if e != nil {
		return 0, nil, e
	}
	var sha any
	if m["sha256"] != nil && m["sha256"] != "" {
		if !stationtask.ValidDigest(text(m, "sha256")) {
			return 400, nil, problem(400, "invalid expected image SHA-256")
		}
		sha = m["sha256"]
	}
	name := text(m, "name")
	if m["name"] == nil {
		name = downloadName(link)
	}
	if len(name) == 0 || len(name) > 255 || strings.ContainsFunc(name, func(c rune) bool { return c < 32 || c == 127 || c == '/' || c == '\\' }) {
		return 400, nil, problem(400, "invalid image filename")
	}
	keys := downloadDigests(link, m["name"], sha, serial)
	q := stationtask.ImageDownload{Action: "request", Actor: r.actor, ClientID: r.client, Serial: &serial, RequestID: text(m, "request_id"), InputDigest: keys[0]}

	id, hit, e := s.admitDownload(r, q, keys, lookup, func(j *job) error { return j.downloadImage(serial, link, name, text(m, "sha256"), sources) })
	if e != nil {
		return 0, nil, e
	}
	data, e := s.readJob(r, id)
	if e != nil {
		return 0, nil, e
	}
	task := data["task"].(*stationtask.TaskReceipt)
	if task.Kind != "image-download" {
		return 409, nil, problem(409, "controller download request does not match the original task")
	}
	data["request_id"], data["ok"] = q.RequestID, true
	if lookup {
		return 200, data, nil
	}
	if hit != nil {
		data["cache_hit"] = *hit
		if task.State == "completed" {
			var result map[string]json.RawMessage
			var file struct {
				ID string `json:"id"`
			}
			if json.Unmarshal(task.Result, &result) == nil && json.Unmarshal(result["artifact"], &file) == nil {
				p, e := s.cachedDownloadPreparation(r, file.ID, serial, result["preparation_task"])
				if e != nil {
					return 0, nil, e
				}
				if p != nil {
					result["preparation_task"], _ = json.Marshal(p)
					task.Result, _ = json.Marshal(result)
				}
			}
		}
	}
	return 202, data, nil
}

// Only a new download alias may refresh an old preparation. The original
// download and preparation keep their historical receipts.
func (s *Station) cachedDownloadPreparation(r request, id, serial string, snapshot json.RawMessage) (*stationtask.TaskReceipt, error) {
	latest, e := s.latestPreparation(r, id)
	if e != nil {
		return nil, e
	}
	task := latest
	if task == nil {
		// The extracted directory can expire before the sealed download.
		// Check the original child by ID, not its usually queued snapshot.
		var ref struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(snapshot, &ref) != nil || !taskID.MatchString(ref.ID) {
			return nil, nil
		}
		doc, e := s.readJob(r, ref.ID)
		if e != nil {
			return nil, e
		}
		task = doc["task"].(*stationtask.TaskReceipt)
	}
	var result object
	if task.Kind == "image-prepare" && task.State == "completed" && json.Unmarshal(task.Result, &result) == nil &&
		text(child(result, "artifact"), "id") == id && missingCombinedECCheck(child(result, "preparation")) {
		// Normal image admission rechecks for a concurrent refresh.
		return s.prepareSealedImage(r, id, serial)
	}
	return latest, nil
}

// Alias requests for the same image can race with one another. Serialize
// cache lookup and registration, never network I/O or hashing.
func (s *Station) admitDownload(r request, q stationtask.ImageDownload, keys []string, lookup bool, run func(*job) error) (string, *bool, error) {
	s.imageAdmission.Lock()
	defer s.imageAdmission.Unlock()
	old, e := s.registry.ImageDownload(r.ctx, q)
	if e != nil {
		return "", nil, e
	}
	if old.TaskID != nil {
		return *old.TaskID, nil, nil
	}
	if lookup {
		return "", nil, problem(404, "controller download request not found")
	}
	rows, e := s.downloadMatches(r, keys)
	if e != nil {
		return "", nil, e
	}
	if match := preferredDownload(rows, keys); match.TaskID != "" {
		q.Action, q.Digests, q.TaskID = "bind", keys, match.TaskID
		bound, e := s.registry.ImageDownload(r.ctx, q)
		if e != nil {
			return "", nil, e
		}
		if bound.TaskID == nil {
			return "", nil, problem(409, "cached image changed while attaching the download request")
		}
		cached := match.ArtifactID != nil
		return *bound.TaskID, &cached, nil
	}
	j := &job{s: s, r: r, kind: "image-download", run: run}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		q.Action, q.Active, q.Limit = "accept", cap.Active, cap.Limit
		res, e := s.registry.ImageDownload(r.ctx, q)
		return imageAccepted(res.TaskID, res.Replayed, e)
	}
	id, e := j.launch()
	return id, nil, e
}

func imageAccepted(id *string, replayed bool, e error) (stationtask.Accepted, error) {
	if e != nil {
		return stationtask.Accepted{}, e
	}
	if id == nil || !taskID.MatchString(*id) {
		return stationtask.Accepted{}, problem(503, "image task outcome unknown; check the original request")
	}
	return stationtask.Accepted{TaskID: *id, Replayed: replayed}, nil
}
func (j *job) claimHosted() (bool, error) {
	started, e := j.s.registry.Queue(context.WithoutCancel(j.ctx), stationtask.QueueRequest{TaskID: j.id, Operation: "claim"})
	if e != nil {
		j.s.registry.Fence()
		return false, stationtask.ErrRegistryLost
	}
	return started, nil
}
func imageError(err error) string {
	var rejected *stationtask.QueueFailure
	if errors.As(err, &rejected) {
		return clipped(rejected.Detail, 490)
	}
	if errors.Is(err, context.Canceled) {
		return "task cancelled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "image operation timed out"
	}
	// Source URLs can carry signatures. Never persist transport error text.
	return "image download failed; check backend connectivity and TLS trust"
}
func (j *job) downloadChange(event string, result, progress object, outcome string, failure error) error {
	q := stationtask.ImageDownload{Action: "transition"}
	q.TaskID, q.Event, q.Outcome = j.id, event, outcome
	if result != nil {
		q.Result, _ = json.Marshal(result)
	}
	if progress != nil {
		q.Progress, _ = json.Marshal(progress)
	}
	if event == "fail" {
		q.Entered, q.Cancelled, q.Error = true, j.ctx.Err() != nil, imageError(failure)
	}
	res, e := j.s.registry.ImageDownload(context.WithoutCancel(j.ctx), q)
	if e != nil {
		return e
	}
	if res.Changed == nil || !*res.Changed {
		return problem(409, "image download task changed")
	}
	return nil
}

func (j *job) imageStage(phase string, done, total int64) object {
	n := len(j.stages)
	if n == 0 || j.stages[n-1]["phase"] != phase {
		j.stages = append(j.stages, object{"phase": phase, "at_ms": time.Now().UnixMilli()})
		if len(j.stages) > 16 {
			j.stages = j.stages[len(j.stages)-16:]
		}
	}
	return object{"phase": phase, "done": done, "total": total, "stages": j.stages}
}
func (j *job) downloadImage(serial, link, name, sha string, sources map[string]stationimage.Source) error {
	if started, e := j.claimHosted(); e != nil || !started {
		return e
	}
	result, e := j.fetchToCache(serial, link, name, sha, sources)
	if e == nil {
		e = j.downloadChange("complete", result, nil, "", nil)
	}
	if e != nil && !j.s.registry.Lost() {
		if err := j.downloadChange("fail", nil, nil, "", e); err != nil {
			j.s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
	}
	return e
}
func (j *job) fetchToCache(serial, link, name, sha string, sources map[string]stationimage.Source) (object, error) {
	store := j.s.artifacts
	owner := stationartifact.Owner{Actor: j.r.actor, Serial: &serial}
	var file *stationartifact.Record
	defer func() {
		if file != nil && !j.s.registry.Lost() {
			_ = store.Fail(context.WithoutCancel(j.ctx), file.ID, j.id)
		}
	}()
	d := stationimage.Download{URL: link, Name: name, Actor: j.r.actor, Sources: sources, Limit: store.Limits().MaxFile, Do: j.s.config.FetchImage}
	d.Receipt = func(info object) error {
		return j.downloadChange("update", object{"download": info}, nil, "", nil)
	}
	d.Stage = func(phase string, done, total int64) error {
		if e := j.flashCheck(); e != nil {
			return e
		}
		return j.downloadChange("update", nil, j.imageStage(phase, done, total), "", nil)
	}
	d.Reserve = func(size int64) error {
		row, e := store.Create(j.ctx, owner, "upload", name, size, &j.id)
		if e != nil {
			return e
		}
		file = row
		_, e = store.BeginImport(j.ctx, row.ID, j.id)
		return e
	}
	d.Append = func(at int64, data []byte) error {
		_, e := store.Append(j.ctx, file.ID, owner, j.id, at, data)
		return e
	}
	info, e := d.Run(j.ctx)
	if e != nil {
		return nil, e
	}
	ready, e := store.FinishImport(j.ctx, file.ID, j.id, sha)
	if e != nil {
		return nil, e
	}
	file = nil
	outcome := "observed"
	info["checksum"] = "calculated"
	if sha != "" {
		info["checksum"] = "matched"
		outcome = "verified"
	}
	if e = j.downloadChange("update", nil, nil, outcome, nil); e != nil {
		return nil, e
	}
	if e = d.Stage("image-ready", ready.Size, ready.Size); e != nil {
		return nil, e
	}
	result := object{"artifact": cachedImage(ready), "download": info}
	j.s.prepareAfterUpload(j.r, ready, result)
	return result, nil
}
