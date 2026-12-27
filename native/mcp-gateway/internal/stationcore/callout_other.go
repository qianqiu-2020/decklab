//go:build decklab_registry_slice && !darwin

package stationcore

// Linux and Windows already include their driver identity in stationuart.Port.
var platformCallouts calloutObserver
