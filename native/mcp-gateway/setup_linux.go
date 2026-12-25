package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"decklab/mcp-gateway/internal/hostsetup"
	"decklab/mcp-gateway/internal/stationram"
	"decklab/mcp-gateway/internal/stationusb"
)

func init() {
	platformCommand = func(args []string, out io.Writer) (bool, error) {
		switch {
		case len(args) > 0 && args[0] == "prepare-ramboot":
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return true, stationram.Run(ctx, args[1:], out)
		case len(args) == 1 && args[0] == "station-usb-throughput":
			return true, stationusb.Run(out)
		case len(args) == 1 && args[0] == "station-migrate":
			return true, hostsetup.Migrate()
		case len(args) == 1 && args[0] == "station-welcome":
			return true, hostsetup.Welcome(out)
		case len(args) > 0 && args[0] == "station-open":
			return true, hostsetup.Open(args[1:], out)
		case len(args) > 0 && args[0] == "station-access":
			return true, hostsetup.Access(args[1:], out)
		}
		return false, nil
	}
}
