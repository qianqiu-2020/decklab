package stationuart

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const COMAvailable = true

type comHandle struct {
	handle, readEvent, writeEvent windows.Handle
	mu                            sync.Mutex
	writer                        chan struct{}
	pending                       sync.WaitGroup
	closed                        bool
	original                      *windows.CommTimeouts
}

func OpenCOM(port string) (COMPort, error) {
	handle, err := openCOM(port)
	if err != nil {
		return nil, err
	}
	return handle, nil
}

func openCOM(port string) (*comHandle, error) {
	if !comName.MatchString(port) {
		return nil, ErrCOMUnsupported
	}
	name, err := windows.UTF16PtrFromString(`\\.\` + strings.ToUpper(port))
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OVERLAPPED, 0)
	if err != nil {
		return nil, comOpenError(err)
	}
	return ownCOMHandle(handle)
}

// ownCOMHandle takes responsibility for the handle even if event setup fails.
func ownCOMHandle(handle windows.Handle) (*comHandle, error) {
	read, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	write, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		_ = windows.CloseHandle(read)
		_ = windows.CloseHandle(handle)
		return nil, err
	}
	return &comHandle{handle: handle, readEvent: read, writeEvent: write, writer: make(chan struct{}, 1)}, nil
}

func comOpenError(err error) error {
	return openError(comError(err), windows.ERROR_ACCESS_DENIED, windows.ERROR_SHARING_VIOLATION, windows.ERROR_BUSY, windows.ERROR_LOCK_VIOLATION)
}

func comError(err error) error {
	if errors.Is(err, windows.ERROR_INVALID_FUNCTION) || errors.Is(err, windows.ERROR_NOT_SUPPORTED) {
		return ErrCOMUnsupported
	}
	return err
}

func (c *comHandle) Configure(req CaptureRequest) error {
	if req.Baud < 50 || req.Baud > 4000000 || req.DataBits < 5 || req.DataBits > 8 ||
		(req.Parity != "N" && req.Parity != "E" && req.Parity != "O") ||
		(req.StopBits != 1 && req.StopBits != 2) ||
		(req.Flow != "none" && req.Flow != "rtscts" && req.Flow != "xonxoff") {
		return errors.New("Windows COM 串口参数无效")
	}
	var original windows.CommTimeouts
	if err := windows.GetCommTimeouts(c.handle, &original); err != nil {
		return comError(err)
	}
	c.original = &original
	if err := windows.SetupComm(c.handle, 4096, 4096); err != nil {
		return comError(err)
	}
	settings := windows.DCB{}
	settings.DCBlength = uint32(unsafe.Sizeof(settings))
	if err := windows.GetCommState(c.handle, &settings); err != nil {
		return comError(err)
	}
	// Match the defaults of the existing Windows serial profile, including
	// binary data and active DTR/RTS. Keep the driver's DSR sensitivity and
	// transmit-after-XOFF flags as pySerial 3.5 does.
	const binaryMode, parityCheck, ctsOutput, xonOutput, xonInput = 1, 1 << 1, 1 << 2, 1 << 8, 1 << 9
	const dsrOutput, dtrMask, errorChar, discardNull, rtsMask, abortOnError = 1 << 3, 3 << 4, 1 << 10, 1 << 11, 3 << 12, 1 << 14
	settings.Flags &= ^uint32(binaryMode | parityCheck | ctsOutput | dsrOutput | dtrMask | xonOutput | xonInput |
		errorChar | discardNull | rtsMask | abortOnError)
	settings.Flags |= binaryMode
	settings.BaudRate, settings.ByteSize = uint32(req.Baud), uint8(req.DataBits)
	settings.Parity, settings.StopBits = windows.NOPARITY, windows.ONESTOPBIT
	if req.Parity != "N" {
		settings.Flags |= parityCheck
		settings.Parity = windows.EVENPARITY
		if req.Parity == "O" {
			settings.Parity = windows.ODDPARITY
		}
	}
	if req.StopBits == 2 {
		settings.StopBits = windows.TWOSTOPBITS
	}
	// ESPHome USB UARTs can interpret modem-line changes as a reset.
	if !req.PassiveModem {
		settings.Flags |= windows.DTR_CONTROL_ENABLE
		if req.Flow == "rtscts" {
			settings.Flags |= windows.RTS_CONTROL_HANDSHAKE | ctsOutput
		} else {
			settings.Flags |= windows.RTS_CONTROL_ENABLE
		}
	}
	if req.Flow == "xonxoff" {
		settings.Flags |= xonOutput | xonInput
	}
	settings.XonChar, settings.XoffChar = 0x11, 0x13
	if err := windows.SetCommState(c.handle, &settings); err != nil {
		return comError(err)
	}
	return comError(windows.SetCommTimeouts(c.handle, &windows.CommTimeouts{
		ReadTotalTimeoutConstant: 250, WriteTotalTimeoutConstant: 5000,
	}))
}

func (c *comHandle) Read(buffer []byte) (int, error) { return c.transfer(buffer, false, nil) }

func (c *comHandle) Write(buffer []byte) (int, error) {
	c.writer <- struct{}{}
	defer func() { <-c.writer }()
	return c.transfer(buffer, true, nil)
}

func (c *comHandle) WriteGuarded(ctx context.Context, buffer []byte, authorize func(context.Context, int) error) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if authorize == nil {
		return 0, ErrWriteGuardsRequired
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case c.writer <- struct{}{}:
	}
	defer func() { <-c.writer }()
	return writeCOMGuarded(ctx, buffer, authorize, func(remaining []byte) (int, error) {
		return c.transfer(remaining, true, ctx)
	})
}

// A guarded write can request cancellation of its own OVERLAPPED. The
// unguarded read and write paths retain their configured COM timeouts.
func (c *comHandle) transfer(buffer []byte, write bool, guarded context.Context) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
	}
	if guarded != nil && uint64(len(buffer)) > 1<<32-1 {
		return 0, errors.New("Windows COM 写入长度超出系统接口范围")
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return 0, net.ErrClosed
	}
	if !write {
		var status windows.ComStat
		var flags uint32
		if err := windows.ClearCommError(c.handle, &flags, &status); err != nil {
			c.mu.Unlock()
			return 0, err
		}
		buffer = buffer[:min(uint32(len(buffer)), max(status.CBInQue, 1))]
	}
	event := c.readEvent
	if write {
		event = c.writeEvent
	}
	if err := windows.ResetEvent(event); err != nil {
		c.mu.Unlock()
		return 0, err
	}
	c.pending.Add(1)
	defer c.pending.Done()
	operation := windows.Overlapped{HEvent: event}
	var count uint32
	var pin runtime.Pinner
	pin.Pin(&operation)
	pin.Pin(&buffer[0])
	pin.Pin(&count)
	defer pin.Unpin()
	var err error
	if write {
		if guarded != nil && guarded.Err() != nil {
			c.mu.Unlock()
			return 0, guarded.Err()
		}
		err = windows.WriteFile(c.handle, buffer, &count, &operation)
	} else {
		err = windows.ReadFile(c.handle, buffer, &count, &operation)
	}
	// Close cannot cancel until this specific operation has been submitted.
	c.mu.Unlock()
	wait := func() error { return windows.GetOverlappedResult(c.handle, &operation, &count, true) }
	switch {
	case guarded != nil && errors.Is(err, windows.ERROR_IO_PENDING):
		err = finishGuardedCOMWrite(guarded, wait, func() { _ = windows.CancelIoEx(c.handle, &operation) })
	case err == nil || errors.Is(err, windows.ERROR_IO_PENDING):
		err = wait()
	}
	// The driver and cancellation callback have both finished using the
	// overlapped request before Close can dispose of its event and handle.
	runtime.KeepAlive(buffer)
	if guarded != nil && err != nil {
		return 0, errors.Join(ErrCOMWriteOutcomeUnknown, err, guarded.Err())
	}
	if count > uint32(len(buffer)) {
		err = fmt.Errorf("Windows COM 返回无效长度 %d", count)
		if guarded != nil {
			err = errors.Join(ErrCOMWriteOutcomeUnknown, err)
		}
		return 0, err
	}
	return int(count), err
}

func (c *comHandle) Close() error {
	c.mu.Lock()
	c.closed = true
	_ = windows.CancelIoEx(c.handle, nil)
	c.mu.Unlock()
	// CancelIoEx requests cancellation but does not wait for completion.
	c.pending.Wait()
	if c.original != nil {
		_ = windows.SetCommTimeouts(c.handle, c.original)
	}
	_ = windows.CloseHandle(c.readEvent)
	_ = windows.CloseHandle(c.writeEvent)
	return windows.CloseHandle(c.handle)
}
