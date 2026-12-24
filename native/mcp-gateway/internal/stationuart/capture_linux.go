package stationuart

import (
	"errors"
	"io"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

var uartBaud = map[int]uint32{
	50: unix.B50, 75: unix.B75, 110: unix.B110, 134: unix.B134, 150: unix.B150,
	200: unix.B200, 300: unix.B300, 600: unix.B600, 1200: unix.B1200, 1800: unix.B1800,
	2400: unix.B2400, 4800: unix.B4800, 9600: unix.B9600, 19200: unix.B19200,
	38400: unix.B38400, 57600: unix.B57600, 115200: unix.B115200, 230400: unix.B230400,
	460800: unix.B460800, 500000: unix.B500000, 576000: unix.B576000, 921600: unix.B921600,
	1000000: unix.B1000000, 1152000: unix.B1152000, 1500000: unix.B1500000,
	2000000: unix.B2000000, 2500000: unix.B2500000, 3000000: unix.B3000000,
	3500000: unix.B3500000, 4000000: unix.B4000000,
}

type Capture struct {
	fd         int
	nextHealth time.Time
}

func OpenCapture(req CaptureRequest) (*Capture, error) {
	return openUART(req, false)
}

func openUART(req CaptureRequest, flushInput bool) (*Capture, error) {
	baud, supported := uartBaud[req.Baud]
	if !supported {
		return nil, errors.New("此系统不支持所选串口波特率")
	}
	if !filepath.IsAbs(req.Path) || req.DataBits < 5 || req.DataBits > 8 ||
		(req.StopBits != 1 && req.StopBits != 2) ||
		(req.Parity != "N" && req.Parity != "E" && req.Parity != "O") ||
		(req.Flow != "none" && req.Flow != "rtscts" && req.Flow != "xonxoff") {
		return nil, errors.New("串口采集参数无效")
	}
	fd, err := unix.Open(req.Path, unix.O_RDONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openError(err, unix.EACCES, unix.EBUSY)
	}
	opened := false
	defer func() {
		if !opened {
			_ = unix.Close(fd)
		}
	}()
	if err := checkUARTIdentity(fd, req.Identity); err != nil {
		return nil, err
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrPortBusy
		}
		return nil, err
	}
	settings, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return nil, err
	}
	settings.Iflag, settings.Oflag, settings.Lflag = 0, 0, 0
	settings.Cflag = baud | [4]uint32{unix.CS5, unix.CS6, unix.CS7, unix.CS8}[req.DataBits-5] | unix.CREAD | unix.CLOCAL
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
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, settings); err != nil {
		return nil, err
	}
	// Only a dedicated relay clears input. Terminal capture keeps boot bytes.
	if flushInput {
		if err := unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH); err != nil {
			return nil, err
		}
	}
	opened = true
	return &Capture{fd: fd, nextHealth: time.Now().Add(30 * time.Second)}, nil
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
		n, err := unix.Poll(poll, 250)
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
			_, err := unix.IoctlGetTermios(c.fd, unix.TCGETS)
			c.nextHealth = time.Now().Add(30 * time.Second)
			return 0, err == nil, err
		}
	}
}

func (c *Capture) Close() {
	_ = unix.Close(c.fd)
}
