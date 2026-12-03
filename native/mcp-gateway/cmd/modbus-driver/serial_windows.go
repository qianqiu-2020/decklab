package main

import (
	"regexp"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var portName = regexp.MustCompile(`(?i)^COM[1-9][0-9]*$`)

func validPort(port string) bool {
	return portName.MatchString(port)
}

func exchangeFrame(port string, baud int, frame [8]byte) error {
	// A zero share mode reserves the port for this one exchange.
	name, err := windows.UTF16PtrFromString(`\\.\` + strings.ToUpper(port))
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
		windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	dcb := windows.DCB{}
	dcb.DCBlength = uint32(unsafe.Sizeof(dcb))
	if err := windows.GetCommState(handle, &dcb); err != nil {
		return err
	}
	const binaryMode = 1
	dcb.BaudRate = uint32(baud)
	dcb.Flags = binaryMode | windows.DTR_CONTROL_ENABLE | windows.RTS_CONTROL_ENABLE
	dcb.ByteSize, dcb.Parity, dcb.StopBits = 8, windows.NOPARITY, windows.ONESTOPBIT
	if err := windows.SetCommState(handle, &dcb); err != nil {
		return err
	}
	millis := uint32(serialTimeout / time.Millisecond)
	timeouts := windows.CommTimeouts{ReadTotalTimeoutConstant: millis, WriteTotalTimeoutConstant: millis}
	if err := windows.SetCommTimeouts(handle, &timeouts); err != nil {
		return err
	}
	if err := windows.PurgeComm(handle, windows.PURGE_RXCLEAR); err != nil {
		return err
	}
	time.Sleep(relayGap(baud))

	var completed uint32
	if err := windows.WriteFile(handle, frame[:], &completed, nil); err != nil {
		return err
	}
	if completed != uint32(len(frame)) {
		return errAcknowledgement
	}
	var echo [8]byte
	if err := windows.ReadFile(handle, echo[:], &completed, nil); err != nil {
		return err
	}
	if completed != uint32(len(echo)) {
		return errAcknowledgement
	}
	return checkEcho(frame, echo)
}
