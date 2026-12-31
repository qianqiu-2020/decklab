//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"time"

	"decklab/mcp-gateway/internal/stationconfig"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

// Preserve the pre-cutover request fingerprint, including a browser tab
// supplied as a header rather than a field.
func (r request) flashDigest() string {
	m := maps.Clone(r.data)
	delete(m, "execution_lease")
	if r.client != "" {
		m["client_id"] = r.client
	}
	return fingerprint(stationconfig.ASCIIJSON(m))
}

func (r request) priorityDigest() string {
	m := maps.Clone(r.data)
	delete(m, "execution_lease")
	return fingerprint(stationconfig.CompactASCII(m))
}

func (s *Station) acceptedFlash(r request, id string) (int, object, error) {
	doc, e := s.readJob(r, id)
	if e != nil {
		return 0, object{"task_id": id, "request_id": r.data["request_id"]}, e
	}
	doc["ok"] = true
	return 202, doc, nil
}
func (j *job) launchFlash(id, serial string) (int, object, error) {
	r := j.r
	release, e := j.s.reserveFlashInput(r, serial)
	if e != nil {
		return 0, nil, e
	}
	actual, e := j.launch()
	release()
	if e != nil {
		if j.s.registry.Lost() {
			return 503, object{"task_id": id, "request_id": r.data["request_id"]}, problem(503, "USB task outcome unknown; query the original request")
		}
		return 0, nil, e
	}
	return j.s.acceptedFlash(r, actual)
}

func flashAccepted(reply stationtask.PrepareReply, e error) (stationtask.Accepted, error) {
	if e != nil {
		return stationtask.Accepted{}, e
	}
	if reply.TaskID == nil || !taskID.MatchString(*reply.TaskID) {
		return stationtask.Accepted{}, stationtask.ErrRegistryLost
	}
	return stationtask.Accepted{TaskID: *reply.TaskID, Replayed: reply.Replayed != nil && *reply.Replayed}, nil
}
func flashDocument(data any, limit int) (json.RawMessage, error) {
	b, e := json.Marshal(data)
	if e != nil {
		return nil, problem(400, "invalid flash document")
	}
	if len(b) > limit {
		return nil, problem(413, "flash document is too large")
	}
	return b, nil
}

// Streaming interleaves reads and writes. A Fastboot segment can contain
// multiple commands with no intervening checkpoint. Protect the entire
// invocation in either case, including when the executor emits no progress.
func writesStorage(op string, payload object) bool {
	switch op {
	case "execute", "media-execute", "stream-flash", "boot-priority":
		return true
	case "eeprom-identity":
		return payload["field"] != nil
	case "calibrate":
		return payload["measure_write"] == true
	case "fastboot-sequence":
		steps, ok := payload["steps"].([]object)
		if !ok {
			return true
		}
		for _, step := range steps {
			if step["download"] == nil && stationflash.CommandWrites(text(step, "command")) != "none" {
				return true
			}
		}
	}
	return false
}

func (j *job) flashCall(op string, payload object, limit time.Duration, check func() error, event stationflash.EventSink) (object, error) {
	keep := op == "execute" || op == "media-execute" || op == "stream-flash" || op == "boot-priority" || op == "ram-boot" && child(payload, "ram_boot")["files"] != nil
	return j.flashWork(limit, check, keep, func(ctx context.Context) (object, error) {
		if writesStorage(op, payload) {
			if err := j.beginStorageWrite(); err != nil {
				return nil, err
			}
			defer j.endStorageWrite()
		}
		if op == "execute" {
			ctx = j.verify.Context(ctx)
		}
		return j.s.flashRun(ctx, op, payload, event)
	})
}

// Cancellation can arrive while the executor is waiting for a re-enumeration
// and producing no events. Wait for cleanup even if a checkpoint fails.
func (j *job) flashWork(limit time.Duration, check func() error, keepReceipt bool, run func(context.Context) (object, error)) (object, error) {
	if e := check(); e != nil {
		return nil, e
	}
	ctx, cancel := context.WithTimeout(j.ctx, limit)
	defer cancel()
	done := make(chan struct{})
	var result object
	var err error
	go func() { defer close(done); result, err = run(ctx) }()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var abort error
	for abort == nil {
		select {
		case <-done:
			if err != nil {
				return nil, err
			}
			// Preserve the executor's verified readback even if cancellation
			// won the race to the registry. The held task makes the final decision.
			if keepReceipt && result != nil {
				return result, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return result, check()
		case <-ctx.Done():
			abort = ctx.Err()
		case <-ticker.C:
			abort = check()
		}
	}
	cancel()
	<-done
	if keepReceipt && err == nil && result != nil {
		return result, nil
	}
	if !confirmedCleanup(err) {
		return nil, err
	}
	return nil, abort
}
func (j *job) flashCheck() error {
	if e := j.ctx.Err(); e != nil {
		return e
	}
	if j.s.degrading() {
		return stationtask.ErrRegistryLost
	}
	return j.s.grants.CheckActor(j.ctx, j.r.actor, j.r.generation)
}
func flashFailure(e error) string {
	var shortage *imageCacheShortage
	if errors.As(e, &shortage) {
		return clipped(shortage.detail(), 512)
	}
	var failed *stationflash.Failure
	if errors.As(e, &failed) {
		return clipped(failed.Message, 512)
	}
	if errors.Is(e, context.DeadlineExceeded) {
		return "USB operation timed out"
	}
	return flashDetail(e)
}

func (s *Station) flashRun(ctx context.Context, op string, payload object, event stationflash.EventSink) (object, error) {
	if event == nil {
		return s.config.Flash(ctx, op, payload, nil)
	}
	result, err := s.config.Flash(stationflash.WithEvidence(ctx, s.config.Version), op, payload, func(d object) error {
		if d["event"] != "ddr-training" {
			return event(d)
		}
		// Calibration bytes are private board data. The optional cache has
		// its own integrity checks and must not interrupt an in-flight write.
		if child(payload, "profile")["chip_family"] == "k3" {
			if materials, e := stationflash.LoadMaterials(s.config.Loaders); e == nil {
				_ = s.training.Record(s.flashRoot(), child(payload, "device"), materials.FSBLDigest(), child(d, "result"))
			}
		}
		return nil
	})
	var failed *stationflash.Failure
	if errors.As(err, &failed) {
		switch failed.Code {
		case "loader-fsbl-timeout", "device-ram-unstable", "loader-training-mismatch":
			_ = s.discardTraining(child(payload, "device"))
		}
	}
	return result, err
}
