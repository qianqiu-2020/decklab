//go:build linux || darwin

package stationuart

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

const RelayAvailable = true

type unixRelay struct {
	reader *Capture
	req    CaptureRequest
}

func OpenRelay(req CaptureRequest, _ time.Duration) (RelayPort, error) {
	port, err := openUnixRelay(req)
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
	port, err := openUnixRelay(req)
	if err != nil {
		return nil, err
	}
	return port, nil
}

func OpenDriverPort(req CaptureRequest, _ time.Duration) (ControlPort, error) {
	// Dedicated controllers are excluded from ordinary discovery. Check for
	// existing readers before opening and changing the terminal settings.
	device, err := filepath.EvalSymlinks(req.Path)
	if err != nil {
		return nil, err
	}
	if len(ExternalReaders([]Port{{Device: device, Identity: req.Identity}})) != 0 {
		return nil, unix.EBUSY
	}
	return openUnixRelay(req)
}

func openUnixRelay(req CaptureRequest) (*unixRelay, error) {
	if _, supported := captureBaud(req.Baud); !supported {
		return nil, ErrRelayUnsupported
	}
	reader, err := openUART(req, true)
	if err != nil {
		return nil, err
	}
	if reader.writer < 0 {
		reader.writer, err = openWriter(req)
		if err != nil {
			reader.Close()
			return nil, err
		}
	}
	return &unixRelay{reader: reader, req: req}, nil
}

func (port *unixRelay) Exchange(ctx context.Context, frame [8]byte) error {
	return exchangeRelay(ctx, frame, func(data []byte) (int, error) {
		return port.Write(ctx, data)
	}, func(data []byte) (int, error) {
		return port.Read(ctx, data)
	})
}

func (port *unixRelay) Write(ctx context.Context, data []byte) (int, error) {
	var current unix.Stat_t
	if err := unix.Stat(port.req.Path, &current); err != nil {
		return 0, err
	}
	if current.Mode&unix.S_IFMT != unix.S_IFCHR ||
		port.req.Identity != [3]uint64{uint64(current.Dev), current.Ino, uint64(current.Rdev)} {
		return 0, errors.New("继电器端口已重新枚举")
	}
	return relayIO(ctx, port.reader.writer, unix.POLLOUT, unix.Write, data)
}

func (port *unixRelay) Read(ctx context.Context, data []byte) (int, error) {
	return relayIO(ctx, port.reader.fd, unix.POLLIN, unix.Read, data)
}

func relayIO(ctx context.Context, fd int, event int16, transfer func(int, []byte) (int, error), data []byte) (int, error) {
	poll := []unix.PollFd{{Fd: int32(fd), Events: event}}
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		// The frame-end read may only have a few milliseconds. Do not
		// consume the remaining command budget waiting for a full poll.
		wait := 50 * time.Millisecond
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline))
			if wait <= 0 {
				// Match the caller's context, including a cancellation
				// that raced the deadline, before reporting silence.
				<-ctx.Done()
				return 0, ctx.Err()
			}
		}
		ready, err := pollUART(poll, int((wait+time.Millisecond-1)/time.Millisecond))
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

func (port *unixRelay) Close() {
	port.reader.Close()
}
