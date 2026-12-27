package main

import (
	"context"
	"path/filepath"
	"time"

	"decklab/mcp-gateway/internal/stationboard"
	"decklab/mcp-gateway/internal/stationuart"
)

func validPort(port string) bool { return filepath.IsAbs(port) }

func exchangeFrame(port string, baud int, frame [8]byte) error {
	id, ok := stationboard.PortIdentity(port)
	if !ok {
		return errAcknowledgement
	}
	bus, err := stationuart.OpenRelay(stationuart.CaptureRequest{
		Path: port, Identity: id, Baud: baud, DataBits: 8, Parity: "N", StopBits: 1, Flow: "none",
	}, serialTimeout)
	if err != nil {
		return err
	}
	defer bus.Close()
	time.Sleep(relayGap(baud))
	ctx, cancel := context.WithTimeout(context.Background(), serialTimeout)
	defer cancel()
	return bus.Exchange(ctx, frame)
}
