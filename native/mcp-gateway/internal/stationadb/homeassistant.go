package stationadb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/homeassistant"
)

const homeAssistantHTTPStatus byte = 19
const homeAssistantInventory byte = 24

func serveHomeAssistantInventory(input *bufio.Reader, local net.Conn, target homeassistant.Target) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	newActionGate(input, cancel, false)
	err := homeassistant.ReadRegistries(ctx, target, func(result json.RawMessage) error {
		for len(result) > 0 {
			size := min(len(result), frameLimit)
			if err := writeUARTFrame(local, frame{channel: homeAssistantInventory, data: result[:size]}); err != nil {
				return err
			}
			result = result[size:]
		}
		return writeUARTFrame(local, frame{channel: readyChannel})
	})
	if errors.Is(err, homeassistant.ErrRegistryDenied) {
		return writeUARTFrame(local, frame{channel: errorChannel, data: []byte("registry-denied")})
	}
	if err != nil {
		return errors.New("Home Assistant registry request failed")
	}
	return writeUARTFrame(local, frame{channel: exitChannel})
}

func reportHomeAssistantError(local net.Conn, err error) error {
	var status homeassistant.HTTPStatusError
	switch {
	case errors.As(err, &status):
		return writeUARTFrame(local, frame{channel: homeAssistantHTTPStatus, data: strconv.AppendInt(nil, int64(status), 10)})
	case errors.Is(err, homeassistant.ErrState):
		return writeUARTFrame(local, frame{channel: controllerConflict})
	case errors.Is(err, homeassistant.ErrReceipt):
		return writeUARTFrame(local, frame{channel: errorChannel, data: []byte("invalid-receipt")})
	default:
		return errors.New("Home Assistant upstream request failed")
	}
}

func serveHomeAssistant(input *bufio.Reader, local net.Conn, target homeassistant.Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	gate := newActionGate(input, cancel, true)
	session, err := homeassistant.Prepare(ctx, target)
	if err != nil {
		return reportHomeAssistantError(local, err)
	}
	close(gate.ready)
	if err := writeUARTFrame(local, frame{channel: readyChannel}); err != nil {
		return err
	}
	if !gate.wait(ctx) {
		return nil
	}
	if err := session.Execute(ctx); err != nil {
		return reportHomeAssistantError(local, err)
	}
	return writeUARTFrame(local, frame{channel: exitChannel})
}
