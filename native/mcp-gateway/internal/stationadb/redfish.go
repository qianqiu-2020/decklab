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

func serveRedfish(input *bufio.Reader, local net.Conn, target redfish.Target) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(target.Timeout)*time.Second)
	defer cancel()
	if err := local.SetReadDeadline(time.Time{}); err != nil {
		return err
	}
	gate := newActionGate(input, cancel, target.Action != "")
	session, inspection, err := redfish.Prepare(ctx, target)
	if err != nil {
		switch err {
		case redfish.ErrSystemIdentity, redfish.ErrSystemMapping, redfish.ErrChassisIdentity,
			redfish.ErrProcessorIdentity, redfish.ErrProcessorAbsent, redfish.ErrResetCapability,
			redfish.ErrTLSVerification:
			return writeUARTFrame(local, frame{channel: controllerConflict, data: []byte(err.Error())})
		default:
			return errors.New("Redfish preflight failed")
		}
	}
	data, err := json.Marshal(inspection)
	if err != nil {
		return errors.New("Redfish inspection could not be encoded")
	}
	close(gate.ready)
	if err := writeUARTFrame(local, frame{channel: readyChannel, data: data}); err != nil || target.Action == "" {
		return err
	}
	if !gate.wait(ctx) {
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
