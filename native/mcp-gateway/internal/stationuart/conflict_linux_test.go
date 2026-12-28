package stationuart

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestSerialDriverRejectsBusyAlias(t *testing.T) {
	_, req := newTestPTY(t)
	alias := filepath.Join(t.TempDir(), "controller")
	if err := os.Symlink(req.Path, alias); err != nil {
		t.Fatal(err)
	}
	req.Path = alias
	reader, err := os.Open(req.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	cmd := exec.CommandContext(t.Context(), "sleep", "30")
	cmd.ExtraFiles = []*os.File{reader}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	reader.Close()
	port, err := OpenDriverPort(req, time.Second)
	if err == nil {
		port.Close()
	}
	if !errors.Is(err, unix.EBUSY) {
		t.Fatalf("opened an alias of a port another process is reading, got %v", err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	port, err = OpenDriverPort(req, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	port.Close()
}

func TestExternalReaders(t *testing.T) {
	_, req := newTestPTY(t)
	p := Port{Key: "slot", Device: req.Path, Identity: req.Identity}
	proc, locks := t.TempDir(), t.TempDir()
	pid := os.Getpid() + 1
	dir := filepath.Join(proc, strconv.Itoa(pid))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"fd", "fdinfo"} {
		must(os.MkdirAll(filepath.Join(dir, d), 0700))
	}
	must(os.Symlink(req.Path, filepath.Join(dir, "fd", "3")))
	must(os.WriteFile(filepath.Join(dir, "comm"), []byte("minicom\n"), 0600))
	lock := filepath.Join(locks, "LCK.."+filepath.Base(p.Device))
	check := func(want string) {
		t.Helper()
		got := externalReaders([]Port{p}, proc, locks)[p]
		if want == "" && got == nil {
			return
		}
		if got == nil || got.Kind != want || got.PID != pid || got.Process != "minicom" {
			t.Fatalf("want %q, got %+v", want, got)
		}
	}
	flags := func(v string) {
		must(os.WriteFile(filepath.Join(dir, "fdinfo", "3"), []byte("pos:\t0\nflags:\t"+v+"\n"), 0600))
	}
	flags("0100002")
	check("reader")
	p.Identity[1]++
	check("")
	p.Identity = req.Identity
	flags("0100001")
	check("")
	flags("010000000")
	check("")
	must(os.WriteFile(lock, []byte("  "+strconv.Itoa(pid)+"\n"), 0600))
	check("") // readable fd list supersedes a stale lock
	if os.Geteuid() != 0 {
		must(os.Chmod(filepath.Join(dir, "fd"), 0000))
		defer os.Chmod(filepath.Join(dir, "fd"), 0700)
		check("lock")
		must(os.WriteFile(lock, []byte("9999999"), 0600))
		check("")
		must(os.Remove(lock))
		must(unix.Mkfifo(lock, 0600))
		check("")
		must(os.Remove(lock))
		must(os.Symlink(filepath.Join(dir, "comm"), lock))
		check("")
	}
}
