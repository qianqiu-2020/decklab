//go:build decklab_registry_slice && !linux

package stationweb

import "errors"

func TitanXCommand(args []string) error { return errors.New("TitanX service commands require Linux") }
