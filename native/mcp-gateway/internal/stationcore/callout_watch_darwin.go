//go:build decklab_registry_slice

package stationcore

import (
	"context"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Only observe directory changes during a short replug. The notification
// does not identify a device; the collector still checks the actual node,
// registration and owner. Missing events leave the normal polls in place.
func calloutUpdates(ctx context.Context, directory string) <-chan struct{} {
	fd, err := unix.Open(directory, unix.O_DIRECTORY|unix.O_EVTONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	syscall.ForkLock.RLock()
	kq, err := unix.Kqueue()
	if err == nil {
		unix.CloseOnExec(kq)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		unix.Close(fd)
		return nil
	}
	var event [1]unix.Kevent_t
	unix.SetKevent(&event[0], fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
	event[0].Fflags = unix.NOTE_WRITE | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE
	if _, err = unix.Kevent(kq, event[:], nil, nil); err != nil {
		unix.Close(kq)
		unix.Close(fd)
		return nil
	}
	updates := make(chan struct{}, 1)
	go func() {
		defer close(updates)
		defer unix.Close(fd)
		defer unix.Close(kq)
		for ctx.Err() == nil {
			timeout := unix.NsecToTimespec((100 * time.Millisecond).Nanoseconds())
			n, err := unix.Kevent(kq, nil, event[:], &timeout)
			if err == unix.EINTR {
				continue
			}
			if err != nil || n != 0 && event[0].Flags&(unix.EV_ERROR|unix.EV_EOF) != 0 {
				return
			}
			if n == 0 {
				continue
			}
			select {
			case updates <- struct{}{}:
			default:
			}
			if event[0].Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME|unix.NOTE_REVOKE) != 0 {
				return
			}
		}
	}()
	return updates
}
