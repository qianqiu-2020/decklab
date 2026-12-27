//go:build linux || darwin

package stationuart

import (
	"context"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestControlPortOwnsDedicatedReaderAndWriter(t *testing.T) {
	master, req := newTestPTY(t)
	port, err := OpenControlPort(req.Path, req.Baud, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(port.Close)
	guardedWriteFDs(t, req.Identity, 1, 1)
	if competing, err := OpenCapture(req); err == nil {
		competing.Close()
		t.Fatal("opened another reader on the control port")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	command := []byte("status\n")
	if n, err := port.Write(ctx, command); err != nil || n != len(command) {
		t.Fatalf("write returned %d, %v", n, err)
	}
	if got := string(readGuardedWritePTY(t, master, len(command))); got != string(command) {
		t.Fatalf("transmitted %q", got)
	}
	response := []byte("b0=0 b1=0 b2=0 b3=0\r\n")
	if n, err := unix.Write(master, response); err != nil || n != len(response) {
		t.Fatalf("write to PTY master returned %d, %v", n, err)
	}
	read := make([]byte, len(response))
	for offset := 0; offset < len(read); {
		n, err := port.Read(ctx, read[offset:])
		if err != nil || n < 1 {
			t.Fatalf("read returned %d, %v", n, err)
		}
		offset += n
	}
	if string(read) != string(response) {
		t.Fatalf("received %q", read)
	}
}
