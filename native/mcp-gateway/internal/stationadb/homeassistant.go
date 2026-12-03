package stationadb

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strconv"
	"time"

	"decklab/mcp-gateway/internal/homeassistant"
)

const homeAssistantHTTPStatus byte = 19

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
