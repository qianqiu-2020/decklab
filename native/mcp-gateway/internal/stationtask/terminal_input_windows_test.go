//go:build decklab_registry_slice

package stationtask

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestTerminalInputWindowsShortPath(t *testing.T) {
	audit := terminalAuditFixture(t, 17, true)
	root := filepath.Join(filepath.Dir(audit.files.directory), "Audit workspace")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	p, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, 32768)
	n, err := syscall.GetShortPathName(p, &buf[0], uint32(len(buf)))
	if err != nil || n == 0 || n >= uint32(len(buf)) {
		t.Fatalf("GetShortPathName: %v (%d)", err, n)
	}
	short := syscall.UTF16ToString(buf[:n])
	if strings.EqualFold(short, root) {
		t.Skip("filesystem did not generate an 8.3 alias")
	}
	audit.files.directory = filepath.Join(short, filepath.Base(audit.files.directory))
	ticket := terminalAuditPrepare(t, audit, "BOARD-A")
	if _, ok := audit.checkTicket("BOARD-A", ticket); !ok {
		t.Fatal("short path did not yield a per-board ticket")
	}
	terminalAuditRecord(t, audit, "BOARD-A", ticket, "pwd")
	rows := terminalAuditCommandRows(t, audit, "BOARD-A")
	if len(rows) != 1 || rows[0].Command != "pwd" || rows[0].UseCount != 1 {
		t.Fatalf("short path lost the recorded command: %+v", rows)
	}
}

func TestTerminalInputWindowsRejectsUnsafePaths(t *testing.T) {
	for _, kind := range []string{"junction", "-wal", "-shm"} {
		t.Run(kind, func(t *testing.T) {
			audit := terminalAuditFixture(t, 17, true)
			root := filepath.Dir(audit.files.directory)
			target := filepath.Join(root, "target")
			if err := os.Mkdir(target, 0700); err != nil {
				t.Fatal(err)
			}
			audit.files.directory = filepath.Join(target, filepath.Base(audit.files.directory))
			ticket := terminalAuditPrepare(t, audit, "BOARD-A")
			key, ok := audit.checkTicket("BOARD-A", ticket)
			if !ok {
				t.Fatal("invalid fixture ticket")
			}
			if kind == "junction" {
				// A real shard below a junction must fail even if its identity matches.
				cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", "junction", "target")
				cmd.Dir = root
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("create junction: %v %s", err, out)
				}
				audit.files.directory = filepath.Join(root, "junction", filepath.Base(audit.files.directory))
			}
			path, err := audit.files.path(key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatal(err)
			}
			if kind != "junction" {
				// prepare has closed the only shard connection.
				if err := os.Remove(path + kind); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				if err := os.Mkdir(path+kind, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := audit.files.check(key); err == nil {
				t.Fatal("unsafe path reached SQLite admission")
			}
			for _, req := range []terminalInputAuditRequest{
				{Action: "prepare", Serial: "BOARD-A"},
				{Action: "record", Serial: "BOARD-A", AuditKey: ticket, SID: "serial", Actor: "web"},
				{Action: "commands", Serial: "BOARD-A"},
			} {
				if _, err := audit.handle(t.Context(), req); !errors.Is(err, terminalAuditUnavailable) {
					t.Fatalf("%s did not reject unsafe path: %v", req.Action, err)
				}
			}
		})
	}
}
