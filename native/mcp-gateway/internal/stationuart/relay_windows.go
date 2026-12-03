package stationuart

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

const RelayAvailable = true

type windowsRelay struct {
	com      *comHandle
	disposed sync.Once
}

func OpenRelay(req CaptureRequest, limit time.Duration) (RelayPort, error) {
	com, err := openCOM(req.Path)
	if errors.Is(err, ErrCOMUnsupported) {
		return nil, ErrRelayUnsupported
	}
	if err != nil {
		return nil, err
	}
	if err := com.Configure(req); err != nil {
		_ = com.Close()
		return nil, err
	}
	millis := uint32((limit + time.Millisecond - 1) / time.Millisecond)
	if err := windows.SetCommTimeouts(com.handle, &windows.CommTimeouts{
		ReadTotalTimeoutConstant: 100, WriteTotalTimeoutConstant: millis,
	}); err != nil {
		_ = com.Close()
		return nil, err
	}
	if err := windows.PurgeComm(com.handle, windows.PURGE_RXCLEAR); err != nil {
		_ = com.Close()
		return nil, err
	}
	return &windowsRelay{com: com}, nil
}

func (port *windowsRelay) Exchange(ctx context.Context, frame [8]byte) error {
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
		case <-ctx.Done():
			port.Close()
		}
	}()
	return exchangeRelay(ctx, frame, func(data []byte) (int, error) {
		count, err := port.com.Write(data)
		if err == nil && count != len(data) {
			err = io.ErrShortWrite
		}
		return count, err
	}, port.com.Read)
}

func (port *windowsRelay) Close() {
	port.disposed.Do(func() { _ = port.com.Close() })
}
