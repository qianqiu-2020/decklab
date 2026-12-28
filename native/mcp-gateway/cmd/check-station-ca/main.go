// Used by the packaging tools on the build host. No system stores are opened.
package main

import (
	"io"
	"os"

	"decklab/mcp-gateway/internal/stationca"
)

func main() {
	data, err := io.ReadAll(io.LimitReader(os.Stdin, stationca.MaxSize+1))
	if err != nil {
		os.Exit(1)
	}
	if _, err := stationca.ParseRoot(data); err != nil {
		os.Exit(1)
	}
}
