//go:build decklab_registry_slice && !darwin

package stationcore

import "context"

func platformUSB(context.Context) (*usbSnapshot, error) { return nil, nil }
