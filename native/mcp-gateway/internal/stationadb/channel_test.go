package stationadb

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

func TestChannelSingleDispatch(t *testing.T) {
	t.Setenv("DECKLAB_NATIVE_ADB_COMMAND", "1")
	for _, kind := range []string{"exit", "truncated", "cancel", "malformed"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			count := 0
			done := make(chan error, 2)
			dial := func(context.Context) (net.Conn, error) {
				c, s := net.Pipe()
				count++
				go func(probe bool) {
					defer s.Close()
					s.SetDeadline(time.Now().Add(2 * time.Second))
					done <- func() error {
						if probe {
							if e := expectCommandService(s, "host-transport-id:7:features"); e != nil {
								return e
							}
							_, e := io.WriteString(s, "0008shell_v2")
							return e
						}
						if e := expectCommandService(s, "host:transport-id:7"); e != nil {
							return e
						}
						if e := expectCommandService(s, "shell,v2,raw:echo 1"); e != nil {
							return e
						}
						if e := (frame{channel: stdoutChannel, data: []byte("start")}).write(s); e != nil {
							return e
						}
						if e := expectCommandFrame(s, stdinChannel, []byte("payload")); e != nil {
							return e
						}
						if e := expectCommandFrame(s, closeStdin, nil); e != nil {
							return e
						}
						if e := (frame{channel: stderrChannel, data: []byte("diagnostic")}).write(s); e != nil {
							return e
						}
						switch kind {
						case "truncated":
							return nil
						case "cancel":
							cancel()
							if _, e := io.Copy(io.Discard, s); e != nil {
								return e
							}
							return nil
						case "malformed":
							return (frame{channel: exitChannel, data: []byte{1, 2}}).write(s)
						}
						return (frame{channel: exitChannel, data: []byte{9}}).write(s)
					}()
				}(count == 1)
				return c, nil
			}
			d, window := testUSBTraffic(t, "7")
			ch, e := prepareADB(ctx, d, "", dial)
			if e != nil {
				t.Fatal(e)
			}
			defer ch.Close()
			var out, errOut bytes.Buffer
			code, e := ch.Run(ctx, "echo 1", strings.NewReader("payload"), &out, &errOut)
			if tx, rx, ok := window.Bytes(d.Port, d.Generation); !ok || tx != 7 || rx != 15 {
				t.Fatal("expected only command payloads", tx, rx, ok)
			}
			for range 2 {
				if e := <-done; e != nil {
					t.Fatal(e)
				}
			}
			if (kind == "exit") != (e == nil) || kind == "exit" && code != 9 || out.String() != "start" || errOut.String() != "diagnostic" || count != 2 {
				t.Fatal(fmt.Sprint(code, e, out.String(), errOut.String(), count))
			}
			if _, e = ch.Run(ctx, "echo 1", nil, io.Discard, io.Discard); e == nil {
				t.Fatal("channel replayed")
			}
		})
	}
}

type pendingDialogue struct {
	started chan struct{}
	stopped chan struct{}
}

func (d *pendingDialogue) Read([]byte) (int, error) {
	close(d.started)
	<-d.stopped
	return 0, io.EOF
}
func (d *pendingDialogue) StopInput() { close(d.stopped) }

func TestChannelEndsWaitingDialogue(t *testing.T) {
	for _, outcome := range []string{"disconnect", "exit", "invalid"} {
		t.Run(outcome, func(t *testing.T) {
			client, server := net.Pipe()
			defer server.Close()
			ch := &adbChannel{conn: client, id: "7"}
			pending := &pendingDialogue{make(chan struct{}), make(chan struct{})}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := ch.Run(ctx, "test", pending, io.Discard, io.Discard)
				done <- err
			}()
			if err := expectCommandService(server, "shell,v2,raw:test"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-pending.started:
			case <-ctx.Done():
				t.Fatal("no stdin reader")
			}
			switch outcome {
			case "disconnect":
				server.Close()
			case "invalid":
				_ = (frame{channel: stdoutChannel + 100, data: []byte("invalid")}).write(server)
			case "exit":
				_ = (frame{channel: exitChannel, data: []byte{0}}).write(server)
			}
			select {
			case err := <-done:
				if (err == nil) != (outcome == "exit") {
					t.Fatal(outcome, err)
				}
			case <-ctx.Done():
				t.Fatal("reader blocked on disconnected shell")
			}
		})
	}
}
