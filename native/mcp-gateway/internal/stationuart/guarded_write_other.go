//go:build !linux && !darwin

package stationuart

import "context"

// Unix captures use an independent write descriptor. Windows writes
// through the exclusive COM handle in Line.Write.
func (*Capture) write(context.Context, CaptureRequest, []byte, WriteGuards) (int, error) {
	return 0, ErrGuardedWriteUnsupported
}
