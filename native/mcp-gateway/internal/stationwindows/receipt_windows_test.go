//go:build decklab_registry_slice

package stationwindows

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"decklab/mcp-gateway/internal/stationowner"
)

func TestWindowsBusyReceipt(t *testing.T) {
	for _, mode := range []string{"temporary", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			base := t.TempDir()
			path := filepath.Join(base, receipt)
			b := Bootstrap{RunID: random(16)}
			j, err := b.Begin(base, 42)
			if err != nil {
				t.Fatal(err)
			}
			// Hold a reader that allows other readers but denies replacement.
			p, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
				nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
			if err != nil {
				t.Fatal(err)
			}
			var released chan error
			if mode == "temporary" {
				released = make(chan error, 1)
				time.AfterFunc(75*time.Millisecond, func() { released <- windows.CloseHandle(h) })
			}
			err = j.Publish(record{"state": "stopped"})
			if released != nil {
				if e := <-released; e != nil {
					t.Fatal(e)
				}
				if err != nil || read(base, receipt)["state"] != "stopped" {
					t.Fatal("temporary lock prevented publication", err)
				}
			} else {
				busy := stationowner.RecordBusy(path, err)
				if e := windows.CloseHandle(h); e != nil {
					t.Fatal(e)
				}
				var link *os.LinkError
				if !busy || !errors.As(err, &link) || read(base, receipt)["state"] != "starting" {
					t.Fatal("lost original record or rename error", err)
				}
			}
			if files, e := os.ReadDir(base); e != nil || len(files) != 1 {
				t.Fatal("left temporary files", e)
			}
		})
	}
}

func TestWindowsReceiptRetryScope(t *testing.T) {
	path := filepath.Join(t.TempDir(), receipt)
	for _, err := range []error{
		&os.PathError{Op: "open", Path: path, Err: windows.ERROR_SHARING_VIOLATION},
		&os.LinkError{Op: "rename", New: path + ".other", Err: windows.ERROR_SHARING_VIOLATION},
		&os.LinkError{Op: "rename", New: path, Err: windows.ERROR_ACCESS_DENIED},
		&os.LinkError{Op: "rename", New: path, Err: windows.ERROR_DISK_FULL},
	} {
		if stationowner.RecordBusy(path, err) {
			t.Fatal("retry outside the failed record replacement", err)
		}
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if !stationowner.RecordBusy(path, &os.LinkError{Op: "rename", New: path, Err: windows.ERROR_ACCESS_DENIED}) {
		t.Fatal("missed a reader that released its handle before the access check")
	}
}

func TestStopReceiptSharing(t *testing.T) {
	for _, mode := range []string{"released", "persistent", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			base, run := t.TempDir(), random(16)
			if err := write(base, receipt, record{"run_id": run, "backend_pid": 42, "state": "running"}); err != nil {
				t.Fatal(err)
			}
			hold := func() func() {
				p, err := windows.UTF16PtrFromString(filepath.Join(base, receipt))
				if err != nil {
					t.Fatal(err)
				}
				// An exclusive reader can still allow os.Open in an elevated
				// session. Hold a writer so the receipt really is unreadable.
				h, err := windows.CreateFile(p, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadFile(filepath.Join(base, receipt)); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					windows.CloseHandle(h)
					t.Fatal("expected a sharing violation before the stop request", err)
				}
				return func() {
					if err := windows.CloseHandle(h); err != nil {
						t.Error(err)
					}
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			release := hold()
			if mode != "released" {
				defer release()
				if mode == "cancelled" {
					time.AfterFunc(20*time.Millisecond, cancel)
				}
				err := Stop(ctx, base)
				if err == nil || ctx.Err() == context.DeadlineExceeded || (mode == "cancelled" && !errors.Is(err, context.Canceled)) {
					t.Fatal("expected bounded refusal without a receipt", err)
				}
				if _, err := os.Lstat(filepath.Join(base, shutdown)); !os.IsNotExist(err) {
					t.Fatal("unexpected request for an unreadable station")
				}
				return
			}

			done := make(chan error, 1)
			go func() {
				err := Stop(ctx, base)
				done <- err
			}()
			time.Sleep(75 * time.Millisecond)
			release()
			var id string
			for id == "" {
				select {
				case err := <-done:
					t.Fatal("did not wait for the receipt", err)
				case <-time.After(10 * time.Millisecond):
					id, _ = read(base, shutdown)["id"].(string)
				}
			}
			// An in-flight request must survive another temporary read denial.
			release = hold()
			time.Sleep(220 * time.Millisecond)
			release()
			if err := write(base, receipt, record{"run_id": run, "state": "stopped", "shutdown_id": id, "shutdown_result": "accepted"}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || read(base, shutdown)["id"] != id || read(base, shutdown)["run_id"] != run {
				t.Fatal("lost or replaced the original request", err)
			}
		})
	}
}
