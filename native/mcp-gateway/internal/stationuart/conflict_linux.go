package stationuart

import (
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Inspect descriptors once per discovery pass, never by opening a UART. Only
// inspect fdinfo and comm for matches. Cross-user descriptors can be hidden.
func ExternalReaders(ports []Port) map[Port]*Conflict {
	return externalReaders(ports, "/proc", "/run/lock")
}

func externalReaders(ports []Port, proc, locks string) map[Port]*Conflict {
	if len(ports) == 0 {
		return nil
	}
	found := make(map[Port]*Conflict)
	paths := make(map[string]Port)
	for _, p := range ports {
		paths[p.Device] = p
	}
	processes, _ := os.ReadDir(proc)
	for _, process := range processes {
		pid, err := strconv.Atoi(process.Name())
		if err != nil || pid <= 0 || pid == os.Getpid() {
			continue
		}
		dir := filepath.Join(proc, process.Name())
		fds, err := os.ReadDir(filepath.Join(dir, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			link := filepath.Join(dir, "fd", fd.Name())
			path, _ := os.Readlink(link)
			p, ok := paths[path]
			if !ok || found[p] != nil {
				continue
			}
			if !readableFD(filepath.Join(dir, "fdinfo", fd.Name())) {
				continue
			}
			if id, char, err := characterIdentity(link); err == nil && char && id == p.Identity {
				found[p] = processConflict(dir, pid, "reader")
			}
		}
	}
	for _, p := range ports {
		if found[p] != nil {
			continue
		}
		if c := lockHolder(proc, filepath.Join(locks, "LCK.."+filepath.Base(p.Device))); c != nil {
			found[p] = c
		}
	}
	return found
}

func readableFD(path string) bool {
	info, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(info), "\n") {
		if value, ok := strings.CutPrefix(line, "flags:"); ok {
			flags, err := strconv.ParseUint(strings.TrimSpace(value), 8, 64)
			return err == nil && flags&unix.O_PATH == 0 && flags&unix.O_ACCMODE != unix.O_WRONLY
		}
	}
	return false
}

func processConflict(dir string, pid int, kind string) *Conflict {
	data, _ := os.ReadFile(filepath.Join(dir, "comm"))
	name := strings.TrimSpace(string(data))
	if strings.ContainsAny(name, "\r\n") {
		name = ""
	}
	return &Conflict{Kind: kind, PID: pid, Process: name}
}

// UUCP locks are advisory and can outlive the port. Pin a regular file first:
// /run/lock is writable by other users and may contain FIFOs or symlinks.
func lockHolder(proc, path string) *Conflict {
	fd, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size < 1 || st.Size > 32 {
		return nil
	}
	f, err := os.Open("/proc/self/fd/" + strconv.Itoa(fd))
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 33))
	if err != nil || len(b) > 32 {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 || pid == os.Getpid() {
		return nil
	}
	dir := filepath.Join(proc, strconv.Itoa(pid))
	info, err := os.Stat(dir)
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != st.Uid {
		return nil
	}
	// A readable fd directory without a matching reader supersedes a stale lock.
	if _, err := os.ReadDir(filepath.Join(dir, "fd")); !os.IsPermission(err) {
		return nil
	}
	return processConflict(dir, pid, "lock")
}
