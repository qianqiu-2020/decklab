package stationuart

import (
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
	mu, writer                    sync.Mutex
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
		return nil, comError(err)
	}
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
	return &comHandle{handle: handle, readEvent: read, writeEvent: write}, nil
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
	settings.Flags |= binaryMode | windows.DTR_CONTROL_ENABLE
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
	if req.Flow == "rtscts" {
		settings.Flags |= windows.RTS_CONTROL_HANDSHAKE | ctsOutput
	} else {
		settings.Flags |= windows.RTS_CONTROL_ENABLE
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

func (c *comHandle) Read(buffer []byte) (int, error) { return c.transfer(buffer, false) }

func (c *comHandle) Write(buffer []byte) (int, error) {
	c.writer.Lock()
	defer c.writer.Unlock()
	return c.transfer(buffer, true)
}

func (c *comHandle) transfer(buffer []byte, write bool) (int, error) {
	if len(buffer) == 0 {
		return 0, nil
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
		err = windows.WriteFile(c.handle, buffer, &count, &operation)
	} else {
		err = windows.ReadFile(c.handle, buffer, &count, &operation)
	}
	// Close cannot cancel until this specific operation has been submitted.
	c.mu.Unlock()
	if err == nil || errors.Is(err, windows.ERROR_IO_PENDING) {
		err = windows.GetOverlappedResult(c.handle, &operation, &count, true)
	}
	// On Windows the driver may still reference this slice while the I/O waits.
	runtime.KeepAlive(buffer)
	if count > uint32(len(buffer)) {
		return 0, fmt.Errorf("Windows COM 返回无效长度 %d", count)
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
