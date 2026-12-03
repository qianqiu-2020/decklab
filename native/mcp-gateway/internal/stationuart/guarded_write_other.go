//go:build !linux

package stationuart

import "context"

// WriteGuarded requires an independent Linux write descriptor. An exclusive
// Windows COM port would need to use its existing handle.
func WriteGuarded(context.Context, string, [3]uint64, []byte, WriteGuards) (int, error) {
	return 0, ErrGuardedWriteUnsupported
}
