//go:build decklab_registry_slice

package main

import (
	"context"
	"os"

	"decklab/mcp-gateway/internal/stationadmin"
)

func init() {
	stationAdminCommand = func(args []string) error { return stationadmin.Run(context.Background(), args, os.Stdout) }
}
