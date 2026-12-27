//go:build !decklab_registry_slice

package stationadmin

import "context"

// A minimal build has no center registry.
func MacDeparture(context.Context, string, string) (string, func() (bool, error)) {
	return "", nil
}
