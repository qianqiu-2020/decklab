package stationuart

import (
	"context"
	"os"
	"strconv"
	"testing"
)

const idleWriters = 0

func captureTestFDs(t *testing.T) []int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	var fds []int
	for _, entry := range entries {
		if fd, err := strconv.Atoi(entry.Name()); err == nil {
			fds = append(fds, fd)
		}
	}
	return fds
}

func testWrite(_ *Capture, ctx context.Context, path string, id [3]uint64, data []byte, guards WriteGuards) (int, error) {
	return WriteGuarded(ctx, path, id, data, guards)
}
