// Command decklab-mcp-gateway dispatches the collector's native helpers and the HTTP MCP gateway.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"decklab/mcp-gateway/internal/stationentry"
)

// Platform-only installation commands do not change the collector's inputs.
var platformCommand func([]string, io.Writer) (bool, error)

func run() error {
	if platformCommand != nil {
		if handled, err := platformCommand(os.Args[1:], os.Stdout); handled {
			return err
		}
	}
	if handled, err := stationentry.Run(os.Args[1:], os.Stdin, os.Stdout); handled {
		return err
	}
	return runWeb()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		var registryFailure interface{ RegistryExitCode() int }
		if errors.As(err, &registryFailure) {
			os.Exit(registryFailure.RegistryExitCode())
		}
		os.Exit(1)
	}
}
