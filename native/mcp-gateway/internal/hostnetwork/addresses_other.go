//go:build !linux && !windows && !darwin

package hostnetwork

import "errors"

func Addresses() ([]string, error) {
	return nil, errors.New("interface-addresses is unavailable on this platform")
}
