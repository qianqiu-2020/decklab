//go:build decklab_registry_slice

package stationtransfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationshell"
)

func TestSealedSerialInput(t *testing.T) {
	for _, tc := range []struct {
		name, helpers string
		size          int
		compact       bool
	}{
		{"single", "wc base64 sha256sum", 1, true},
		{"full", "wc base64 sha256sum gzip", 4096, true},
		{"no-gzip", "wc base64 sha256sum", 4096, false},
		{"portable-hash", "wc base64 dd tr", 1348, false},
		{"portable-octal", "wc sha256sum", 2049, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, tc.size)
			for i := range data {
				data[i] = byte(i*71 + i/23)
			}
			expected := fmt.Sprintf("%x", sha256.Sum256(data))
			path := stationshell.InputPath(newID())
			defer os.Remove(path)
			original := limitedShell(t, "/bin/sh", stageTools+tc.helpers)
			calls := 0
			link := Link{MaxBatch: 4096, Eval: func(ctx context.Context, code string, timeout time.Duration) (string, error) {
				calls++
				return original.Eval(ctx, code, timeout)
			}}
			tr, err := PutInput(t.Context(), link, path, data, expected)
			if tr != nil {
				defer tr.Abort(t.Context())
			}
			if err != nil || tr == nil || !tr.finished || tr.Offset != int64(len(data)) || tr.SHA256 != expected || (calls == 1) != tc.compact {
				t.Fatal("receipt", err, calls)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, data) {
				t.Fatal("file mismatch", err)
			}
			if _, err = os.Lstat(tr.dir); !os.IsNotExist(err) {
				t.Fatal("orphan stage")
			}
		})
	}
}

func TestSealedInputRejectsBeforeWrite(t *testing.T) {
	path := stationshell.InputPath(newID())
	data := []byte("check the original input")
	want := fmt.Sprintf("%x", sha256.Sum256(data))
	link := Link{MaxBatch: InputBatch, Eval: func(context.Context, string, time.Duration) (string, error) {
		t.Fatal("unexpected write")
		return "", nil
	}}
	for _, tc := range []struct {
		path string
		data []byte
		hash string
	}{
		{"/tmp/not-command-input", data, want},
		{path + ";", data, want},
		{path, data, strings.Repeat("f", 64)},
		{path, nil, fmt.Sprintf("%x", sha256.Sum256(nil))},
		{path, make([]byte, InputBatch+1), fmt.Sprintf("%x", sha256.Sum256(make([]byte, InputBatch+1)))},
	} {
		if tr, err := PutInput(t.Context(), link, tc.path, tc.data, tc.hash); tr != nil || err == nil {
			t.Fatal("invalid source accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if tr, err := PutInput(ctx, link, path, data, want); tr != nil || err == nil {
		t.Fatal("cancelled before start")
	}
}

func TestSealedInputMissingTool(t *testing.T) {
	for _, mode := range []string{"absent", "existing", "link", "stage", "mixed", "unknown", "lost", "bad-proof", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := stationshell.InputPath(newID())
			data := []byte("existing command input")
			if mode == "existing" {
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(path)
			}
			if mode == "link" {
				if err := os.Symlink("missing", path); err != nil {
					t.Fatal(err)
				}
				defer os.Remove(path)
			}
			limited := limitedShell(t, "/bin/sh", "")
			calls := 0
			link := Link{MaxBatch: InputBatch, Eval: func(ctx context.Context, script string, timeout time.Duration) (string, error) {
				calls++
				if calls == 1 {
					switch mode {
					case "mixed":
						return "SD_MISSING=wc\nSD_OK=1\n", nil
					case "unknown":
						return "SD_MISSING=other\n", nil
					case "cancel":
						cancel()
						return "SD_MISSING=wc\n", nil
					}
					return limited.Eval(ctx, script, timeout)
				}
				if calls != 2 || !strings.Contains(script, "SD_ABSENT=") || strings.Contains(script, "rm ") {
					t.Fatal("unexpected check")
				}
				switch mode {
				case "stage":
					_, suffix, ok := strings.Cut(script, "SD_ABSENT=")
					id, _, _ := strings.Cut(suffix, ";")
					if !ok || !inputTarget.MatchString(stationshell.InputPath(id)) {
						t.Fatal("unexpected check tag")
					}
					stage := "/tmp/.decklab-" + id + ".part"
					if err := os.Mkdir(stage, 0700); err != nil {
						t.Fatal(err)
					}
					defer os.Remove(stage)
				case "lost":
					return "", context.DeadlineExceeded
				case "bad-proof":
					return "SD_ABSENT=" + newID() + "\n", nil
				}
				return limited.Eval(ctx, script, timeout)
			}}
			tr, err := PutInput(ctx, link, path, data, fmt.Sprintf("%x", sha256.Sum256(data)))
			absent := InputAbsent(err)
			one := mode == "mixed" || mode == "unknown" || mode == "cancel"
			if tr != nil || err == nil || absent != (mode == "absent") || (calls == 1) != one {
				t.Fatal("unexpected recovery", mode, calls, absent)
			}
			if mode == "existing" {
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Fatal("replaced existing input")
				}
			} else if mode == "link" {
				if got, err := os.Readlink(path); err != nil || got != "missing" {
					t.Fatal("replaced existing link")
				}
			} else if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("unexpected input")
			}
		})
	}
}

func TestSealedInputNeverReplay(t *testing.T) {
	for _, mode := range []string{"lost", "partial", "bad-hash", "stale", "mixed", "duplicate", "existing", "symlink", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			path := stationshell.InputPath(newID())
			defer os.Remove(path)
			data := []byte("verified but not executed")
			want := fmt.Sprintf("%x", sha256.Sum256(data))
			if mode == "existing" {
				if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "symlink" {
				if err := os.Symlink("absent", path); err != nil {
					t.Fatal(err)
				}
			}
			var limited Link
			if mode == "cancel" {
				limited = limitedShell(t, "/bin/sh", stageTools+"wc sha256sum")
			}
			calls := 0
			link := Link{MaxBatch: InputBatch, Eval: func(ctx context.Context, code string, timeout time.Duration) (string, error) {
				calls++
				if calls > 1 {
					t.Fatal("unexpected second command")
				}
				if mode == "cancel" {
					out, err := limited.Eval(ctx, code, timeout)
					if err != nil || !strings.HasPrefix(out, "SD_STREAM=") {
						t.Fatal("expected a pre-write capability response", err)
					}
					cancel()
					return out, nil
				}
				out, err := eval(ctx, code, timeout)
				if err != nil {
					t.Fatal(err)
				}
				switch mode {
				case "lost":
					return "", context.DeadlineExceeded
				case "partial":
					return "SD_OK=1\n", nil
				case "bad-hash":
					return strings.Replace(out, want, strings.Repeat("0", 64), 1), nil
				case "stale":
					return "SD_STREAM=" + newID() + "\n", nil
				case "mixed":
					return "SD_ERROR=stage\n" + out, nil
				case "duplicate":
					return out + out, nil
				}
				return out, nil
			}}
			if tr, err := PutInput(ctx, link, path, data, want); err == nil || tr != nil || calls != 1 {
				t.Fatal("unexpected acceptance or cleanup", err, calls)
			}
			switch mode {
			case "cancel":
				if _, err := os.Lstat(path); !os.IsNotExist(err) {
					t.Fatal("published after cancellation")
				}
			case "symlink":
				if dst, err := os.Readlink(path); err != nil || dst != "absent" {
					t.Fatal("overwrote symlink")
				}
			default:
				if mode == "existing" {
					data = []byte("original")
				}
				if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, data) {
					t.Fatal("unexpected target content")
				}
			}
		})
	}
}
