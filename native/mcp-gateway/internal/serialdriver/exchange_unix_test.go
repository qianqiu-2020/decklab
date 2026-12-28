//go:build linux || darwin

package serialdriver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"decklab/mcp-gateway/internal/stationpty"
	"decklab/mcp-gateway/internal/stationuart"
	"golang.org/x/sys/unix"
)

// Send a fixture response only after the dedicated UART writer has issued
// the request. All reads (including the idle check) use the real port.
type responder struct {
	stationuart.ControlPort
	master   int
	response []byte
}

func (r responder) Write(ctx context.Context, data []byte) (int, error) {
	n, err := r.ControlPort.Write(ctx, data)
	if err != nil || n != len(data) {
		return n, err
	}
	sent, err := unix.Write(r.master, r.response)
	if err == nil && sent != len(r.response) {
		err = io.ErrShortWrite
	}
	return n, err
}

func TestDedicatedPortAtMinimumTimeout(t *testing.T) {
	master, path, err := stationpty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(master)
	m := example(t, "meter")
	m["timeout_ms"] = json.Number("200")
	p := parsed(t, m)
	x := prepared(t, p, "read-voltage", 0, 0)
	identity, ok := stationuart.PortIdentity(path)
	if !ok {
		t.Fatal("missing PTY identity")
	}
	req := stationuart.CaptureRequest{Path: path, Identity: identity, Baud: p.Baud, DataBits: 8, Parity: "N", StopBits: 1, Flow: "none"}
	port, err := stationuart.OpenDriverPort(req, time.Duration(p.TimeoutMS)*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer port.Close()
	value, err := x.Run(t.Context(), responder{port, master, []byte("+1.200E-03\n")})
	if err != nil || value != "+1.200E-03" {
		t.Fatalf("reading %q, %v", value, err)
	}
	var wire [maxFrame]byte
	n, err := unix.Read(master, wire[:])
	if err != nil || !bytes.Equal(wire[:n], x.Send) {
		t.Fatalf("wrong query length %d or read error %v", n, err)
	}
}
