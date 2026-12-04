package main

import (
	"context"
	"errors"
	"time"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/stationuart"
)

const (
	exchangeTimeout    = 5 * time.Second
	fourSlotTimeBudget = 20 * time.Second
)

func executeControl(port string, baud int, action string, slot int) error {
	ctx, cancel := context.WithTimeout(context.Background(), exchangeTimeout)
	defer cancel()
	link, err := stationuart.OpenControlPort(port, baud, exchangeTimeout)
	if err != nil {
		return err
	}
	defer link.Close()
	return exchange(ctx, link, action, slot)
}

func exchange(ctx context.Context, link stationuart.ControlPort, action string, slot int) error {
	if action != "reset" {
		return errors.New("invalid controller action")
	}
	_, err := esphomeboard.ResetLegacy(ctx, link, slot)
	return err
}

func executeFourSlot(port string, baud int, action string, slot int) error {
	if !esphomeboard.Supports(action, slot) {
		return errors.New("unsupported controller action or slot")
	}
	ctx, cancel := context.WithTimeout(context.Background(), fourSlotTimeBudget)
	defer cancel()
	link, err := stationuart.OpenControlPort(port, baud, fourSlotTimeBudget)
	if err != nil {
		return err
	}
	defer link.Close()
	return exchangeFourSlot(ctx, link, action, slot)
}

func exchangeFourSlot(ctx context.Context, link stationuart.ControlPort, action string, slot int) error {
	controller, err := esphomeboard.Inspect(ctx, link)
	if err != nil {
		return err
	}
	// The external RPC contract accepts verified acknowledgements. A completed
	// write without that receipt surfaces as an error for the caller to reconcile.
	_, err = controller.Send(ctx, action, slot)
	return err
}
