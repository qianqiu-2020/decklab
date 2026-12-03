// Command modbus-driver is an independently installed DeckLab control driver
// for Modbus RTU relay slots with hardware-timed automatic return.
package main

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"time"
)

const (
	protocol      = 1
	driverID      = "modbus-relay"
	maxFrame      = 8 * 1024
	serialTimeout = 2 * time.Second
)

var errAcknowledgement = errors.New("Modbus response does not acknowledge the request")

type options struct {
	controller string
	unit       int
	baud       int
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
	Slot       int    `json:"slot"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcReply struct {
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
	var req request
	err = json.Unmarshal(line, &req)
	return req, err
}

func serve(input io.Reader, output io.Writer, config options, exchange func(string, int, [8]byte) error) int {
	reader := bufio.NewReaderSize(input, maxFrame)
	encoder := json.NewEncoder(output)
	req, err := readRequest(reader)
	if err != nil || req.Version != "2.0" || req.ID == "" {
		return 2
	}
	replyError := func(code int, message string) {
		_ = encoder.Encode(rpcReply{Version: "2.0", ID: req.ID, Error: &rpcError{Code: code, Message: message}})
	}
	if req.Method != "driver.describe" || req.Params != (params{Protocol: protocol}) {
		replyError(-32602, "Invalid driver request")
		return 2
	}
	description := map[string]any{"id": driverID, "protocol": protocol, "actions": []string{"reset"}}
	if err := encoder.Encode(rpcReply{Version: "2.0", ID: req.ID, Result: description}); err != nil {
		return 2
	}
	req, err = readRequest(reader)
	if err == io.EOF {
		return 0 // The collector may stop after checking capabilities.
	}
	if err != nil || req.Version != "2.0" || req.ID == "" {
		return 2
	}
	p := req.Params
	if req.Method != "control.execute" || p.Protocol != protocol || p.Controller != config.controller ||
		p.Action != "reset" || p.Serial == "" || !validPort(p.Port) || p.Slot < 1 || p.Slot > 65536 {
		replyError(-32602, "Invalid relay binding")
		return 2
	}
	var receipt [16]byte
	if _, err := rand.Read(receipt[:]); err != nil {
		replyError(-32000, "Relay acknowledgement unavailable")
		return 1
	}
	frame := coilFrame(config.unit, p.Slot)
	if err := exchange(p.Port, config.baud, frame); err != nil {
		replyError(-32000, "Relay acknowledgement unavailable")
		return 1
	}
	result := map[string]string{"outcome": "acknowledged", "receipt_id": hex.EncodeToString(receipt[:])}
	if err := encoder.Encode(rpcReply{Version: "2.0", ID: req.ID, Result: result}); err != nil {
		return 1
	}
	return 0
}

func coilFrame(unit, slot int) [8]byte {
	frame := [8]byte{byte(unit), 5, 0, 0, 0xff, 0, 0, 0}
	binary.BigEndian.PutUint16(frame[2:4], uint16(slot-1))
	crc := uint16(0xffff)
	for _, value := range frame[:6] {
		crc ^= uint16(value)
		for range 8 {
			if crc&1 == 1 {
				crc = crc>>1 ^ 0xa001
			} else {
				crc >>= 1
			}
		}
	}
	binary.LittleEndian.PutUint16(frame[6:], crc)
	return frame
}

func relayGap(baud int) time.Duration {
	return max(1750*time.Microsecond, 42*time.Second/time.Duration(baud))
}

func checkEcho(frame, echo [8]byte) error {
	if frame != echo {
		return errAcknowledgement
	}
	return nil
}

func main() {
	config := options{}
	flag.StringVar(&config.controller, "controller", "", "configured controller ID")
	flag.IntVar(&config.unit, "unit", 1, "Modbus unit address (1–247)")
	flag.IntVar(&config.baud, "baud", 9600, "serial speed (4800, 9600, 19200, 38400, 57600 or 115200)")
	flag.Parse()
	if flag.NArg() != 0 || config.controller == "" || config.unit < 1 || config.unit > 247 {
		flag.Usage()
		os.Exit(2)
	}
	switch config.baud {
	case 4800, 9600, 19200, 38400, 57600, 115200:
	default:
		flag.Usage()
		os.Exit(2)
	}
	os.Exit(serve(os.Stdin, os.Stdout, config, exchangeFrame))
}
