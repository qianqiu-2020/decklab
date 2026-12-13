//go:build decklab_registry_slice

package stationwindows

import (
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
