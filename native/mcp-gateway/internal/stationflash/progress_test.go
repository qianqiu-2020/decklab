package stationflash

import (
	"encoding/json"
	"testing"
	"time"
)

func TestPreviewProgressMedianAndCounters(t *testing.T) {
	now := time.Unix(100, 0)
	var history []json.RawMessage
	for _, seconds := range []float64{3, 4, 50, .1} {
		old := NewPreviewProgress(10, "original.gz", "example", true, nil, now)
		old.State = "completed"
		for i := range old.Stages {
			old.Stages[i].State = "completed"
			old.Stages[i].Elapsed = seconds
		}
		data, _ := json.Marshal(old)
		history = append(history, data)
	}
	history = append(history, json.RawMessage(`{"source_bytes":10,"executor":"another","state":"completed","compressed":true}`), json.RawMessage(`{"source_bytes":10,"executor":"example","state":"failed","compressed":true}`))
	p := NewPreviewProgress(20, "NEW.ZIP", "example", true, history, now)
	if len(p.Stages) != 7 || p.SampleCount != 4 || p.Stages[1].Estimated != 8 || p.Stages[4].Estimated != 4 {
		t.Fatal("bad sample selection")
	}
	if p.Event(Document{"event": "executor-end", "phase": "checking-image-sha256"}, now) {
		t.Fatal("audit advanced progress")
	}
	value := Document{"event": "progress", "phase": "checking-image-sha256", "done": 5, "total": 20}
	p.Event(value, now)
	p.Event(value, now.Add(3*time.Second))
	if p.Stages[0].State != "skipped" || p.Stages[1].Estimated != 12 || p.Done != 5 || p.Total != 20 {
		t.Fatal("bad live estimate")
	}
	p.Event(Document{"event": "phase", "phase": "sealing-preview"}, now.Add(4*time.Second))
	p.Finish(true, now.Add(5*time.Second))
	if p.Active || p.State != "completed" || p.Stages[1].Elapsed != 4 || p.Stages[2].State != "skipped" || p.Stages[6].Elapsed != 1 || p.Elapsed != 5 {
		t.Fatal("bad final timings")
	}
	plain := NewPreviewProgress(150<<20, "disk.img", "image-preparation:local", false, history, now)
	if len(plain.Stages) != 4 || plain.SampleCount != 0 || plain.Stages[0].Estimated != 1 || plain.Stages[1].Estimated != 2.5 {
		t.Fatal("defaults or phase order")
	}
	plain.Event(value, now)
	plain.Finish(false, now)
	if plain.State != "failed" || plain.Stages[0].State != "failed" || plain.Stages[1].State != "pending" {
		t.Fatal("incorrect failure")
	}
}

func TestWriteProgressSealedComponents(t *testing.T) {
	component := func(label string, items ...any) Document {
		return Document{"label": label, "result": Document{"plan": Document{"writes": items, "ec": Document{"state": "selected"}}}}
	}
	item := Document{"partition": "data", "storage": "mmc:0", "size": 60}
	layout := Document{"kind": "layout", "partition": "layout", "target": "gpt", "storage": "mmc:0", "size": 40}
	w := NewWriteProgress(Document{"steps": []any{component("Firmware", item), component("OS", item, layout)}})
	now := time.Unix(100, 0)
	d := Document{"event": "phase", "storage": "EC", "partition": "EC", "component": "OS"}
	w.Measure(d, now)
	if d["done"] != int64(60) || d["total"] != int64(160) || d["step_started_ms"] != now.UnixMilli() {
		t.Fatal("EC step")
	}
	measure := func(done int, delta time.Duration) Document {
		v := Document{"event": "progress", "component": "OS", "storage": "mmc:0", "partition": "layout", "done": done, "total": 100}
		w.Measure(v, now.Add(delta))
		return v
	}
	if m := measure(61, 0); m["partition"] != "gpt" || m["partition_done"] != int64(1) || m["bytes_per_second"] != nil {
		t.Fatal("layout counter")
	}
	if m := measure(91, time.Second); m["done"] != int64(151) || m["total"] != int64(160) || m["bytes_per_second"] != float64(30) || m["partition_total"] != int64(40) {
		t.Fatal("aggregate counters")
	}
	if m := measure(105, time.Second); m["partition_done"] != nil || m["done"] != 105 {
		t.Fatal("out of range")
	}
	if NewWriteProgress(Document{"writes": []any{Document{"size": 0}}}) != nil {
		t.Fatal("invalid plan accepted")
	}
}
