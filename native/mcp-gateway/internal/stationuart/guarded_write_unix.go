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

// Linux opens a fresh write-only descriptor per operation. Darwin retains
// one with the reader because TIOCEXCL prevents subsequent opens. Both
// paths require current guards and a verified descriptor before any byte.
func (c *Capture) write(ctx context.Context, req CaptureRequest, data []byte, guards WriteGuards) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	if !filepath.IsAbs(req.Path) {
		return 0, errors.New("串口写入需要绝对路径")
	}
	if guards.BeforeOpen == nil || guards.BeforeWrite == nil {
		return 0, ErrWriteGuardsRequired
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := guards.BeforeOpen(ctx); err != nil {
		return 0, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fd := c.writer
	if fd < 0 {
		var err error
		fd, err = openWriter(req)
		if err != nil {
			return 0, err
		}
		defer unix.Close(fd)
	} else {
		if err := checkUARTIdentity(fd, req.Identity); err != nil {
			return 0, err
		}
		actual, character, err := characterIdentity(req.Path)
		if err != nil || !character || actual != req.Identity {
			return 0, errors.New("串口已重新枚举")
		}
	}
	return writeGuarded(ctx, data, guards.BeforeWrite, func(remaining []byte) (int, error) {
		if guards.Bytewise {
			remaining = remaining[:1]
		}
		n, err := unix.Write(fd, remaining)
		if n > 0 && req.Written != nil {
			req.Written.Add(int64(n))
		}
		if n < 0 && err != nil {
			// The Unix syscall returns -1 on failure.
			n = 0
		}
		return n, err
	}, func(ctx context.Context) error {
		return waitUARTWritable(ctx, fd)
	})
}

func writeGuarded(ctx context.Context, data []byte, authorize func(context.Context, int) error,
	write func([]byte) (int, error), waitWritable func(context.Context) error) (int, error) {
	written := 0
	for written < len(data) {
		if err := ctx.Err(); err != nil {
			return written, err
		}
		if err := authorize(ctx, written); err != nil {
			return written, err
		}
		if err := ctx.Err(); err != nil {
			return written, err
		}
		n, err := write(data[written:])
		if n < 0 || n > len(data)-written {
			return written, io.ErrShortWrite
		}
		written += n
		switch {
		case errors.Is(err, unix.EINTR) && written < len(data):
			continue
		case errors.Is(err, unix.EAGAIN) && written < len(data):
			if err := waitWritable(ctx); err != nil {
				return written, err
			}
		case err != nil:
			return written, err
		case n == 0:
			return written, io.ErrShortWrite
		}
	}
	return written, nil
}

func waitUARTWritable(ctx context.Context, fd int) error {
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLOUT}}
	const interval = 50 * time.Millisecond
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		wait := interval
		if deadline, ok := ctx.Deadline(); ok {
			wait = min(wait, time.Until(deadline))
			if wait <= 0 {
				return context.DeadlineExceeded
			}
		}
		timeout := int((wait + time.Millisecond - 1) / time.Millisecond)
		ready, err := pollUART(poll, timeout)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if ready == 0 {
			continue
		}
		if poll[0].Revents&(unix.POLLERR|unix.POLLHUP|unix.POLLNVAL) != 0 {
			return io.ErrClosedPipe
		}
		if poll[0].Revents&unix.POLLOUT != 0 {
			return nil
		}
	}
}
