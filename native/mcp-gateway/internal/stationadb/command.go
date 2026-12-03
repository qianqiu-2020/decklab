package stationadb

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// The collector sends its existing serial/boot-guarded shell wrapper only
// after it durably records issuance. The transport is never reopened here.
const (
	commandStart       byte = 13
	commandStarted     byte = 14
	commandUnsupported byte = 15
	commandLimit            = 0xff00
)

var rawTerminalType = regexp.MustCompile(`^[A-Za-z0-9_.+\-]{1,64}$`)

func supportsRawCommand(dial func() (net.Conn, error), endpoint string) (bool, error) {
	adb, err := dial()
	if err != nil {
		return false, err
	}
	defer adb.Close()
	if err := adb.SetDeadline(time.Now().Add(setupTimeout)); err != nil {
		return false, err
	}
	if err := smartRequest(adb, "host-transport-id:"+endpoint+":features"); err != nil {
		return false, err
	}
	var length [4]byte
	if _, err := io.ReadFull(adb, length[:]); err != nil {
		return false, err
	}
	size, err := strconv.ParseUint(string(length[:]), 16, 16)
	if err != nil {
		return false, err
	}
	features := make([]byte, size)
	if _, err := io.ReadFull(adb, features); err != nil {
		return false, err
	}
	for _, feature := range strings.Split(string(features), ",") {
		if feature == "shell_v2" {
			return true, nil
		}
	}
	return false, nil
}

func serveCommand(input io.Reader, client, adb net.Conn, endpoint string) error {
	if err := adb.SetDeadline(time.Now().Add(setupTimeout)); err != nil {
		return err
	}
	if err := smartRequest(adb, "host:transport-id:"+endpoint); err != nil {
		return err
	}
	if err := client.SetDeadline(time.Now().Add(setupTimeout)); err != nil {
		return err
	}
	if err := (frame{channel: readyChannel}).write(client); err != nil {
		return err
	}
	start, err := readFrame(input)
	if err != nil {
		return err
	}
	if start.channel != commandStart || len(start.data) == 0 || len(start.data) > commandLimit ||
		!utf8.Valid(start.data) || bytes.IndexByte(start.data, 0) >= 0 {
		return errors.New("ADB 命令启动参数无效")
	}
	deadline := time.Now().Add(setupTimeout)
	if err := adb.SetDeadline(deadline); err != nil {
		return err
	}
	if err := client.SetDeadline(deadline); err != nil {
		return err
	}
	started, done := make(chan struct{}), make(chan struct{})
	defer close(done)
	// Watch the client even during shell negotiation. No input may reach
	// the ADB smart socket before it has accepted the shell service.
	go forwardCommandInput(input, adb, started, done)
	service := "shell,v2,"
	if term := os.Getenv("TERM"); rawTerminalType.MatchString(term) {
		service += "TERM=" + term + ","
	}
	if err := smartRequest(adb, service+"raw:"+string(start.data)); err != nil {
		return errors.New("ADB 未确认启动命令")
	}
	if err := adb.SetDeadline(time.Time{}); err != nil {
		return err
	}
	if err := (frame{channel: commandStarted}).write(client); err != nil {
		return err
	}
	if err := client.SetDeadline(time.Time{}); err != nil {
		return err
	}
	close(started)
	for {
		part, err := readFrame(adb)
		if err != nil {
			return errors.New("ADB USB transport disconnected")
		}
		switch part.channel {
		case stdoutChannel, stderrChannel:
			if err := part.write(client); err != nil {
				return err
			}
		case exitChannel:
			if len(part.data) != 1 {
				return errors.New("ADB 命令退出通道无效")
			}
			return part.write(client)
		default:
			return errors.New("ADB 返回了未知命令通道")
		}
	}
}

func forwardCommandInput(input io.Reader, adb net.Conn, started, done <-chan struct{}) {
	defer adb.Close()
	remaining := frameLimit
	closed := false
	writable := true
	for {
		part, err := readFrame(input)
		if err != nil {
			return
		}
		if closed || (part.channel != stdinChannel && (part.channel != closeStdin || len(part.data) != 0)) ||
			len(part.data) > remaining {
			return
		}
		remaining -= len(part.data)
		closed = part.channel == closeStdin
		select {
		case <-done:
			return
		case <-started:
		}
		// Input failure alone does not discard a simultaneously delivered
		// output/exit receipt. Keep watching for cancellation.
		if writable {
			writable = adb.SetWriteDeadline(time.Now().Add(setupTimeout)) == nil && part.write(adb) == nil
		}
		// CLOSE_STDIN belongs to the board shell. Keep the connection open
		// for its output and separately detect cancellation by client EOF.
	}
}
