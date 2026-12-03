//go:build linux && decklab_registry_slice

package stationentry

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func openRegistryParent(base string, attach registryAttach) (*registryParent, error) {
	if attach.GuardHandle > 1<<31-1 || attach.ParentWatch > 1<<31-1 {
		return nil, errors.New("invalid Linux registry parent descriptors")
	}
	guardFD, watcher := int(attach.GuardHandle), int(attach.ParentWatch)
	if guardFD <= 2 || watcher <= 2 || guardFD == watcher {
		return nil, errors.New("invalid Linux registry parent descriptors")
	}
	guard := os.NewFile(attach.GuardHandle, "station-registry-guard")
	if guard == nil {
		return nil, errors.New("invalid Linux collector lock descriptor")
	}
	closeParent := func() error {
		return errors.Join(guard.Close(), unix.Close(watcher))
	}
	parent := &registryParent{
		confirm: func() error {
			// Read the exact open file description's locks from the kernel.
			// A descriptor separately opened on the right inode does not
			// hold this flock. Trying to acquire the lock here would not
			// distinguish legitimate inheritance from an unlocked file.
			info, err := guard.Stat()
			current, pathErr := registryFileIdentity(filepath.Join(base, ".collector-owner.lock"))
			if err != nil || pathErr != nil || !os.SameFile(info, current) ||
				!fdInfoHas(guardFD, func(fields []string) bool {
					return len(fields) == 9 && fields[0] == "lock:" &&
						fields[2] == "FLOCK" && fields[3] == "ADVISORY" && fields[4] == "WRITE" &&
						fields[5] == strconv.Itoa(attach.ParentPID) && fields[7] == "0" && fields[8] == "EOF"
				}) {
				return errors.New("collector parent does not hold the inherited flock")
			}
			if os.Getppid() != attach.ParentPID || !fdInfoHas(watcher, func(fields []string) bool {
				return len(fields) == 2 && fields[0] == "Pid:" && fields[1] == strconv.Itoa(attach.ParentPID)
			}) || unix.PidfdSendSignal(watcher, 0, nil, 0) != nil {
				return errors.New("registry parent lifetime is not an inherited live pidfd")
			}
			return nil
		},
		wait: func(ctx context.Context) error {
			fds := []unix.PollFd{{Fd: int32(watcher), Events: unix.POLLIN}}
			for ctx.Err() == nil {
				_, err := unix.Poll(fds, 50)
				if errors.Is(err, unix.EINTR) {
					continue
				}
				if err != nil {
					return err
				}
				if fds[0].Revents&(unix.POLLIN|unix.POLLHUP) != 0 {
					return nil
				}
				if fds[0].Revents != 0 {
					return errors.New("registry parent lifetime polling failed")
				}
			}
			return ctx.Err()
		},
		close: closeParent,
	}
	if err := parent.confirm(); err != nil {
		// These are private child-process descriptors. Process exit is
		// responsible for unverified ones; never unlock either descriptor.
		return nil, err
	}
	unix.CloseOnExec(guardFD)
	unix.CloseOnExec(watcher)
	return parent, nil
}

func fdInfoHas(fd int, match func([]string) bool) bool {
	info, err := os.Open(fmt.Sprintf("/proc/self/fdinfo/%d", fd))
	if err != nil {
		return false
	}
	defer info.Close()
	scanner := bufio.NewScanner(info)
	scanner.Buffer(make([]byte, 1024), 4096)
	for scanner.Scan() {
		if match(strings.Fields(scanner.Text())) {
			return true
		}
	}
	return false
}
