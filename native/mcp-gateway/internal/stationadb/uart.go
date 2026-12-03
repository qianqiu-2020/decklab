package stationadb

import (
	"bufio"
	"errors"
	"io"
	"net"
	"time"

	"decklab/mcp-gateway/internal/stationuart"
)

func serveUART(input *bufio.Reader, client net.Conn, req stationuart.CaptureRequest) error {
	capture, err := stationuart.OpenCapture(req)
	if err != nil {
		return err
	}
	var readError error
	transportError := func() error {
		defer capture.Close()
		if err := (frame{channel: readyChannel}).write(client); err != nil {
			return err
		}
		if err := client.SetReadDeadline(time.Time{}); err != nil {
			return err
		}
		stop := make(chan struct{})
		go func() {
			// An authenticated UART reader takes no input on this connection.
			// The collector half-closes it to release the tty cooperatively.
			_, _ = input.ReadByte()
			close(stop)
		}()
		buffer := make([]byte, 65536)
		for {
			n, checked, err := capture.Read(buffer, stop)
			if err != nil {
				readError = err
				return nil
			}
			data := frame{channel: uartHealth}
			if !checked {
				data = frame{channel: stdoutChannel, data: buffer[:n]}
			}
			if err := writeUARTFrame(client, data); err != nil {
				return err
			}
		}
	}()
	if transportError != nil {
		return nil
	}
	if !errors.Is(readError, io.EOF) {
		if err := writeUARTFrame(client, frame{errorChannel, []byte(readError.Error())}); err != nil {
			return nil
		}
	}
	// Only acknowledge after closing the descriptor and dropping flock.
	return writeUARTFrame(client, frame{channel: exitChannel})
}

func writeUARTFrame(client net.Conn, data frame) error {
	if err := client.SetWriteDeadline(time.Now().Add(1500 * time.Millisecond)); err != nil {
		return err
	}
	return data.write(client)
}
