//go:build !linux && !darwin

package stationuart

import "errors"

func localSnapshot(_ string, _ []string) ([]Port, error) {
	return nil, errors.New("local UART discovery unavailable")
}

func localMatch(_, _ string, _ [3]uint64) (bool, error) {
	return false, errors.New("local UART discovery unavailable")
}
