package stationuart

import (
	"bytes"
	"context"
	"errors"
	"io"
)

// RelayPort keeps exclusive ownership of a dedicated bus through one exchange.
type RelayPort interface {
	Exchange(context.Context, [8]byte) error
	Close()
}

var ErrRelayUnsupported = errors.New("本机串口组件不支持所选继电器端口")

func exchangeRelay(ctx context.Context, frame [8]byte, write, read func([]byte) (int, error)) error {
	for offset := 0; offset < len(frame); {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := write(frame[offset:])
		if err != nil {
			return err
		}
		if count == 0 {
			return io.ErrShortWrite
		}
		offset += count
	}
	var echo [8]byte
	for offset := 0; offset < len(echo); {
		if err := ctx.Err(); err != nil {
			return err
		}
		count, err := read(echo[offset:])
		if err != nil {
			return err
		}
		offset += count
		if !bytes.Equal(echo[:offset], frame[:offset]) {
			return errors.New("继电器回显与请求不符")
		}
	}
	return nil
}
