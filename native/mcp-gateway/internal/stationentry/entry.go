// Package stationentry dispatches the local hardware and registry commands.
package stationentry

import (
	"errors"
	"io"

	"decklab/mcp-gateway/internal/stationadb"
	"decklab/mcp-gateway/internal/stationdriver"
	"decklab/mcp-gateway/internal/stationowner"
	"decklab/mcp-gateway/internal/stationuart"
)

var sampleUSB func(io.Writer) error
var runRegistryService func(io.Reader, io.Writer, string) error

// Run reports whether args identify a collector command and runs that command.
func Run(args []string, input io.Reader, output io.Writer) (bool, error) {
	switch {
	case len(args) == 1 && args[0] == "station-usb-throughput" && sampleUSB != nil:
		return true, sampleUSB(output)
	case len(args) == 1 && args[0] == "station-uart-discovery":
		return true, stationuart.Run(input, output)
	case len(args) == 1 && args[0] == "station-adb-terminal":
		return true, stationadb.Run(input, output)
	case len(args) == 2 && args[0] == "station-registry-owner":
		return true, stationowner.Run(input, output, args[1])
	case len(args) == 2 && args[0] == "station-registry-service":
		if runRegistryService == nil {
			return true, errors.New("native registry service is unavailable in this build")
		}
		return true, runRegistryService(input, output, args[1])
	case len(args) > 0 && args[0] == "station-board-driver":
		return true, stationdriver.Run(input, output, args[1:])
	default:
		return false, nil
	}
}
