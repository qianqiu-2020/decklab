//go:build linux || darwin

package stationuart

import (
	"errors"
	"io"
	"io/fs"
	"path/filepath"
	"runtime"
	"time"

	"golang.org/x/sys/unix"
)

type Capture struct {
	fd, writer int
	nextHealth time.Time
}

func OpenCapture(req CaptureRequest) (*Capture, error) {
	return openUART(req, false)
}

func openUART(req CaptureRequest, flushInput bool) (*Capture, error) {
	baud, supported := captureBaud(req.Baud)
	if !supported {
		return nil, errors.New("此系统不支持所选串口波特率")
	}
	if !filepath.IsAbs(req.Path) || req.DataBits < 5 || req.DataBits > 8 ||
		(req.StopBits != 1 && req.StopBits != 2) ||
		(req.Parity != "N" && req.Parity != "E" && req.Parity != "O") ||
		(req.Flow != "none" && req.Flow != "rtscts" && req.Flow != "xonxoff") {
		return nil, errors.New("串口采集参数无效")
	}
	if runtime.GOOS == "darwin" {
		// Directly configured controls must also use the callout endpoint.
		device, err := filepath.EvalSymlinks(req.Path)
		if err != nil {
			return nil, err
		}
		if !macSerialDevice("", "", device) {
			return nil, errors.New("macOS 串口需要 /dev/cu.* 设备")
		}
	}
	fd, err := unix.Open(req.Path, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, unixOpenError(err)
	}
	capture := &Capture{fd: fd, writer: -1}
	opened := false
	defer func() {
		if !opened {
			capture.Close()
		}
	}()
	if err := checkUARTIdentity(fd, req.Identity); err != nil {
		return nil, err
	}
	if err := capture.ownPort(req); err != nil {
		return nil, unixOpenError(err)
	}
	settings, err := unix.IoctlGetTermios(fd, tcGet)
	if err != nil {
		return nil, err
	}
	settings.Iflag, settings.Oflag, settings.Lflag = 0, 0, 0
	settings.Cflag = unix.CREAD | unix.CLOCAL
	switch req.DataBits {
	case 5:
		settings.Cflag |= unix.CS5
	case 6:
		settings.Cflag |= unix.CS6
	case 7:
		settings.Cflag |= unix.CS7
	case 8:
		settings.Cflag |= unix.CS8
	}
	setBaud(settings, baud)
	if req.Parity != "N" {
		settings.Iflag |= unix.INPCK
		settings.Cflag |= unix.PARENB
		if req.Parity == "O" {
			settings.Cflag |= unix.PARODD
		}
	}
	if req.StopBits == 2 {
		settings.Cflag |= unix.CSTOPB
	}
	switch req.Flow {
	case "rtscts":
		settings.Cflag |= unix.CRTSCTS
	case "xonxoff":
		settings.Iflag |= unix.IXON | unix.IXOFF
	}
	settings.Cc[unix.VMIN], settings.Cc[unix.VTIME] = 0, 0
	if err := unix.IoctlSetTermios(fd, tcSet, settings); err != nil {
		return nil, err
	}
	// Only a dedicated relay clears input. Terminal capture keeps boot bytes.
	if err := finishUART(fd, req.Baud, flushInput); err != nil {
		return nil, err
	}
	opened = true
	capture.nextHealth = time.Now().Add(30 * time.Second)
	return capture, nil
}

func unixOpenError(err error) error {
	// ErrPermission covers both EACCES and EPERM on Unix.
	return openError(err, fs.ErrPermission, unix.EBUSY)
}

// Hold the advisory lock on the one reader until Close. On Darwin a PTY
// may accept another open by an ordinary user even with TIOCEXCL set.
func (c *Capture) lockReader() error {
	err := unix.Flock(c.fd, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return ErrPortBusy
	}
	return err
}

func openWriter(req CaptureRequest) (int, error) {
	fd, err := unix.Open(req.Path, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, err
	}
	if err := checkUARTIdentity(fd, req.Identity); err != nil {
		_ = unix.Close(fd)
		return -1, err
	}
	return fd, nil
}

func checkUARTIdentity(fd int, identity [3]uint64) error {
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return err
	}
	if info.Mode&unix.S_IFMT != unix.S_IFCHR || identity != [3]uint64{uint64(info.Dev), info.Ino, uint64(info.Rdev)} {
		return errors.New("串口已重新枚举")
	}
	return nil
}

// Read returns either a byte count or a completed passive liveness check.
// Poll is bounded so cancellation does not depend on any board output.
func (c *Capture) Read(buffer []byte, stop <-chan struct{}) (int, bool, error) {
	poll := []unix.PollFd{{Fd: int32(c.fd), Events: unix.POLLIN}}
	for {
		select {
		case <-stop:
			return 0, false, io.EOF
		default:
		}
		n, err := pollUART(poll, 250)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, false, err
		}
		if n != 0 {
			if poll[0].Revents&unix.POLLIN == 0 {
				return 0, false, unix.EIO
			}
			count, err := unix.Read(c.fd, buffer)
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			if count == 0 && err == nil {
				err = unix.EIO
			}
			c.nextHealth = time.Now().Add(30 * time.Second)
			return count, false, err
		}
		if !time.Now().Before(c.nextHealth) {
			_, err := unix.IoctlGetTermios(c.fd, tcGet)
			c.nextHealth = time.Now().Add(30 * time.Second)
			return 0, err == nil, err
		}
	}
}

func (c *Capture) Close() {
	if c.writer >= 0 {
		_ = unix.Close(c.writer)
	}
	_ = unix.Close(c.fd)
}
