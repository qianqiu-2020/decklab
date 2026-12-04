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
	port, err := openLinuxRelay(req)
	if err != nil {
		return nil, err
	}
	return port, nil
}

func OpenControlPort(path string, baud int, _ time.Duration) (ControlPort, error) {
	req := controlPortRequest(path, baud)
	identity, valid, err := characterIdentity(path)
	if err != nil {
		return nil, err
	}
	if !valid {
		return nil, ErrRelayUnsupported
	}
	req.Identity = identity
	port, err := openLinuxRelay(req)
	if err != nil {
		return nil, err
	}
	return port, nil
}

func openLinuxRelay(req CaptureRequest) (*linuxRelay, error) {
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
	return exchangeRelay(ctx, frame, func(data []byte) (int, error) {
		return port.Write(ctx, data)
	}, func(data []byte) (int, error) {
		return port.Read(ctx, data)
	})
}

func (port *linuxRelay) Write(ctx context.Context, data []byte) (int, error) {
	var current unix.Stat_t
	if err := unix.Stat(port.req.Path, &current); err != nil {
		return 0, err
	}
	if current.Mode&unix.S_IFMT != unix.S_IFCHR ||
		port.req.Identity != [3]uint64{uint64(current.Dev), current.Ino, uint64(current.Rdev)} {
		return 0, errors.New("继电器端口已重新枚举")
	}
	return relayIO(ctx, port.writer, unix.POLLOUT, unix.Write, data)
}

func (port *linuxRelay) Read(ctx context.Context, data []byte) (int, error) {
	return relayIO(ctx, port.reader.fd, unix.POLLIN, unix.Read, data)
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
