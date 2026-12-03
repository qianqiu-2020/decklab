package stationadb

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func commandFixture(t *testing.T, features string) (client, adb net.Conn, stationDone <-chan error) {
	t.Helper()
	client, local := pair(t)
	featuresClient, featuresServer := pair(t)
	driver, adb := pair(t)
	for _, conn := range []net.Conn{client, adb, featuresServer} {
		if err := conn.SetDeadline(time.Now().Add(4 * time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		defer local.Close()
		next := featuresClient
		done <- serve(local, testKey, func() {}, func() (net.Conn, error) {
			if next == nil {
				return nil, errors.New("unexpected third connection")
			}
			conn := next
			if conn == featuresClient && features == "shell_v2,sync_v2" {
				next = driver
			} else {
				next = nil
			}
			return conn, nil
		}, nil, nil, nil)
	}()
	if err := json.NewEncoder(client).Encode(request{Key: testKey, Operation: "run-command", TransportID: "7"}); err != nil {
		t.Fatal(err)
	}
	if err := expectCommandService(featuresServer, "host-transport-id:7:features"); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(featuresServer, "%04x%s", len(features), features); err != nil {
		t.Fatal(err)
	}
	_ = featuresServer.Close()
	return client, adb, done
}

func expectCommandService(conn net.Conn, expected string) error {
	service, err := readService(conn)
	if err != nil || service != expected {
		return fmt.Errorf("ADB service %q: %v (expected %q)", service, err, expected)
	}
	_, err = io.WriteString(conn, "OKAY")
	return err
}

func expectCommandFrame(reader io.Reader, channel byte, value []byte) error {
	part, err := readFrame(reader)
	if err != nil || part.channel != channel || !bytes.Equal(part.data, value) {
		return fmt.Errorf("channel %d, output bytes %d and read error %v (wanted channel %d and %d bytes)",
			part.channel, len(part.data), err, channel, len(value))
	}
	return nil
}

func TestRawCommandPassesBinaryInputAndReadsOutputConcurrently(t *testing.T) {
	t.Setenv("TERM", "xterm-256color")
	client, adb, station := commandFixture(t, "shell_v2,sync_v2")
	const command = "serial='serial with quotes'\n[ \"$serial\" = 'serial with quotes' ] || exit 125\nprintf command"
	artifact := bytes.Repeat([]byte{0, 0xff, 0x80, 0x0a}, frameLimit/4)
	diagnostic := bytes.Repeat([]byte{'x'}, 64*1024)
	board := make(chan error, 1)
	go func() {
		board <- func() error {
			if err := expectCommandService(adb, "host:transport-id:7"); err != nil {
				return err
			}
			if err := expectCommandService(adb, "shell,v2,TERM=xterm-256color,raw:"+command); err != nil {
				return err
			}
			// net.Pipe is unbuffered. The child emits its entire diagnostic
			// before reading input, which detects a non-duplex bridge.
			if err := (frame{stderrChannel, diagnostic}).write(adb); err != nil {
				return err
			}
			for start := 0; start < len(artifact); start += 16 * 1024 {
				if err := expectCommandFrame(adb, stdinChannel, artifact[start:start+16*1024]); err != nil {
					return err
				}
			}
			if err := expectCommandFrame(adb, closeStdin, nil); err != nil {
				return err
			}
			for _, part := range []frame{
				{stdoutChannel, []byte("stdout\n\x1eDECKLAB-ADB-")},
				{stdoutChannel, []byte("marker:7\n")},
				{exitChannel, []byte{0}},
			} {
				if err := part.write(adb); err != nil {
					return err
				}
			}
			return nil
		}()
	}()
	if err := expectCommandFrame(client, readyChannel, nil); err != nil {
		t.Fatal(err)
	}
	if err := (frame{commandStart, []byte(command)}).write(client); err != nil {
		t.Fatal(err)
	}
	if err := expectCommandFrame(client, commandStarted, nil); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() {
		for start := 0; start < len(artifact); start += 16 * 1024 {
			part := frame{stdinChannel, artifact[start : start+16*1024]}
			if err := part.write(client); err != nil {
				sent <- err
				return
			}
		}
		sent <- (frame{channel: closeStdin}).write(client)
	}()
	for _, expected := range []frame{
		{stderrChannel, diagnostic},
		{stdoutChannel, []byte("stdout\n\x1eDECKLAB-ADB-")},
		{stdoutChannel, []byte("marker:7\n")},
		{exitChannel, []byte{0}},
	} {
		if err := expectCommandFrame(client, expected.channel, expected.data); err != nil {
			t.Fatal(err)
		}
	}
	for _, wait := range []<-chan error{station, sent, board} {
		if err := <-wait; err != nil {
			t.Fatal(err)
		}
	}
}

func TestLegacyAdbIsReportedBeforeIssuance(t *testing.T) {
	client, _, station := commandFixture(t, "sync_v2,not_shell_v2")
	if err := expectCommandFrame(client, commandUnsupported, nil); err != nil {
		t.Fatal(err)
	}
	if err := <-station; err != nil {
		t.Fatal(err)
	}
}

func TestCommandCancellationClosesADBWithoutRetry(t *testing.T) {
	t.Setenv("TERM", "")
	for _, stage := range []string{"prepared", "negotiating", "receiving"} {
		t.Run(stage, func(t *testing.T) {
			client, adb, station := commandFixture(t, "shell_v2,sync_v2")
			negotiating := make(chan error, 1)
			board := make(chan error, 1)
			stopped := make(chan struct{})
			go func() {
				board <- func() error {
					if err := expectCommandService(adb, "host:transport-id:7"); err != nil {
						return err
					}
					if stage == "receiving" {
						if err := expectCommandService(adb, "shell,v2,raw:fixture"); err != nil {
							return err
						}
						if err := expectCommandFrame(adb, closeStdin, nil); err != nil {
							return err
						}
					} else if stage == "negotiating" {
						got, err := readService(adb)
						if err == nil && got != "shell,v2,raw:fixture" {
							err = fmt.Errorf("unexpected service %q", got)
						}
						negotiating <- err
						if err != nil {
							return err
						}
					}
					close(stopped)
					var unexpected [1]byte
					if _, err := adb.Read(unexpected[:]); !errors.Is(err, io.EOF) {
						return fmt.Errorf("expected closed ADB transport, got %v", err)
					}
					return nil
				}()
			}()
			if err := expectCommandFrame(client, readyChannel, nil); err != nil {
				t.Fatal(err)
			}
			if stage != "prepared" {
				if err := (frame{commandStart, []byte("fixture")}).write(client); err != nil {
					t.Fatal(err)
				}
			}
			if stage == "receiving" {
				if err := expectCommandFrame(client, commandStarted, nil); err != nil {
					t.Fatal(err)
				}
				if err := (frame{channel: closeStdin}).write(client); err != nil {
					t.Fatal(err)
				}
			} else if stage == "negotiating" {
				if err := <-negotiating; err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-stopped:
			case err := <-board:
				t.Fatalf("ADB fixture ended before cancellation: %v", err)
			case <-time.After(4 * time.Second):
				t.Fatal("the cancelable ADB stage did not start")
			}
			_ = client.Close()
			select {
			case err := <-board:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("client cancellation did not close its selected ADB transport")
			}
			if err := <-station; err == nil {
				t.Fatal("a disconnected command must not claim success")
			}
		})
	}
}
