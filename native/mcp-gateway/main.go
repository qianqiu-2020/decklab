// Command decklab-mcp-gateway dispatches the collector's native helpers and the HTTP MCP gateway.
package main

import (
	"fmt"
	"os"

	"decklab/mcp-gateway/internal/stationentry"
)

func run() error {
	if handled, err := stationentry.Run(os.Args[1:], os.Stdin, os.Stdout); handled {
		return err
	}
	return runWeb()
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
