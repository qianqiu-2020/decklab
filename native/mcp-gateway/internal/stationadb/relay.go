package stationadb

import (
	"bufio"
	"context"
	"errors"
	"net"
	"time"

	"decklab/mcp-gateway/internal/modbusrtu"
	"decklab/mcp-gateway/internal/stationuart"
)

const relayTimeout byte = 18

type relayRequest struct {
	UART      stationuart.CaptureRequest `json:"uart"`
	Unit      int                        `json:"unit"`
	Slot      int                        `json:"slot"`
	Energized bool                       `json:"energized"`
	TimeoutMS int                        `json:"timeout_ms"`
}

func (req relayRequest) valid() bool {
	return req.Unit >= 1 && req.Unit <= 247 && req.Slot >= 1 && req.Slot <= 65536 &&
		req.TimeoutMS >= 1 && req.TimeoutMS <= 120000 && req.UART.Baud >= 50 && req.UART.Baud <= 4000000 &&
		req.UART.DataBits == 8 && req.UART.Flow == "none" && len(req.UART.Path) > 0 && len(req.UART.Path) <= 2048 &&
		(req.UART.Parity == "N" || req.UART.Parity == "E" || req.UART.Parity == "O") &&
		(req.UART.StopBits == 1 || req.UART.StopBits == 2)
}

func serveRelay(input *bufio.Reader, local net.Conn, req relayRequest) error {
	timeout := time.Duration(req.TimeoutMS) * time.Millisecond
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	gate := newActionGate(input, cancel, true)
	err := runRelay(ctx, local, gate, req, timeout)
	switch {
	case errors.Is(err, stationuart.ErrRelayUnsupported):
		return writeUARTFrame(local, frame{channel: comUnsupported})
	case errors.Is(err, context.DeadlineExceeded):
		return writeUARTFrame(local, frame{channel: relayTimeout})
	case errors.Is(err, context.Canceled):
		return nil
	case err != nil:
		return errors.New("继电器未确认本次操作")
	default:
		return writeUARTFrame(local, frame{channel: exitChannel})
	}
}

func runRelay(ctx context.Context, local net.Conn, gate actionGate, req relayRequest, timeout time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	port, err := stationuart.OpenRelay(req.UART, timeout)
	if err != nil {
		return err
	}
	// The caller does not receive a final frame until both descriptors (or the
	// exclusive Windows handle) and their cooperating locks have been released.
	defer port.Close()
	gap := time.NewTimer(modbusrtu.RelayGap(req.UART.Baud))
	defer gap.Stop()
	select {
	case <-gap.C:
	case <-ctx.Done():
		return ctx.Err()
	}
	close(gate.ready)
	if err := writeUARTFrame(local, frame{channel: readyChannel}); err != nil {
		return err
	}
	if !gate.wait(ctx) {
		return ctx.Err()
	}
	return port.Exchange(ctx, modbusrtu.WriteCoil(req.Unit, req.Slot, req.Energized))
}
