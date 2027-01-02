//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationtask"
)

var imageExtension = regexp.MustCompile("(?i)\\.(tgz|tar|zip|itb|bin|ext[234]|vfat|f2fs|squashfs|ubifs|img|dtb|gz|directory)$")

// A sealed upload remains usable even if the optional preparation queue is full.
func (s *Station) prepareAfterUpload(r request, row *stationartifact.Record, result object) {
	if s.config.Flash == nil || !imageExtension.MatchString(row.Name) {
		return
	}
	if task, e := s.prepareSealedImage(r, row.ID, row.Serial); e == nil {
		result["preparation_task"] = task
	}
}

func (s *Station) prepareSealedImage(r request, id, serial string) (*stationtask.TaskReceipt, error) {
	r.data = object{"id": id}
	if r.actor != "web" {
		r.data["serial"] = serial
	}
	_, reply, e := s.startImagePreparation(r)
	if e != nil {
		return nil, e
	}
	return reply["task"].(*stationtask.TaskReceipt), nil
}

func (s *Station) startImagePreparation(r request) (int, object, error) {
	for k := range r.data {
		switch k {
		case "actor", "client_id", "serial", "id", "action", "request_id", "task_id", "attempt_id", "reason", "confirm_stopped":
		default:
			return 400, nil, problem(400, "invalid image preparation request")
		}
	}
	if r.data["action"] == "recover" {
		return s.recoverImage(r)
	}
	if r.data["action"] != nil && r.data["action"] != "prepare" {
		return 400, nil, problem(400, "invalid image preparation action")
	}
	o, e := r.artifactOwner()
	if e != nil {
		return 0, nil, e
	}
	if o.Actor == "web" {
		o.Serial = nil
	}
	id := text(r.data, "id")
	// Pick a generated default ID and enqueue it under the same mutex. The
	// digest lock is separate: other uploads do not wait for image expansion.
	s.imageAdmission.Lock()
	defer s.imageAdmission.Unlock()
	row, e := s.artifacts.Get(r.ctx, id, o)
	if e != nil {
		return 0, nil, e
	}
	if row.Direction != "upload" || row.State != "ready" && row.State != "claimed" || !stationtask.ValidDigest(row.SHA256) {
		return 409, nil, problem(409, "image must be sealed before preparation")
	}
	q := imagePreparationRequest(r, row)
	if r.data["request_id"] != nil {
		match, e := s.registry.ImagePrepare(r.ctx, q)
		if e != nil {
			return 0, nil, e
		}
		if match.TaskID != nil {
			doc, e := s.readJob(r, *match.TaskID)
			return 202, doc, e
		}
	}
	if s.config.Flash == nil {
		return 503, nil, problem(503, "image preparation is not supported by this executor")
	}
	if row.TaskID != nil {
		if _, e := s.readJob(r, *row.TaskID); e != nil {
			return 0, nil, e
		}
	}
	if q.RequestID == "" {
		previous, e := s.latestPreparation(r, id)
		if e != nil {
			return 0, nil, e
		}
		if previous != nil && s.preparedCurrent(r.ctx, row, o, previous) {
			return 202, object{"task": previous}, nil
		}
		q.RequestID = "image-prepare-" + randomID()
	}
	q.Action = "accept"
	return s.submitImage(r, q, func(j *job) error { return j.preparation(row, o) })
}

func imagePreparationRequest(r request, row *stationartifact.Record) stationtask.ImagePrepare {
	q := stationtask.ImagePrepare{Action: "match", ArtifactID: row.ID}
	q.Actor, q.ClientID, q.Serial, q.RequestID = r.actor, r.client, row.Serial, text(r.data, "request_id")
	q.InputDigest = fingerprint(stationconfig.ASCIIJSON(object{"kind": "image-prepare", "artifact_id": row.ID, "sha256": row.SHA256, "serial": row.Serial}))
	return q
}

func (s *Station) submitImage(r request, q stationtask.ImagePrepare, run func(*job) error) (int, object, error) {
	task, e := s.launchImage(r, q, run)
	if e != nil {
		return 0, nil, e
	}
	doc, e := s.readJob(r, task)
	return 202, doc, e
}

func (s *Station) launchImage(r request, q stationtask.ImagePrepare, run func(*job) error) (string, error) {
	j := &job{s: s, r: r, kind: "image-prepare", run: run}
	j.accept = func(j *job, cap stationtask.WorkerCapacity) (stationtask.Accepted, error) {
		q.Active, q.Limit = cap.Active, cap.Limit
		res, err := s.registry.ImagePrepare(r.ctx, q)
		return imageAccepted(res.TaskID, res.Replayed, err)
	}
	return j.launch()
}

// Older layout v2 receipts cannot distinguish a combined package without
// controller firmware from one that has not been checked for it yet.
func missingCombinedECCheck(summary object) bool {
	return summary["ec_checked"] != true && stationflash.CombinedPackage(summary)
}

func (s *Station) preparedCurrent(ctx context.Context, row *stationartifact.Record, owner stationartifact.Owner, t *stationtask.TaskReceipt) bool {
	var d, result object
	_ = json.Unmarshal(t.Flash, &d)
	if t.State == "queued" || t.State == "running" || d["recovery_required"] == true {
		return true
	}
	if t.State != "completed" || json.Unmarshal(t.Result, &result) != nil {
		return false
	}
	summary := child(result, "preparation")
	if summary["metadata_version"] != float64(stationflash.MetadataVersion) {
		return false
	}
	if tables, _ := summary["catalogue"].([]any); len(tables) > 0 && (summary["layout_version"] != float64(2) || missingCombinedECCheck(summary)) {
		return false
	}
	dir := s.imageDir(row.SHA256)
	if !stationflash.OwnedWorkspace(s.flashRoot(), dir) {
		return false
	}
	doc, e := stationflash.ReadReceipt(dir, "prepared-"+row.SHA256+".json", 16<<20)
	if e != nil || usbNumber(doc, "version") != 1 || doc["artifact_sha256"] != row.SHA256 || int64(usbNumber(doc, "artifact_size")) != row.Size {
		return false
	}
	task := ""
	if row.TaskID != nil {
		task = *row.TaskID
	}
	_, reader, e := s.artifacts.ReadImage(ctx, row.ID, owner, task)
	if e != nil {
		return false
	}
	defer reader.Close()
	path := reader.Name()
	info, e := reader.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Size() != row.Size {
		return false
	}
	modified := info.ModTime().UnixNano()
	if (doc["source_path"] != path || int64(usbNumber(doc, "source_modified_ns")) != modified) && int64(usbNumber(child(doc, "source_proofs"), path)) != modified {
		return false
	}
	metadata, e := os.Lstat(filepath.Join(dir, "image-metadata.json"))
	if e != nil || !metadata.Mode().IsRegular() {
		return false
	}
	return preparedMembersValid(doc)
}
func preparedMembersValid(doc object) bool {
	files, _ := doc["files"].([]any)
	if len(files) == 0 {
		return false
	}
	dir := text(doc, "root_path")
	if !filepath.IsAbs(dir) {
		return false
	}
	root, e := os.OpenRoot(dir)
	if e != nil {
		return false
	}
	defer root.Close()
	for _, v := range files {
		member, _ := v.(object)
		name := text(member, "name")
		if !filepath.IsLocal(name) {
			return false
		}
		info, e := root.Lstat(name)
		if e != nil || !info.Mode().IsRegular() || info.Size() != int64(usbNumber(member, "size")) || info.ModTime().UnixNano() != int64(usbNumber(member, "modified_ns")) {
			return false
		}
	}
	return true
}

func (j *job) prepChange(q stationtask.ImagePrepare) error {
	q.Action, q.TaskID, q.Actor = "state", j.id, j.r.actor
	reply, e := j.s.registry.ImagePrepare(context.WithoutCancel(j.ctx), q)
	if e != nil {
		return e
	}
	if !reply.Changed {
		return problem(409, "image operation changed")
	}
	return nil
}
func (j *job) prepStage(phase string, done, total int64) error {
	raw, e := json.Marshal(j.imageStage(phase, done, total))
	if e != nil {
		return e
	}
	return j.prepChange(stationtask.ImagePrepare{Event: "update", Progress: raw})
}
func (j *job) prepSink(timing *previewTiming) stationflash.EventSink {
	last := ""
	var at time.Time
	return func(value object) error {
		if stationflash.IsAudit(text(value, "event")) {
			return nil
		}
		if e := j.ctx.Err(); e != nil {
			return e
		}
		phase := text(value, "phase")
		if phase == "" {
			phase = "preparing-image"
		}
		done, total := usbNumber(value, "done"), usbNumber(value, "total")
		if last == phase && time.Since(at) < 200*time.Millisecond && (done < 0 || done != total) {
			return nil
		}
		last, at = phase, time.Now()
		if timing.p.Event(value, at) {
			if err := timing.save(timing.p); err != nil {
				return err
			}
		}
		return j.prepStage(phase, int64(max(done, 0)), int64(max(total, 0)))
	}
}
func (j *job) startHostedImage() (bool, error) {
	started, e := j.s.registry.Queue(context.WithoutCancel(j.ctx), stationtask.QueueRequest{TaskID: j.id, Operation: "claim", TracksOutcome: true})
	if e != nil {
		j.s.registry.Fence()
		return false, stationtask.ErrRegistryLost
	}
	return started, nil
}

// A local extraction can stall its own progress transaction on a busy disk.
// Queue one bounded read behind it before stopping the worker. Never retry a
// write or relax flashCheck for a task that may be operating on a device.
func (j *job) hostedImageCheck() error {
	registry := j.s.registry
	if registry.Degraded() && !registry.Lost() && j.ctx.Err() == nil {
		reply, err := registry.Receipt(j.ctx, stationtask.ReceiptQuery{Actor: j.r.actor, TaskID: &j.id})
		if err != nil {
			return err
		}
		t := reply.Task
		if reply.Status != 200 || t == nil || t.ID != j.id || t.Actor != j.r.actor || t.Kind != "image-prepare" || t.State != "running" {
			return problem(409, "image operation changed")
		}
		if t.CancelRequested {
			return context.Canceled
		}
	}
	return j.flashCheck()
}

func hostedImageFailure(err error) string {
	var executor *stationflash.Failure
	var rejected *stationtask.QueueFailure
	var shortage *imageCacheShortage
	switch {
	case errors.Is(err, stationtask.ErrRegistryLost):
		return "image task registry unavailable"
	case errors.Is(err, context.DeadlineExceeded):
		return "image operation timed out"
	case errors.As(err, &shortage), errors.As(err, &executor), errors.As(err, &rejected), errors.Is(err, context.Canceled), !confirmedCleanup(err):
		return flashFailure(err)
	default:
		return "image operation failed"
	}
}

func (j *job) finishHostedImage(result object, e error, stopped bool) error {
	if e == nil {
		var raw []byte
		if raw, e = json.Marshal(result); e == nil {
			e = j.prepChange(stationtask.ImagePrepare{Event: "complete", Result: raw})
		}
	}
	if e != nil && !j.s.registry.Lost() {
		q := stationtask.ImagePrepare{Event: "fail", Entered: true, Cancelled: j.ctx.Err() != nil, Error: hostedImageFailure(e), Stopped: stopped}
		if err := j.prepChange(q); err != nil {
			j.s.registry.Fence()
			return stationtask.ErrRegistryLost
		}
	}
	return e
}
func (j *job) preparation(row *stationartifact.Record, o stationartifact.Owner) error {
	if started, e := j.startHostedImage(); e != nil || !started {
		return e
	}
	raw, _ := json.Marshal(object{"image": object{"name": row.Name}})
	e := j.prepChange(stationtask.ImagePrepare{Event: "update", Result: raw})
	var value object
	if e == nil {
		value, e = j.flashWork(time.Hour, j.hostedImageCheck, false, func(ctx context.Context) (object, error) {
			unlock, e := j.s.flashCache.imageLock(ctx, row.SHA256)
			if e != nil {
				return nil, e
			}
			defer unlock()
			if e = j.hostedImageCheck(); e != nil {
				return nil, e
			}
			ctx, finish, e := stationowner.TrackImageWorker(ctx, j.id)
			if e != nil {
				return nil, problem(503, "could not secure the image preparation worker")
			}
			defer finish()
			if e = j.prepChange(stationtask.ImagePrepare{Event: "begin", Workspace: j.s.imageDir(row.SHA256), TrackedWorker: true}); e != nil {
				return nil, e
			}
			return j.preparePinned(ctx, row, o)
		})
	}
	if e == nil {
		e = j.prepStage("image-preparation-ready", 0, 0)
	}
	return j.finishHostedImage(object{"artifact": cachedImage(row), "preparation": stationflash.Public(value)}, e, confirmedCleanup(e))
}

// An interrupted child may still be using the source. Keep the journal's
// reservation until recovery confirms that exact attempt has stopped.
func (j *job) preparePinned(ctx context.Context, row *stationartifact.Record, o stationartifact.Owner) (value object, err error) {
	store := j.s.artifacts
	owned := false
	defer func() {
		if j.s.registry.Lost() {
			return
		}
		if !confirmedCleanup(err) {
			if e := j.prepChange(stationtask.ImagePrepare{Event: "retain"}); e != nil {
				err = e
			}
			return
		}
		if owned {
			if e := store.Finish(context.WithoutCancel(ctx), row.ID, j.id, false); e != nil {
				err = e
				return
			}
		}
		if e := j.prepChange(stationtask.ImagePrepare{Event: "release"}); e != nil {
			err = e
		}
	}()
	current, e := store.Get(ctx, row.ID, o)
	if e != nil {
		return nil, e
	}
	if current.State == "ready" {
		if _, e = store.Claim(ctx, row.ID, o, j.id); e != nil {
			return nil, e
		}
		owned = true
	} else if current.TaskID == nil || current.State != "claimed" {
		return nil, problem(409, "image reservation changed")
	}
	task := j.id
	if !owned {
		task = *current.TaskID
		if _, e = j.s.readJob(j.r, task); e != nil {
			return nil, e
		}
	}
	checked, reader, e := store.ReadImage(ctx, row.ID, o, task)
	if e != nil {
		return nil, e
	}
	defer reader.Close()
	if checked.SHA256 != row.SHA256 || checked.Size != row.Size {
		return nil, problem(409, "image changed before preparation")
	}
	// Only this host-only job can repeat preparation. Keep the original
	// reader, claim and digest lock throughout. Never repeat a USB operation.
	value, err = j.prepareLocked(ctx, row, reader, nil)
	var shortage *imageCacheShortage
	if !errors.As(err, &shortage) || shortage.bytes == 0 {
		return value, err
	}
	if e = j.hostedImageCheck(); e != nil {
		return nil, e
	}
	if e = reader.CheckSource(); e != nil {
		return nil, e
	}
	if e = j.prepStage("reclaiming-image-cache", 0, 0); e != nil {
		return nil, e
	}
	if !j.s.reclaimImageCache(ctx, shortage.bytes) {
		return nil, err
	}
	if e = j.hostedImageCheck(); e != nil {
		return nil, e
	}
	return j.prepareLocked(ctx, row, reader, nil)
}

func (s *Station) recoverImage(r request) (int, object, error) {
	if !r.owner && r.principal == nil {
		return 403, nil, problem(403, "only the human owner may recover image preparation")
	}
	id, attempt, reason := text(r.data, "task_id"), text(r.data, "attempt_id"), strings.TrimSpace(text(r.data, "reason"))
	if r.data["confirm_stopped"] != true || reason == "" {
		return 409, nil, problem(409, "confirm the original process has stopped and give a reason")
	}
	s.imageAdmission.Lock()
	defer s.imageAdmission.Unlock()
	lookup := r
	if r.principal != nil {
		lookup.actor = "web"
		lookup.data = object{}
	}
	m, e := s.readJob(lookup, id)
	if e != nil {
		return 0, nil, e
	}
	row := m["task"].(*stationtask.TaskReceipt)
	var f object
	var scope []string
	if r.principal != nil {
		scope = row.ImageRecoveryScope()
		if e = s.authorizeRecovery(r, scope, id, row.Actor); e != nil {
			return 0, nil, e
		}
	}
	if row.Kind != "image-prepare" || json.Unmarshal(row.Flash, &f) != nil || f["native_image_prepare"] != true || f["attempt_id"] != attempt {
		return 409, nil, problem(409, "image preparation recovery attempt changed")
	}
	if err := s.requireStopped(row); err != nil {
		return 0, nil, err
	}
	q := stationtask.ImagePrepare{Action: "recover", TaskID: id, AttemptID: attempt, Reason: reason, Stopped: true}
	q.Actor = "web"
	ids := []string{text(f, "artifact_id")}
	if output := text(f, "output_artifact_id"); output != "" {
		ids = append(ids, output)
	}
	if e = s.artifacts.WithClaims(ids, true, func() error { _, err := s.registry.ImagePrepare(r.ctx, q); return err }); e != nil {
		return 0, nil, e
	}
	if f["operation"] == "image-workspace" {
		s.recoverWorkspace(r.ctx, id, text(f, "output_artifact_id"))
	}
	m, e = s.readJob(lookup, id)
	if e == nil && r.principal != nil {
		s.noteRecovery(r, scope, "image-prepare", id, m)
	}
	return 200, m, e
}
