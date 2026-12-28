//go:build decklab_registry_slice

// Build with -H=windowsgui. The supervisor owns the notification icon so that
// this shortcut can exit immediately, without leaving an extra updater lock.
package main

import (
	"os"

	"decklab/mcp-gateway/internal/stationtray"
)

func main() {
	if err := stationtray.Launch(os.Args[1:]); err != nil {
		stationtray.Alert(err.Error())
		os.Exit(1)
	}
}
