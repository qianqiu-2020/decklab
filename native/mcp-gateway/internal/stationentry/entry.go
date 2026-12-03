// Package stationentry dispatches the local hardware and registry commands.
package stationentry

import (
	"io"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationdriver"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationuart"
)

// Run reports whether args identify a collector command and runs that command.
func Run(args []string, input io.Reader, output io.Writer) (bool, error) {
	switch {
	case len(args) == 1 && args[0] == "station-uart-discovery":
		return true, stationuart.Run(input, output)
	case len(args) == 1 && args[0] == "station-adb-terminal":
		return true, stationadb.Run(input, output)
	case len(args) == 2 && args[0] == "station-registry-owner":
		return true, stationowner.Run(input, output, args[1])
	case len(args) > 0 && args[0] == "station-board-driver":
		return true, stationdriver.Run(input, output, args[1:])
	default:
		return false, nil
	}
}
