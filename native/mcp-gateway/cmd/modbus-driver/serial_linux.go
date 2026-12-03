package main

import (
	"errors"
	"io"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

var baudRate = map[int]uint32{
	4800: unix.B4800, 9600: unix.B9600, 19200: unix.B19200,
	38400: unix.B38400, 57600: unix.B57600, 115200: unix.B115200,
}

func validPort(port string) bool {
	return filepath.IsAbs(port)
}

func exchangeFrame(port string, baud int, frame [8]byte) error {
	var expected unix.Stat_t
	if err := unix.Stat(port, &expected); err != nil {
		return err
	}
	if expected.Mode&unix.S_IFMT != unix.S_IFCHR {
		return errAcknowledgement
	}
	fd, err := unix.Open(port, unix.O_RDWR|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var opened unix.Stat_t
	if err := unix.Fstat(fd, &opened); err != nil {
		return err
	}
	if opened.Dev != expected.Dev || opened.Ino != expected.Ino || opened.Rdev != expected.Rdev {
		return errAcknowledgement
	}

	termios, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil {
		return err
	}
	termios.Iflag, termios.Oflag, termios.Lflag = unix.IGNPAR, 0, 0
	termios.Cflag = baudRate[baud] | unix.CS8 | unix.CREAD | unix.CLOCAL
	termios.Cc[unix.VMIN], termios.Cc[unix.VTIME] = 0, 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, termios); err != nil {
		return err
	}
	if err := unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH); err != nil {
		return err
	}
	time.Sleep(relayGap(baud))
	if err := transferSerial(fd, frame[:], unix.POLLOUT, unix.Write); err != nil {
		return err
	}
	var echo [8]byte
	if err := transferSerial(fd, echo[:], unix.POLLIN, unix.Read); err != nil {
		return err
	}
	return checkEcho(frame, echo)
}

func transferSerial(fd int, data []byte, event int16, transfer func(int, []byte) (int, error)) error {
	poll := []unix.PollFd{{Fd: int32(fd), Events: event}}
	deadline := time.Now().Add(serialTimeout)
	for len(data) > 0 {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return errAcknowledgement
		}
		n, err := unix.Poll(poll, int((remaining+time.Millisecond-1)/time.Millisecond))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 || poll[0].Revents&event == 0 || poll[0].Revents&(unix.POLLERR|unix.POLLNVAL) != 0 {
			return errAcknowledgement
		}
		n, err = transfer(fd, data)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
		data = data[n:]
	}
	return nil
}
