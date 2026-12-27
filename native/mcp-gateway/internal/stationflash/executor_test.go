package stationflash

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Both child processes inherit stdout. The reader cannot see EOF while
// either is alive, even if the root worker has already been reaped.
func TestExecutorCancelProcessTree(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	worker := func(mode string) *exec.Cmd {
		return exec.Command(exe, "-test.run=^TestExecutorCancelProcessTree$", "--", mode)
	}
	if i := slices.Index(os.Args, "--"); i >= 0 && len(os.Args) == i+2 {
		switch os.Args[i+1] {
		case "worker":
			child := worker("descendant")
			child.Stdout = os.Stdout
			if child.Run() != nil {
				os.Exit(1)
			}
			os.Exit(0)
		case "descendant":
			fmt.Println("ready")
			time.Sleep(10 * time.Second)
			os.Exit(1)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var stopped time.Time
	var drained bool
	_, err = runProgram(ctx, worker("worker"), func(r io.Reader) (Document, error) {
		lines := bufio.NewScanner(r)
		if !lines.Scan() || lines.Text() != "ready" {
			return nil, errors.New("descendant not started")
		}
		stopped = time.Now()
		cancel()
		drained = !lines.Scan() && lines.Err() == nil
		return nil, lines.Err()
	})
	if stopped.IsZero() || !drained || time.Since(stopped) > 3*time.Second {
		t.Fatalf("cancellation did not drain the whole process tree: %v", err)
	}
	if !errors.Is(err, context.Canceled) {
		// A Linux container without a reaper can leave the orphan as
		// a zombie. In that case the resource must stay reserved.
		var failure *Failure
		if runtime.GOOS != "linux" || !errors.As(err, &failure) || !failure.CleanupUnknown {
			t.Fatalf("unconfirmed stop: %v", err)
		}
	}
}

func TestFlashExecutorRejectsBadStreams(t *testing.T) {
	result := `{"event":"result","result":{}}` + "\n"
	for name, raw := range map[string]string{
		"none": "", "malformed": "{", "unknown": "{\"event\":\"ok\"}\n" + result,
		"duplicate_key":    `{"event":"result","result":{},"result":{}}`,
		"missing_object":   `{"event":"result","result":true}`,
		"large":            strings.Repeat(" ", 256<<10) + result,
		"duplicate_result": result + result,
		"after":            result + `{"event":"phase"}`,
		"secret":           `{"event":"result","result":{"more":[{"client-Secret":"example"}]}}`,
		"invalid_sequence": `{"event":"sequence-step"}` + "\n" + result,
		"bad_encoding":     "\xff" + result,
		"host_text":        `{"event":"error","code":"bad","diagnostic":"PRIVATE"}`,
	} {
		t.Run(name, func(t *testing.T) {
			if got, e := readEvents(strings.NewReader(raw), "discover", nil); got != nil || e == nil || strings.Contains(e.Error(), "PRIVATE") {
				t.Fatalf("%v %v", got, e)
			}
		})
	}
}

func TestStreamBufferDiagnostic(t *testing.T) {
	for _, op := range []string{"stream-flash", "prepare-image", "execute"} {
		var f Failure
		f.Code = "flash-operation-failed"
		f.diagnostic(op, "reading Fastboot download buffer: /private-detail")
		if (f.Code == "stream-buffer-unverified") != (op == "stream-flash") || strings.Contains(f.Message, "private-detail") || len(f.DiagnosticID) != 12 {
			t.Fatalf("unexpected %s diagnostic: %+v", op, f)
		}
	}
}

func TestImageCacheFailureRequiresKnownHostDiagnostic(t *testing.T) {
	const quota = "image expansion/cache budget exceeded"
	for _, tc := range []struct {
		op, code, message string
		match             bool
	}{
		{"prepare-image", "capacity-mismatch", quota, true},
		{"prepare-directory", "capacity-mismatch", "prepared image exceeds cache quota", true},
		{"stream-flash", "capacity-mismatch", quota, false},
		{"flash", "capacity-mismatch", quota, false},
		{"prepare-image", "image-invalid", quota, false},
		{"prepare-image", "capacity-mismatch", quota + " /PRIVATE", false},
		{"prepare-image", "capacity-mismatch", "target disk is too small", false},
	} {
		raw := `{"event":"error","code":"` + tc.code + `","message":"` + tc.message + `"}`
		_, err := readEvents(strings.NewReader(raw), tc.op, nil)
		var failure *Failure
		if !errors.As(err, &failure) || len(failure.DiagnosticID) != 12 || strings.Contains(err.Error(), tc.message) ||
			(failure.Code == "image-cache-quota") != tc.match || strings.Contains(err.Error(), "控制机") != tc.match {
			t.Fatalf("unexpected diagnostic for %+v: %+v", tc, failure)
		}
	}
}

func TestFlashExecutorRunsProtectedRequest(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("shell fixture")
	}
	for _, action := range []string{"ok", "bad_exit", "timeout", "silent_stall", "after", "report_error", "inherited_fd"} {
		t.Run(action, func(t *testing.T) {
			base := t.TempDir()
			script := filepath.Join(base, "executor")
			body := `#!/bin/sh
set -eu
test "$2" = --request
test "$(stat -c %a "$3")" = 600
test "$(cat "$3")" = '{"version":1}'
test -z "${TEST_FLASH_SECRET:-}"
echo '{"event":"phase","phase":"reading"}'
case "$1" in
    timeout|report_error) exec sleep 30 ;;
    silent_stall) exec 1>&- ; exec sleep 30 ;;
    inherited_fd) sleep 30 & ;;
esac
echo '{"event":"result","result":{"devices":[]}}'
case "$1" in
    bad_exit) exit 1 ;;
    after) echo '{"event":"phase"}' ;;
esac
`
			if runtime.GOOS == "darwin" {
				body = strings.Replace(body, "stat -c %a", "stat -f %Lp", 1)
			}
			if e := os.WriteFile(script, []byte(body), 0700); e != nil {
				t.Fatal(e)
			}
			t.Setenv("TEST_FLASH_SECRET", "redacted")
			run := Executor(script, base)
			timeout := 5 * time.Second
			if action == "timeout" || action == "silent_stall" {
				// The deadline includes launching sh, stat and cat. On a cold Mac
				// these can take longer than 150 ms before the first phase.
				timeout = time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			events := 0
			denied := errors.New("event save refused")
			started := time.Now()
			result, e := run(ctx, action, Document{"version": 1}, func(d Document) error {
				if d["phase"] != "reading" {
					t.Errorf("bad phase")
				}
				events++
				if action == "report_error" {
					return denied
				}
				return nil
			})
			if events != 1 || time.Since(started) > 3*time.Second {
				t.Fatalf("%d %v", events, e)
			}
			switch action {
			case "ok":
				if e != nil || result["devices"] == nil {
					t.Fatal(e)
				}
			case "inherited_fd":
				var f *Failure
				if e != nil && (!errors.As(e, &f) || !f.CleanupUnknown) {
					t.Fatal(e)
				}
			case "report_error":
				if !errors.Is(e, denied) {
					t.Fatal(e)
				}
			case "timeout":
				if !errors.Is(e, context.DeadlineExceeded) {
					t.Fatal(e)
				}
			default:
				if e == nil || result != nil {
					t.Fatal("accepted failed executor")
				}
			}
			entries, e := os.ReadDir(filepath.Join(base, "requests"))
			if len(entries) > 0 || e != nil {
				t.Fatal("request left behind", e)
			}
		})
	}
}
