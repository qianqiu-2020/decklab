package stationadb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"time"

	"decklab/mcp-gateway/internal/redfish"
)

const redfishConflict byte = 17

func serveRedfish(input *bufio.Reader, local net.Conn, target redfish.Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(target.Timeout)*time.Second)
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	ready := make(chan struct{})
	issued := make(chan struct{}, 1)
	go func() {
		defer cancel()
		if target.Action != "" {
			part, err := readFrame(input)
			if err != nil || part.channel != commandStart || len(part.data) != 0 {
				return
			}
			select {
			case <-ready:
				issued <- struct{}{}
			default:
				return
			}
		}
		// EOF interrupts preflight or a pending request. Extra input is invalid.
		_, _ = input.ReadByte()
	}()
	session, inspection, err := redfish.Prepare(ctx, target)
	if err != nil {
		switch err {
		case redfish.ErrSystemIdentity, redfish.ErrSystemMapping, redfish.ErrChassisIdentity, redfish.ErrResetCapability:
			return writeUARTFrame(local, frame{channel: redfishConflict, data: []byte(err.Error())})
		default:
			return errors.New("Redfish preflight failed")
		}
	}
	data, err := json.Marshal(inspection)
	if err != nil {
		return errors.New("Redfish inspection could not be encoded")
	}
	close(ready)
	if err := writeUARTFrame(local, frame{channel: readyChannel, data: data}); err != nil || target.Action == "" {
		return err
	}
	select {
	case <-issued:
	case <-ctx.Done():
		return nil
	}
	if ctx.Err() != nil {
		return nil
	}
	// Only the supervisor can authorize the irreversible request after its
	// task journal and lease checks have succeeded.
	status, err := session.Power(ctx)
	if err != nil {
		return errors.New("Redfish power action receipt unavailable")
	}
	return writeUARTFrame(local, frame{channel: exitChannel, data: []byte{byte(status)}})
}
