package stationuart

import (
	"context"
	"io"
)

func writeCOMGuarded(ctx context.Context, data []byte, authorize func(context.Context, int) error,
	write func([]byte) (int, error)) (int, error) {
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
		// Only completed writes have a reliable count on Windows. An error
		// leaves any bytes in the current submission ambiguous.
		if err != nil {
			return written, err
		}
		if n <= 0 || n > len(data)-written {
			return written, io.ErrShortWrite
		}
		written += n
	}
	return written, nil
}

func finishGuardedCOMWrite(ctx context.Context, wait func() error, cancel func()) error {
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		cancel()
		close(done)
	})
	err := wait()
	if !stop() {
		// An I/O completion can win the race with cancellation. Drain the
		// callback as well before releasing the operation and its handle.
		<-done
	}
	return err
}
