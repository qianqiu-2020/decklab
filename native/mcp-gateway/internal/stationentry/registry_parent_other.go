//go:build !linux && !windows && decklab_registry_slice

package stationentry

import "errors"

func openRegistryParent(_ string, _ registryAttach) (*registryParent, error) {
	return nil, errors.New("native registry parent guard is unavailable on this platform")
}
