//go:build !linux && !darwin && !windows

package stationuart

import "time"

const RelayAvailable = false

func OpenRelay(CaptureRequest, time.Duration) (RelayPort, error) {
	return nil, ErrRelayUnsupported
}

func OpenDriverPort(CaptureRequest, time.Duration) (ControlPort, error) {
	return nil, ErrRelayUnsupported
}

func OpenControlPort(string, int, time.Duration) (ControlPort, error) {
	return nil, ErrRelayUnsupported
}
