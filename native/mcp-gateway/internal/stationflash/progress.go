package stationflash

import (
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
)

type PreviewStage struct {
	Phase     string  `json:"phase"`
	State     string  `json:"state"`
	Elapsed   float64 `json:"elapsed_seconds"`
	Estimated float64 `json:"estimated_seconds"`
	Done      int64   `json:"done"`
	Total     int64   `json:"total"`
}

// PreviewProgress is kept in flash_details. Local monotonic clock readings
// and the baseline estimates are never written to the storage document.
type PreviewProgress struct {
	SourceBytes       int64          `json:"source_bytes"`
	Executor          string         `json:"executor"`
	Compressed        bool           `json:"compressed"`
	SampleCount       int            `json:"sample_count"`
	Started           float64        `json:"started"`
	Updated           float64        `json:"updated"`
	State             string         `json:"state"`
	Active            bool           `json:"active"`
	Stages            []PreviewStage `json:"stages"`
	Phase             string         `json:"phase"`
	Done              int64          `json:"done"`
	Total             int64          `json:"total"`
	Elapsed           float64        `json:"elapsed_seconds"`
	start, phaseStart time.Time
	index             int
	estimates         []float64
}

func NewPreviewProgress(size int64, name, executor string, seal bool, history []json.RawMessage, now time.Time) *PreviewProgress {
	name = strings.ToLower(name)
	p := &PreviewProgress{SourceBytes: size, Executor: executor, Compressed: strings.HasSuffix(name, ".gz") || strings.HasSuffix(name, ".tgz") || strings.HasSuffix(name, ".zip"), State: "running", Active: true, Started: wallSeconds(now), start: now, index: -1}
	var samples []PreviewProgress
	for _, raw := range history[:min(20, len(history))] {
		var prior PreviewProgress
		if json.Unmarshal(raw, &prior) == nil && prior.Executor == executor && prior.Compressed == p.Compressed && prior.SourceBytes > 0 && prior.State == "completed" {
			samples = append(samples, prior)
		}
	}
	p.SampleCount = len(samples)
	mib := float64(size) / (1 << 20)
	defaults := []float64{mib / 150, mib / 150, mib / 60, mib / 50, 5, 3, .2}
	for i, phase := range []string{"checking-upload", "checking-image-sha256", "expanding-image", "checking-payloads", "checking-layout", "reading-payload-metadata", "sealing-preview"} {
		if phase == "sealing-preview" && !seal || executor == "image-preparation:local" && (i == 0 || i == 4) {
			continue
		}
		var times []float64
		for _, prior := range samples {
			for _, stage := range prior.Stages {
				if stage.Phase == phase && stage.State == "completed" && stage.Elapsed > .1 {
					elapsed := stage.Elapsed
					if i < 4 {
						elapsed *= float64(size) / float64(prior.SourceBytes)
					}
					if !math.IsInf(elapsed, 0) {
						times = append(times, elapsed)
					}
					break
				}
			}
		}
		estimate := defaults[i]
		if n := len(times); n > 0 {
			slices.Sort(times)
			estimate = times[(n-1)/2]/2 + times[n/2]/2
		}
		estimate = max(.2, estimate)
		p.estimates = append(p.estimates, estimate)
		p.Stages = append(p.Stages, PreviewStage{Phase: phase, State: "pending", Estimated: estimate})
	}
	return p
}

func wallSeconds(t time.Time) float64      { return float64(t.UnixNano()) / 1e9 }
func milliseconds(seconds float64) float64 { return math.RoundToEven(seconds*1000) / 1000 }

func (p *PreviewProgress) endStage(now time.Time, state string) {
	if p.index >= 0 {
		step := &p.Stages[p.index]
		step.State, step.Elapsed = state, milliseconds(now.Sub(p.phaseStart).Seconds())
	}
	p.Elapsed, p.Updated = milliseconds(now.Sub(p.start).Seconds()), wallSeconds(now)
}

func (p *PreviewProgress) Event(d Document, now time.Time) bool {
	if !p.Active || IsAudit(str(d, "event")) {
		return false
	}
	phase := str(d, "phase")
	index := slices.IndexFunc(p.Stages, func(s PreviewStage) bool { return s.Phase == phase })
	if index < 0 {
		return false
	}
	if index != p.index {
		p.endStage(now, "completed")
		for i := p.index + 1; i < index; i++ {
			p.Stages[i].State = "skipped"
		}
		p.index, p.phaseStart = index, now
	}
	step := &p.Stages[index]
	done, total := max(int64(0), count64(d["done"])), max(int64(0), count64(d["total"]))
	elapsed := now.Sub(p.phaseStart).Seconds()
	estimate := p.estimates[index]
	if elapsed >= 1 && total > 0 && done > 0 {
		estimate = max(elapsed, elapsed*float64(total)/float64(done))
	}
	step.State, step.Done, step.Total = "running", done, total
	step.Estimated, step.Elapsed = milliseconds(estimate), milliseconds(elapsed)
	p.Phase, p.Done, p.Total = phase, done, total
	p.Elapsed, p.Updated = milliseconds(now.Sub(p.start).Seconds()), wallSeconds(now)
	return true
}

func (p *PreviewProgress) Finish(success bool, now time.Time) {
	if !p.Active {
		return
	}
	p.State, p.Active = "failed", false
	if success {
		p.State = "completed"
		for i, s := range p.Stages {
			if s.State == "pending" {
				p.Stages[i].State = "skipped"
			}
		}
	}
	p.endStage(now, p.State)
}

type writeKey struct{ component, storage, partition string }
type writeSpan struct {
	start, size int64
	target      string
}
type WriteProgress struct {
	total   int64
	parts   map[string]writeSpan
	spans   map[writeKey]writeSpan
	ec      map[string]bool
	key     writeKey
	start   time.Time
	initial int64
}

func NewWriteProgress(plan Document) *WriteProgress {
	w := &WriteProgress{parts: map[string]writeSpan{}, spans: map[writeKey]writeSpan{}, ec: map[string]bool{}}
	steps, _ := plan["steps"].([]any)
	if len(steps) == 0 {
		steps = []any{Document{"result": Document{"plan": plan}}}
	}
	for _, value := range steps {
		step, _ := value.(Document)
		label := str(step, "label")
		native := sub(sub(step, "result"), "plan")
		start := w.total
		w.ec[label] = sub(native, "ec")["state"] == "selected"
		writes, _ := native["writes"].([]any)
		for _, v := range writes {
			write, _ := v.(Document)
			size := count64(write["size"])
			if size <= 0 || size > math.MaxInt64-w.total {
				return nil
			}
			span := writeSpan{start: w.total - start, size: size}
			if write["kind"] == "layout" {
				span.target = str(write, "target")
			}
			w.spans[writeKey{label, str(write, "storage"), str(write, "partition")}] = span
			w.total += size
		}
		w.parts[label] = writeSpan{start: start, size: w.total - start}
	}
	return w
}

// Measure only counters that match the sealed plan, leaving unrecognised
// executor progress untouched. This must never drive a physical operation.
func (w *WriteProgress) Measure(d Document, now time.Time) {
	if w == nil {
		return
	}
	key := writeKey{str(d, "component"), str(d, "storage"), str(d, "partition")}
	part := w.parts[key.component]
	span, ok := w.spans[key]
	done := count64(d["done"])
	ec := key.storage == "EC" && key.partition == "EC" && w.ec[key.component] && d["event"] == "phase"
	count := int64(0)
	if ec {
		done = 0
	} else {
		if !ok || count64(d["total"]) != part.size || done < span.start || done > span.start+span.size {
			return
		}
		count = done - span.start
		d["partition_done"], d["partition_total"] = count, span.size
		if span.target != "" {
			d["partition"] = span.target
		}
	}
	if w.start.IsZero() || w.key != key || count < w.initial {
		w.key, w.initial, w.start = key, count, now
	}
	d["done"], d["total"], d["component"], d["step_started_ms"] = part.start+done, w.total, key.component, w.start.UnixMilli()
	if elapsed := now.Sub(w.start).Seconds(); elapsed >= .25 && count > w.initial {
		d["bytes_per_second"] = math.RoundToEven(float64(count-w.initial) / elapsed)
	}
}
