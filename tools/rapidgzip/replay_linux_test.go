package flashplan

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type replayConfig struct {
	Mode, Source, ArchiveSHA, Binary, BinarySHA string
	Rate, InputRate                             int64
}

func loadReplay(t *testing.T) replayConfig {
	var cfg replayConfig
	raw, err := os.ReadFile("input.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	trial.binary = cfg.Binary
	trial.mode, trial.archiveSHA, trial.binarySHA, trial.group = cfg.Mode, cfg.ArchiveSHA, cfg.BinarySHA, os.Getenv("GZIP_GROUP")
	return cfg
}

// Run one measurement per process so peak RSS and Go heap history are not
// inherited from another codec. No device selector or device transport is used.
func TestHostReplay(t *testing.T) {
	cfg := loadReplay(t)
	info, err := os.Stat(cfg.Source)
	if err != nil {
		t.Fatal(err)
	}
	a := &Artifact{Path: cfg.Source, Name: filepath.Base(cfg.Source), Size: info.Size(), SHA256: cfg.ArchiveSHA}
	result := map[string]any{"mode": trial.mode, "sink_mib_s": cfg.Rate}
	start := time.Now()
	if cfg.Rate < 0 {
		replayImport(t, a, start, result)
	} else {
		replayStream(t, a, cfg, start, result)
	}
	result["elapsed_ms"] = time.Since(start).Milliseconds()
	result["native"] = trial.process != nil
	var host, child syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &host); err != nil {
		t.Fatal(err)
	}
	if trial.process != nil {
		child = *trial.process.SysUsage().(*syscall.Rusage)
	}
	for name, usage := range map[string]*syscall.Rusage{"go": &host, "helper": &child} {
		result[name+"_peak_kib"] = usage.Maxrss
		result[name+"_cpu_ms"] = (usage.Utime.Nano() + usage.Stime.Nano()) / 1e6
	}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("REPLAY %s\n", data)
}

func replayImport(t *testing.T, a *Artifact, start time.Time, result map[string]any) {
	req := Request{Version: 1, Artifact: a, Workspace: filepath.Join(t.TempDir(), "image-"+a.SHA256), MaxExpandedBytes: 32 << 30, MaxCacheBytes: 40 << 30}
	phases := map[string]int64{}
	prepared, err := PrepareImage(req, func(e Event) error {
		if _, ok := phases[e.Phase]; !ok {
			phases[e.Phase] = time.Since(start).Milliseconds()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if prepared.Reused || prepared.ArtifactSHA256 != a.SHA256 || len(prepared.Files) == 0 {
		t.Fatal("missing fresh image receipt")
	}
	files := map[string]string{}
	for _, f := range prepared.Files {
		files[f.Name] = f.SHA256
	}
	result["sha256"], result["phase_start_ms"] = files, phases
}

// Pace the compressed representation independently of the decoded sink.
type pacedSource struct {
	io.Reader
	start                time.Time
	sent, bytesPerSecond int64
}

func (s *pacedSource) Read(p []byte) (int, error) {
	n, err := s.Reader.Read(p)
	s.sent += int64(n)
	due := time.Duration(float64(s.sent) / float64(s.bytesPerSecond) * float64(time.Second))
	time.Sleep(time.Until(s.start.Add(due)))
	return n, err
}

func replayStream(t *testing.T, a *Artifact, cfg replayConfig, start time.Time, result map[string]any) {
	result["input_mib_s"] = cfg.InputRate
	var gets atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gets.Add(1) != 1 || r.Method != "GET" || r.URL.Path != "/image.tar.gz" {
			http.Error(w, "unexpected request", 409)
			return
		}
		f, err := os.Open(a.Path)
		if err != nil {
			t.Error(err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Length", strconv.FormatInt(a.Size, 10))
		var src io.Reader = f
		if cfg.InputRate > 0 {
			src = &pacedSource{Reader: f, start: time.Now(), bytesPerSecond: cfg.InputRate << 20}
		}
		if _, err = io.Copy(w, src); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	budget := int64(trialQueue)
	if trial.mode == "pipe" {
		budget = trialBudget
	}
	req := StreamRequest{Version: 1, ChipFamily: "k3", SourceURL: server.URL + "/image.tar.gz", ArchiveSHA256: a.SHA256, MemoryBudget: budget}
	s, err := replayOpen(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		s.stop()
		for range s.items {
		}
	}()
	head, ok := <-s.items
	if !ok {
		t.Fatal("no partition table", s.err)
	}
	want, err := replayImages(head)
	if err != nil || len(want) == 0 {
		t.Fatal("no payloads", err)
	}
	if s.limit != trialQueue {
		t.Fatal("unexpected queue size, refusing an unmatched comparison")
	}
	s.maxRun = nativeBulkChunk
	s.setImages(want)
	zero := make([]byte, 1<<20)
	digests := map[string]hash.Hash{}
	offsets := map[string]int64{}
	received := map[string]string{}
	var raw, zeros, peak int64
	for item := range s.items {
		name := item.member
		if !want[name] || received[name] != "" {
			t.Fatal("unexpected member")
		}
		if digests[name] == nil {
			digests[name] = sha256.New()
		}
		if item.memberEnd {
			if offsets[name] != item.size {
				t.Fatal("member size mismatch")
			}
			received[name] = fmt.Sprintf("%x", digests[name].Sum(nil))
			continue
		}
		if item.offset != offsets[name] {
			t.Fatal("out of order block")
		}
		if raw+zeros == 0 {
			result["first_block_ms"] = time.Since(start).Milliseconds()
		}
		started := time.Now()
		n := int64(len(item.data))
		digests[name].Write(item.data)
		for left := item.zero; left > 0; left -= int64(len(zero)) {
			digests[name].Write(zero[:min(left, int64(len(zero)))])
		}
		raw += n
		zeros += item.zero
		offsets[name] += n + item.zero
		if cfg.Rate > 0 {
			time.Sleep(time.Until(started.Add(time.Duration(n * 1e9 / (cfg.Rate << 20)))))
		}
		s.budget.mu.Lock()
		peak = max(peak, s.limit-s.budget.free)
		s.budget.mu.Unlock()
		if item.cost > 0 {
			s.budget.release(item.cost)
		}
	}
	if s.err != nil {
		t.Fatal(s.err)
	}
	if gets.Load() != 1 || s.received != a.Size || s.archive != a.SHA256 || s.limit != s.budget.free {
		t.Fatal("transport, archive or queue mismatch")
	}
	checked := 0
	for name := range want {
		if received[name] == "" || s.digests[name] != received[name] {
			t.Fatal("reconstructed payload differs from source")
		}
		if expected := s.sums[name]; expected != "" {
			checked++
			if s.digests[name] != expected {
				t.Fatal("package SHA-256 mismatch")
			}
		} else if md5 := s.md5s[name]; md5 != "" {
			checked++
			if s.md5Digests[name] != md5 {
				t.Fatal("package MD5 mismatch")
			}
		}
	}
	result["package_checks"] = checked
	result["gets"], result["sha256"] = gets.Load(), received
	result["nonzero_run_bytes"], result["zero_run_bytes"], result["peak_queue_bytes"] = raw, zeros, peak
}
