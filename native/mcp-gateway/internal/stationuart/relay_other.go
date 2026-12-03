//go:build !linux && !windows

package stationuart

import "time"

const RelayAvailable = false

func OpenRelay(CaptureRequest, time.Duration) (RelayPort, error) {
	return nil, ErrRelayUnsupported
}
