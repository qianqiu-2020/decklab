//go:build decklab_registry_slice

package stationcore

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Apply just this test to the reference tree to compare the same sealed
// synthetic input. The shell consumes bytes via sha256sum, never as code.
// PTYs model the round trips, not baud rate, USB latency or board CPU.
func TestSerialTurnTiming(t *testing.T) {
	f, w, dir := turnJob(t)
	const n, noise = 1348, 1040
	buf := []byte(strings.Repeat("# test input for the console\n", n/20+1)[:n])
	rnd := rand.New(rand.NewPCG(42, 7))
	for i := range noise {
		buf[i] = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz_-"[rnd.IntN(64)]
	}
	source := f.stageNamed(t, "titanx-case-script", buf)
	args := f.serialArgs(t)
	args["timeout"] = 60
	args["command"] = "printf x >> ran; sha256sum # " + strings.Repeat("a", 720)
	args["stdin_artifact"] = source["id"]
	args["titanx"] = object{"job_id": "fixture", "command_id": "step", "round": 1}
	type frame struct {
		start, ready, last time.Time
		typed, pkts        int
	}
	var all []*frame
	var current *frame
	var response string
	var finished time.Time
	w.fromBoard = func(b []byte) []byte {
		if current != nil && !current.last.IsZero() && finished.IsZero() {
			response += string(b)
			_, trailer, ok := strings.Cut(response, "__SD_E_")
			if ok && strings.Contains(trailer, "__\r\n") {
				finished = time.Now()
			}
		}
		return b
	}
	prev := w.toBoard
	w.toBoard = func(b []byte) []byte {
		b = prev(b)
		if len(b) == 1 && b[0] == ' ' && (current == nil || !current.last.IsZero()) {
			if current != nil && finished.IsZero() {
				t.Fatal("new frame before the last response")
			}
			response, finished = "", time.Time{}
			current = &frame{start: time.Now()}
			all = append(all, current)
		}
		if current != nil && current.ready.IsZero() {
			if string(b) == "\r" || string(b) == "\n" {
				current.ready = time.Now()
			} else {
				current.typed += len(b)
			}
		}
		return b
	}
	w.packet = func(b []byte) []byte {
		if current == nil {
			t.Fatal("unidentified frame")
		}
		current.pkts++
		if b[1] == '=' {
			current.last = time.Now()
		}
		return b
	}
	row := w.task(t, f, args)
	result := child(row, "result")
	receipt := child(result, "serial_receipt")
	upload := child(receipt, "stdin_transfer")
	if row["state"] != "completed" || receipt["exit_code"] != float64(0) || result["cleanup_confirmed"] != true ||
		receipt["stdin_size"] != float64(n) || upload["sha256"] != source["sha256"] || receipt["stdout"] != text(source, "sha256")+"  -\n" {
		t.Fatal("invalid task or stdin", row["state"], row["error"])
	}
	if runs, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || string(runs) != "x" {
		t.Fatal("not exactly once")
	}
	if _, err := os.Lstat(text(receipt, "stdin_path")); !os.IsNotExist(err) {
		t.Fatal("residual stdin")
	}
	var bootstrap, body time.Duration
	var tx, chars, ack int
	for i, a := range all {
		t.Logf("frame=%d typed=%d packets=%d setup=%.4f body=%.4f", i+1, a.typed, a.pkts, a.ready.Sub(a.start).Seconds(), a.last.Sub(a.ready).Seconds())
		bootstrap += a.ready.Sub(a.start)
		body += a.last.Sub(a.ready)
		tx += a.typed + 1 + a.pkts*258
		chars += a.typed
		ack += a.pkts
	}
	if len(all) < 2 || finished.IsZero() || w.commits != len(all) || w.lines != len(all) {
		t.Fatal("incomplete frame timing")
	}
	t.Logf("sample n=%d frames=%d typed=%d acks=%d hostbytes=%d setup=%.4f body=%.4f staging=%v overall=%.4f", n, len(all), chars, ack, tx, bootstrap.Seconds(), body.Seconds(), child(upload, "rate_diagnostics")["total_s"], finished.Sub(all[0].start).Seconds())
}
