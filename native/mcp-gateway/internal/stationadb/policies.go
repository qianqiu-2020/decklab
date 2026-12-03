package stationadb

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"

	"decklab/mcp-gateway/internal/stationflash"
	"decklab/mcp-gateway/internal/stationlease"
	"decklab/mcp-gateway/internal/stationtask"
)

type policyRequest struct {
	Operation string          `json:"operation"`
	Payload   json.RawMessage `json:"payload"`
}

func servePolicies(input *bufio.Reader, client net.Conn) error {
	if err := (frame{channel: readyChannel}).write(client); err != nil {
		return err
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		return err
	}
	for {
		line, err := input.ReadSlice('\n')
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil
		}
		var req policyRequest
		if err != nil || json.Unmarshal(line, &req) != nil {
			return errors.New("invalid station policy request")
		}
		var result []byte
		switch req.Operation {
		case "board-lease":
			result, err = stationlease.Evaluate(req.Payload)
		case "board-maintenance":
			result, err = stationlease.EvaluateMaintenance(req.Payload)
		case "terminal-control":
			result, err = stationlease.EvaluateTerminalControl(req.Payload)
		case "task-policy":
			result, err = stationtask.Evaluate(req.Payload)
		case "flash-snapshot":
			result, err = stationflash.Evaluate(req.Payload)
		default:
			err = errors.New("unknown station policy operation")
		}
		if err != nil {
			return err
		}
		if err := client.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			return err
		}
		if err := (frame{policyChannel, result}).write(client); err != nil {
			return err
		}
	}
}
