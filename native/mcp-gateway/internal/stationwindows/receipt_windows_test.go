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
			j, err := b.Begin(base, 42, nil)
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

func TestReloadReceiptSharing(t *testing.T) {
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
				h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
				if err != nil {
					t.Fatal(err)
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
				_, err := Reload(ctx, base)
				if err == nil || ctx.Err() == context.DeadlineExceeded || (mode == "cancelled" && !errors.Is(err, context.Canceled)) {
					t.Fatal("expected bounded refusal without a receipt", err)
				}
				if _, err := os.Lstat(filepath.Join(base, reload)); !os.IsNotExist(err) {
					t.Fatal("unexpected request for an unreadable station")
				}
				return
			}

			done := make(chan error, 1)
			go func() {
				_, err := Reload(ctx, base)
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
					id, _ = read(base, reload)["id"].(string)
				}
			}
			// An in-flight request must survive another temporary read denial.
			release = hold()
			time.Sleep(220 * time.Millisecond)
			release()
			if err := write(base, receipt, record{"run_id": run, "state": "running", "reload_id": id, "reload_result": "applied"}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil || read(base, reload)["id"] != id || read(base, reload)["run_id"] != run {
				t.Fatal("lost or replaced the original request", err)
			}
		})
	}
}
