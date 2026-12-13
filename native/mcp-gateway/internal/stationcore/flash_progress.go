//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"encoding/json"
	"time"

	"decklab/mcp-gateway/internal/stationartifact"
	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationtask"
)

// Each preview owns a single timer, including preparation, layout checks
// and final sealing. Executor receipts must not advance a progress stage.
type previewTiming struct {
	p    *stationflash.PreviewProgress
	save func(*stationflash.PreviewProgress) error
}

func (t *previewTiming) wrap(sink stationflash.EventSink) stationflash.EventSink {
	if t == nil {
		return sink
	}
	return func(d object) error {
		if t.p.Event(d, time.Now()) {
			if err := t.save(t.p); err != nil {
				return err
			}
		}
		return sink(d)
	}
}

func (t *previewTiming) finish(err *error) {
	if t == nil {
		return
	}
	t.p.Finish(*err == nil, time.Now())
	// Never mask a cancelled operation or a worker cleanup failure.
	if e := t.save(t.p); *err == nil {
		*err = e
	}
}

func (a *diskAttempt) previewTiming(j *job, row *stationartifact.Record) (*previewTiming, error) {
	var history []json.RawMessage
	if !a.storage {
		var e error
		history, e = j.s.registry.PreviewHistory(j.ctx, a.q.Actor)
		if e != nil {
			return nil, e
		}
	}
	p := stationflash.NewPreviewProgress(row.Size, row.Name, text(a.binding(), "endpoint"), !a.storage, history, time.Now())
	return &previewTiming{p, func(progress *stationflash.PreviewProgress) error {
		q := a.record("details")
		var e error
		q.Details, e = flashDocument(object{"preview_progress": progress}, 8192)
		if e != nil {
			return e
		}
		_, e = j.s.registry.Prepare(context.WithoutCancel(j.ctx), q)
		return e
	}}, nil
}

func (j *job) imageTiming(row *stationartifact.Record, origin *imageOrigin) (*previewTiming, error) {
	history, e := j.s.registry.PreviewHistory(j.ctx, j.r.actor)
	if e != nil {
		return nil, e
	}
	size := row.Size
	if origin != nil {
		var total int64
		for _, file := range origin.Files {
			total += file.Size
		}
		if total > 0 {
			size = total
		}
	}
	p := stationflash.NewPreviewProgress(size, row.Name, "image-preparation:local", false, history, time.Now())
	return &previewTiming{p, func(progress *stationflash.PreviewProgress) error {
		raw, e := flashDocument(progress, 8192)
		if e != nil {
			return e
		}
		return j.prepChange(stationtask.ImagePrepare{Event: "preview-progress", Progress: raw})
	}}, nil
}
