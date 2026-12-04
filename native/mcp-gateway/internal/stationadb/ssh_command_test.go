package stationadb

import (
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type failedSSHOutput struct {
	net.Conn
}

func (failedSSHOutput) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestSSHOutputFailureClosesTheConnectionThatOwnsTheOutput(t *testing.T) {
	for _, bulk := range []bool{false, true} {
		name := "interactive"
		if bulk {
			name = "command"
		}
		t.Run(name, func(t *testing.T) {
			command, receiver := pair(t)
			verified, board := pair(t)
			deadline := time.Now().Add(time.Second)
			for _, conn := range []net.Conn{command, receiver, verified, board} {
				if err := conn.SetDeadline(deadline); err != nil {
					t.Fatal(err)
				}
			}
			output := sshOutput{stdoutChannel, failedSSHOutput{command}, verified, &sync.Mutex{}, bulk}
			if n, err := output.Write([]byte("fixture output")); n != 0 || !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("failed write gave %d bytes, error %v", n, err)
			}
			closed, open, writer := board, receiver, command
			if bulk {
				closed, open, writer = receiver, board, verified
			}
			var value [1]byte
			if _, err := closed.Read(value[:]); !errors.Is(err, io.EOF) {
				t.Fatalf("expected failed output owner to disconnect, got %v", err)
			}
			written := make(chan error, 1)
			go func() {
				_, err := io.WriteString(writer, "x")
				written <- err
			}()
			if _, err := io.ReadFull(open, value[:]); err != nil || value[0] != 'x' {
				t.Fatalf("unrelated connection stopped carrying bytes: %v", err)
			}
			if err := <-written; err != nil {
				t.Fatal(err)
			}
		})
	}
}
