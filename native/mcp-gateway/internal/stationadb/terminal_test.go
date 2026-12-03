package stationadb

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const testKey = "private-test-key"
const testBoot = "12345678-1234-1234-1234-1234567890ab"

func pair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return a, b
}

func readService(reader io.Reader) (string, error) {
	var header [4]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return "", err
	}
	length, err := strconv.ParseUint(string(header[:]), 16, 16)
	if err != nil {
		return "", err
	}
	data := make([]byte, length)
	_, err = io.ReadFull(reader, data)
	return string(data), err
}

func adbPeer(adb net.Conn, reject bool) error {
	claim, err := readService(adb)
	if err != nil || claim != "host:transport-id:7" {
		return fmt.Errorf("ADB transport claim %q: %v", claim, err)
	}
	if _, err := io.WriteString(adb, "OKAY"); err != nil {
		return err
	}
	command, err := readService(adb)
	if err != nil {
		return err
	}
	for _, snippet := range []string{"shell,v2,TERM=xterm-256color,pty:", "serial=fixture", shellQuote("T'123"), testBoot, "|| exit 125"} {
		if !strings.Contains(command, snippet) {
			return fmt.Errorf("missing shell setup %q", snippet)
		}
	}
	if _, err := io.WriteString(adb, "OKAY"); err != nil {
		return err
	}
	if reject {
		return (frame{exitChannel, []byte{125}}).write(adb)
	}
	marker := regexp.MustCompile(`printf '%s' ([0-9a-f]{32})`).FindStringSubmatch(command)
	if len(marker) != 2 {
		return errors.New("missing identity marker")
	}
	if err := (frame{stdoutChannel, []byte(marker[1][:3])}).write(adb); err != nil {
		return err
	}
	if err := (frame{stdoutChannel, []byte(marker[1][3:] + "$ ")}).write(adb); err != nil {
		return err
	}
	for _, expected := range []frame{
		{resizeChannel, []byte("32x120,0x0\x00")},
		{stdinChannel, []byte("uname\n")},
		{resizeChannel, []byte("25x80,0x0\x00")},
	} {
		data, err := readFrame(adb)
		if err != nil || data.channel != expected.channel || !bytes.Equal(data.data, expected.data) {
			return fmt.Errorf("unexpected input %v: %v", data, err)
		}
	}
	if err := (frame{stderrChannel, []byte("board output\n")}).write(adb); err != nil {
		return err
	}
	return (frame{exitChannel, []byte{0}}).write(adb)
}

func TestVerifiedADBShell(t *testing.T) {
	for _, reject := range []bool{false, true} {
		t.Run(fmt.Sprintf("reject_%v", reject), func(t *testing.T) {
			client, local := pair(t)
			driver, adb := pair(t)
			for _, conn := range []net.Conn{client, adb} {
				if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
					t.Fatal(err)
				}
			}
			stationDone := make(chan error, 1)
			boardDone := make(chan error, 1)
			go func() {
				defer local.Close()
				stationDone <- serve(local, testKey, func() {}, func() (net.Conn, error) { return driver, nil }, nil, nil, nil)
			}()
			go func() { boardDone <- adbPeer(adb, reject) }()
			if err := json.NewEncoder(client).Encode(request{Key: testKey, Operation: "open-terminal", TransportID: "7",
				Serial: "T'123", BootID: testBoot, IdentityScript: "serial=fixture", Rows: 32, Cols: 120}); err != nil {
				t.Fatal(err)
			}
			read := func(c byte, value string) {
				t.Helper()
				data, err := readFrame(client)
				if err != nil || data.channel != c || string(data.data) != value {
					t.Fatalf("received %v, %v, wanted %d %q", data, err, c, value)
				}
			}
			if reject {
				if err := <-stationDone; err == nil || !strings.Contains(err.Error(), "未确认板卡") {
					t.Fatalf("expected identity rejection, got %v", err)
				}
				if _, err := readFrame(client); err != io.EOF {
					t.Fatalf("unverified shell sent output: %v", err)
				}
			} else {
				read(readyChannel, "")
				read(stdoutChannel, "$ ")
				for _, input := range []frame{{stdinChannel, []byte("uname\n")}, {resizeChannel, []byte("25x80,0x0\x00")}} {
					if err := input.write(client); err != nil {
						t.Fatal(err)
					}
				}
				read(stderrChannel, "board output\n")
				read(exitChannel, "\x00")
				if err := <-stationDone; err != nil {
					t.Fatal(err)
				}
			}
			if err := <-boardDone; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoopbackClientMustAuthenticateBeforeDialingADB(t *testing.T) {
	client, local := pair(t)
	done := make(chan error, 1)
	go func() {
		done <- serve(local, testKey, func() {}, func() (net.Conn, error) { return nil, errors.New("must not reach adb") }, nil, nil, nil)
	}()
	if err := json.NewEncoder(client).Encode(request{Key: "wrong", Operation: "list-usb"}); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "鉴权失败") {
		t.Fatalf("expected authentication failure, got %v", err)
	}
}

func TestStationDecisionsReuseConnectionWithoutDialingADB(t *testing.T) {
	client, local := pair(t)
	if err := client.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- serve(local, testKey, func() {}, func() (net.Conn, error) { return nil, errors.New("must not reach adb") }, nil, nil, nil)
	}()
	req := request{Key: testKey, Operation: "station-policy"}
	if err := json.NewEncoder(client).Encode(req); err != nil {
		t.Fatal(err)
	}
	reply, err := readFrame(client)
	if err != nil || reply.channel != readyChannel {
		t.Fatalf("unexpected policy handshake %v: %v", reply, err)
	}
	for _, tc := range []struct{ request, expected string }{
		{`{"operation":"board-lease","payload":{"action":"check"}}`, `{"code":"allow"}`},
		{`{"operation":"terminal-control","payload":{"action":"control","target":{"actor":"web","client_id":"page-a"},"controller":{"actor":"device-agent/fixture"},"takeover":true}}`,
			`{"code":"remember-current"}`},
		{`{"operation":"task-policy","payload":{"event":"complete","state":"running","outcome":"issued"}}`,
			`{"state":"completed","outcome":"acknowledged","hold":"keep"}`},
	} {
		if _, err := io.WriteString(client, tc.request+"\n"); err != nil {
			t.Fatal(err)
		}
		reply, err := readFrame(client)
		if err != nil || reply.channel != policyChannel || string(reply.data) != tc.expected {
			t.Fatalf("unexpected policy reply %v: %v", reply, err)
		}
	}
	_ = client.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUSBListingAndLegacySelection(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy_%v", legacy), func(t *testing.T) {
			dial := func() (net.Conn, error) {
				a, b := net.Pipe()
				go func() {
					defer b.Close()
					service, err := readService(b)
					if err != nil {
						t.Error(err)
						return
					}
					switch service {
					case "host:track-devices-proto-text":
						if legacy {
							_, err = io.WriteString(b, "FAIL")
						} else {
							data := "device {\n  state: DEVICE\n  connection_type: USB\n  transport_id: 3\n}\n" +
								"device {\n  state: DEVICE\n  connection_type: SOCKET\n  transport_id: 5\n}\n" +
								"device {\n  state: OFFLINE\n  connection_type: USB\n  transport_id: 7\n}\n"
							_, err = fmt.Fprintf(b, "OKAY%04x%s", len(data), data)
						}
					case "host:tport:usb":
						if !legacy {
							t.Error("unexpected legacy USB selection")
						}
						_, err = io.WriteString(b, "OKAY")
						if err == nil {
							err = binary.Write(b, binary.LittleEndian, uint64(11))
						}
					default:
						t.Errorf("unknown USB discovery service %q", service)
					}
					if err != nil {
						t.Error(err)
					}
				}()
				return a, nil
			}
			want := []string{"3"}
			if legacy {
				want = []string{"11"}
			}
			if ids, err := listUSB(dial); err != nil || !slices.Equal(ids, want) {
				t.Fatalf("USB transports %v, %v", ids, err)
			}
		})
	}
}
