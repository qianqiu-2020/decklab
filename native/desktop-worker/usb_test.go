package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestUSBRelayFramingAndShutdown(t *testing.T) {
	for _, refuse := range []bool{false, true} {
		t.Run(fmt.Sprint("refuse=", refuse), func(t *testing.T) {
			listen := func() net.Listener {
				l, err := net.Listen("tcp4", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { l.Close() })
				l.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
				return l
			}
			adb, local := listen(), listen()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				peer, err := local.Accept()
				if err == nil {
					forward(ctx, peer, adb.Addr().String(), "91", 3389)
				}
			}()
			client, err := net.Dial("tcp", local.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			server, err := adb.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer server.Close()
			client.SetDeadline(time.Now().Add(4 * time.Second))
			server.SetDeadline(time.Now().Add(4 * time.Second))
			for _, command := range []string{"host:transport-id:91", "tcp:3389"} {
				expect := fmt.Sprintf("%04x%s", len(command), command)
				frame, err := read(server, len(expect))
				if err != nil || string(frame) != expect {
					t.Fatal("incorrect ADB selection")
				}
				if refuse {
					write(server, []byte("FAIL"))
					break
				}
				write(server, []byte("OKAY"))
			}
			if !refuse {
				write(client, []byte("client"))
				if err := client.(*net.TCPConn).CloseWrite(); err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(server)
				if err != nil || string(data) != "client" {
					t.Fatal("incomplete client data", err)
				}
				write(server, []byte("server"))
				server.Close()
			}
			reply, err := io.ReadAll(client)
			if err != nil || refuse && len(reply) != 0 || !refuse && string(reply) != "server" {
				t.Fatal("unexpected relay response", err)
			}
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("relay did not shut down")
			}
		})
	}
}

func TestUSBRejectsUnboundOrMismatchedConnections(t *testing.T) {
	for _, id := range []string{"", "-1", "0", "019", "1 ", "default"} {
		if transportID(id) {
			t.Fatal("invalid USB identifier")
		}
	}
	for _, argv := range [][]string{{}, {"adb", "shell"}, {"adb", "-t", "1", "shell", "-T", "fixture"}} {
		if _, err := adbPipe(argv, "2"); err != errConfig {
			t.Fatal("unbound ADB process")
		}
	}
	r, err := newRelay("123", 3389, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.listener.Addr().(*net.TCPAddr).IP.IsLoopback() {
		t.Fatal("non-local relay")
	}
	r.close()
}
