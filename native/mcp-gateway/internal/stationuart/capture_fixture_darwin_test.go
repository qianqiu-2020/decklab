package stationuart

import (
	"context"
	"testing"

	"golang.org/x/sys/unix"
)

const idleWriters = 1

func captureTestFDs(t *testing.T) []int {
	// ownPort rejects file descriptors outside the select set.
	fds := make([]int, unix.FD_SETSIZE)
	for i := range fds {
		fds[i] = i
	}
	return fds
}

func testWrite(c *Capture, ctx context.Context, path string, id [3]uint64, data []byte, guards WriteGuards) (int, error) {
	return c.write(ctx, CaptureRequest{Path: path, Identity: id}, data, guards)
}
