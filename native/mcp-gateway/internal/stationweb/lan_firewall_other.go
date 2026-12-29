//go:build decklab_registry_slice && !windows

package stationweb

import "context"

func inspectFirewall(context.Context, int) []byte { return nil }
