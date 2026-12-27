package stationuart

import (
	"time"

	"golang.org/x/sys/unix"
)

const (
	tcGet = unix.TIOCGETA
	tcSet = unix.TIOCSETA
	// IOKit/serial/ioss.h, IOSSIOSPEED with a 32-bit speed argument.
	iossiospeed = 0x80045402
)

func captureBaud(baud int) (uint64, bool) {
	switch baud {
	case 50, 75, 110, 134, 150, 200, 300, 600, 1200, 1800, 2400, 4800, 7200,
		9600, 14400, 19200, 28800, 38400, 57600, 76800, 115200, 230400:
		return uint64(baud), true
	}
	// Set an ordinary termios rate first. The driver must accept the
	// requested rate below before we publish the line as ready.
	return unix.B9600, baud >= 50 && baud <= 4000000
}

func (c *Capture) ownPort(req CaptureRequest) error {
	if err := c.lockReader(); err != nil {
		return err
	}
	// An exclusive UART rejects even the collector's next open. Hold the
	// independent write-only descriptor for exactly this reader's lifetime.
	writer, err := openWriter(req)
	if err != nil {
		return openError(err, unix.EACCES, unix.EBUSY)
	}
	c.writer = writer
	if c.fd >= unix.FD_SETSIZE || writer >= unix.FD_SETSIZE {
		return unix.EMFILE
	}
	return openError(unix.IoctlSetInt(c.fd, unix.TIOCEXCL, 0), unix.EACCES, unix.EBUSY)
}

func setBaud(settings *unix.Termios, speed uint64) {
	settings.Ispeed, settings.Ospeed = speed, speed
}

func finishUART(fd, baud int, flushInput bool) error {
	if speed, _ := captureBaud(baud); speed != uint64(baud) {
		if err := unix.IoctlSetPointerInt(fd, iossiospeed, baud); err != nil {
			return err
		}
	}
	if flushInput {
		return unix.IoctlSetPointerInt(fd, unix.TIOCFLUSH, unix.TCIFLUSH)
	}
	return nil
}

// Darwin's poll does not reliably report readiness on character devices.
// Each caller waits for one event on one nonblocking tty.
func pollUART(poll []unix.PollFd, timeout int) (int, error) {
	p := &poll[0]
	var fds unix.FdSet
	fds.Set(int(p.Fd))
	var read, write *unix.FdSet
	if p.Events == unix.POLLIN {
		read = &fds
	} else {
		write = &fds
	}
	tv := unix.NsecToTimeval(int64(timeout) * int64(time.Millisecond))
	n, err := unix.Select(int(p.Fd)+1, read, write, nil, &tv)
	p.Revents = 0
	if n > 0 {
		p.Revents = p.Events
	}
	return n, err
}
