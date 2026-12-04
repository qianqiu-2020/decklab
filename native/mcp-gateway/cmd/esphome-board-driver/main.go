// Command esphome-board-driver controls supported ESPHome board controllers
// over their dedicated USB console without a network connection.
package main

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"io"
	"os"

	"decklab/mcp-gateway/internal/esphomeboard"
	"decklab/mcp-gateway/internal/strictjson"
)

const (
	protocol        = 1
	driverID        = "esphome-board"
	maxFrame        = 8 * 1024
	resetProfile    = "reset-only"
	fourSlotProfile = "four-slot"
)

type options struct {
	controller string
	baud       int
	profile    string
}

func (o options) actions() []string {
	if o.profile == fourSlotProfile {
		return []string{"reset", "enter-download", "power-on", "power-off", "wake"}
	}
	return []string{"reset"}
}

func (o options) allows(action string, slot int) bool {
	if o.profile == fourSlotProfile {
		return esphomeboard.Supports(action, slot)
	}
	return action == "reset" && 0 <= slot && slot <= 3
}

type request struct {
	Version string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  params `json:"params"`
}

type params struct {
	Protocol   int    `json:"protocol"`
	Serial     string `json:"serial"`
	Controller string `json:"controller"`
	Action     string `json:"action"`
	Port       string `json:"port"`
	Slot       *int   `json:"slot"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type reply struct {
	Version string    `json:"jsonrpc"`
	ID      string    `json:"id"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

func readRequest(input *bufio.Reader) (request, error) {
	line, err := input.ReadSlice('\n')
	if err == io.EOF && len(line) != 0 {
		return request{}, io.ErrUnexpectedEOF
	}
	if err != nil {
		return request{}, err
	}
	if _, err := strictjson.Decode(line); err != nil {
		return request{}, err
	}
	var req request
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	err = decoder.Decode(&req)
	return req, err
}

func serve(input io.Reader, output io.Writer, config options, execute func(string, int, string, int) error) int {
	reader, encoder := bufio.NewReaderSize(input, maxFrame), json.NewEncoder(output)
	req, err := readRequest(reader)
	if err != nil || req.Version != "2.0" || req.ID == "" {
		return 2
	}
	replyError := func(code int, message string) {
		_ = encoder.Encode(reply{Version: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: message}})
	}
	if req.Method != "driver.describe" || req.Params != (params{Protocol: protocol}) {
		replyError(-32602, "Invalid driver description request")
		return 2
	}
	description := map[string]any{"id": driverID, "protocol": protocol, "actions": config.actions()}
	if err := encoder.Encode(reply{Version: "2.0", ID: req.ID, Result: description}); err != nil {
		return 2
	}
	req, err = readRequest(reader)
	if err == io.EOF {
		return 0
	}
	if err != nil || req.Version != "2.0" || req.ID == "" {
		return 2
	}
	p := req.Params
	if req.Method != "control.execute" || p.Protocol != protocol || p.Controller != config.controller ||
		p.Serial == "" || p.Port == "" || p.Slot == nil || !config.allows(p.Action, *p.Slot) {
		replyError(-32602, "Invalid controller binding")
		return 2
	}
	var receipt [16]byte
	if _, err := rand.Read(receipt[:]); err != nil {
		replyError(-32000, "Controller receipt unavailable")
		return 1
	}
	if err := execute(p.Port, config.baud, p.Action, *p.Slot); err != nil {
		replyError(-32000, "Controller acknowledgement unavailable")
		return 1
	}
	result := map[string]string{"outcome": "acknowledged", "receipt_id": hex.EncodeToString(receipt[:])}
	if err := encoder.Encode(reply{Version: "2.0", ID: req.ID, Result: result}); err != nil {
		return 1
	}
	return 0
}

func main() {
	config := options{}
	flag.StringVar(&config.controller, "controller", "", "configured controller ID")
	flag.IntVar(&config.baud, "baud", 115200, "controller console bitrate")
	flag.StringVar(&config.profile, "profile", resetProfile, "controller capability profile (reset-only or four-slot)")
	flag.Parse()
	if flag.NArg() != 0 || config.controller == "" || config.baud < 1200 || config.baud > 115200 ||
		(config.profile != resetProfile && config.profile != fourSlotProfile) {
		flag.Usage()
		os.Exit(2)
	}
	execute := executeControl
	if config.profile == fourSlotProfile {
		execute = executeFourSlot
	}
	os.Exit(serve(os.Stdin, os.Stdout, config, execute))
}
