//go:build decklab_registry_slice && !darwin

package stationcore

import "context"

// Linux and Windows already include their driver identity in stationuart.Port.
var platformCallouts calloutObserver

func calloutUpdates(context.Context, string) <-chan struct{} { return nil }
