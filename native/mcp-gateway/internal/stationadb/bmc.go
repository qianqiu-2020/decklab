package stationadb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"decklab/mcp-gateway/internal/spacemitbmc"
)

const bmcObservationChannel byte = 23

func serveBMCObservation(local net.Conn, target spacemitbmc.Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(target.TimeoutMS)*time.Millisecond)
	defer cancel()
	result, err := json.Marshal(spacemitbmc.Observe(ctx, target))
	if err != nil {
		return err
	}
	if err := local.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
		return err
	}
	return (frame{channel: bmcObservationChannel, data: result}).write(local)
}

func serveBMC(input *bufio.Reader, local net.Conn, target spacemitbmc.Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(target.TimeoutMS)*time.Millisecond)
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	gate := newActionGate(input, cancel, true)
	session, err := spacemitbmc.Prepare(ctx, target)
	if errors.Is(err, spacemitbmc.ErrMappingChanged) {
		return writeUARTFrame(local, frame{channel: controllerConflict})
	}
	if err != nil {
		return errors.New("BMC preflight failed")
	}
	close(gate.ready)
	if err := writeUARTFrame(local, frame{channel: readyChannel}); err != nil {
		return err
	}
	if !gate.wait(ctx) {
		return nil
	}
	if err := session.Execute(ctx); err != nil {
		return errors.New("BMC control receipt unavailable")
	}
	return writeUARTFrame(local, frame{channel: exitChannel})
}
