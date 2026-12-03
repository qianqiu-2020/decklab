package stationuart

import (
	"context"
	"errors"
	"io"
	"time"

	"golang.org/x/sys/unix"
)

const RelayAvailable = true

type linuxRelay struct {
	reader *Capture
	writer int
	req    CaptureRequest
}

func OpenRelay(req CaptureRequest, _ time.Duration) (RelayPort, error) {
	if _, supported := uartBaud[req.Baud]; !supported {
		return nil, ErrRelayUnsupported
	}
	reader, err := openUART(req, true)
	if err != nil {
		return nil, err
	}
	writer, err := unix.Open(req.Path, unix.O_WRONLY|unix.O_NOCTTY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		reader.Close()
		return nil, err
	}
	if err := checkUARTIdentity(writer, req.Identity); err != nil {
		_ = unix.Close(writer)
		reader.Close()
		return nil, err
	}
	return &linuxRelay{reader: reader, writer: writer, req: req}, nil
}

func (port *linuxRelay) Exchange(ctx context.Context, frame [8]byte) error {
	var current unix.Stat_t
	if err := unix.Stat(port.req.Path, &current); err != nil {
		return err
	}
	if current.Mode&unix.S_IFMT != unix.S_IFCHR ||
		port.req.Identity != [3]uint64{uint64(current.Dev), current.Ino, uint64(current.Rdev)} {
		return errors.New("继电器端口已重新枚举")
	}
	return exchangeRelay(ctx, frame, func(data []byte) (int, error) {
		return relayIO(ctx, port.writer, unix.POLLOUT, unix.Write, data)
	}, func(data []byte) (int, error) {
		return relayIO(ctx, port.reader.fd, unix.POLLIN, unix.Read, data)
	})
}

func relayIO(ctx context.Context, fd int, event int16, transfer func(int, []byte) (int, error), data []byte) (int, error) {
	poll := []unix.PollFd{{Fd: int32(fd), Events: event}}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		ready, err := unix.Poll(poll, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if ready == 0 {
			continue
		}
		if poll[0].Revents&event == 0 || poll[0].Revents&(unix.POLLERR|unix.POLLNVAL) != 0 {
			return 0, io.ErrUnexpectedEOF
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		count, err := transfer(fd, data)
		if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
			continue
		}
		if count == 0 && err == nil {
			return 0, io.ErrUnexpectedEOF
		}
		return count, err
	}
}

func (port *linuxRelay) Close() {
	_ = unix.Close(port.writer)
	port.reader.Close()
}
