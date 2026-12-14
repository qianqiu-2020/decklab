package flashplan

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type interruptedInput struct{ err error }

func (i interruptedInput) Read([]byte) (int, error) { return 0, i.err }

// Run in a different process from the timed cases.
func TestDecoderGuards(t *testing.T) {
	loadReplay(t)
	trial.mode = "pipe"
	raw := bytes.Repeat([]byte("payload"), 1000)
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	if _, err := gz.Write(raw); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	trial.archiveSHA = fmt.Sprintf("%x", sha256.Sum256(data))

	fallback := func(limit int64) {
		t.Helper()
		s := &streamSource{budget: newByteBudget(limit), limit: limit, cancel: func() {}}
		r, err := s.openURLReader(bytes.NewReader(data), trial.archiveSHA)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		if _, ok := r.(*nativeReader); ok || s.limit != limit || s.budget.free != limit {
			t.Fatal("unexpected admission")
		}
		got, err := io.ReadAll(r)
		if err != nil || !bytes.Equal(got, raw) {
			t.Fatal("fallback lost data", err)
		}
	}
	fallback(1024 << 20)
	fallback(1280 << 20)
	saved := trial
	trial.binary = t.TempDir() + "/absent"
	fallback(trialBudget)
	trial = saved
	trial.binarySHA = strings.Repeat("0", 64)
	fallback(trialBudget)
	trial = saved
	trial.group = ""
	fallback(trialBudget)
	trial = saved

	// A stalled input must not pin a second decoder or block cancellation.
	p, w := io.Pipe()
	defer w.Close()
	first := startNative(p, trial.archiveSHA, func() { p.Close() })
	if first == nil {
		t.Fatal("native helper unavailable, check binary pin and delegated cgroup")
	}
	defer first.Close()
	fallback(trialBudget)
	done := make(chan error, 1)
	go func() { done <- first.Close() }()
	select {
	case err := <-done:
		if err == nil || first.cmd.ProcessState == nil {
			t.Fatal("decoder not stopped")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancellation stalled")
	}

	badCRC := bytes.Clone(data)
	badCRC[len(data)-8] ^= 1
	for name, sample := range map[string][]byte{
		"valid": data, "CRC": badCRC, "short footer": data[:len(data)-1],
		"no footer": data[:len(data)-8], "cut stream": data[:len(data)-15],
	} {
		trial.archiveSHA = fmt.Sprintf("%x", sha256.Sum256(sample))
		r := startNative(bytes.NewReader(sample), trial.archiveSHA, nil)
		if r == nil {
			t.Fatal("native slot not released")
		}
		got, err := io.ReadAll(r)
		closeErr := r.Close()
		if name == "valid" {
			if err != nil || closeErr != nil || !bytes.Equal(got, raw) {
				t.Fatal("invalid native output", err)
			}
		} else if err == nil || closeErr == nil {
			t.Fatalf("accepted invalid stream: %s", name)
		}
	}

	truncated := data[:len(data)-1]
	trial.archiveSHA = fmt.Sprintf("%x", sha256.Sum256(truncated))
	failure := errors.New("input interrupted")
	r := startNative(io.MultiReader(bytes.NewReader(truncated), interruptedInput{failure}), trial.archiveSHA, nil)
	if r == nil {
		t.Fatal("native helper unavailable")
	}
	defer r.Close()
	if _, err := io.ReadAll(r); !errors.Is(err, failure) {
		t.Fatal("lost upstream error", err)
	}
}
