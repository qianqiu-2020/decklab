//go:build !linux

package hostnetwork

import "errors"

func Addresses() ([]string, error) {
	return nil, errors.New("interface-addresses is available on Linux")
}
