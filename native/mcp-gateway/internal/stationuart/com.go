package stationuart

import (
	"errors"
	"regexp"
)

// COMPort owns a single exclusive Windows handle until Close has returned.
// Read and Write may overlap. Close prevents new I/O and waits for cancellation.
type COMPort interface {
	Configure(CaptureRequest) error
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Close() error
}

var ErrCOMUnsupported = errors.New("本机串口组件不支持此 Windows COM 接口")

var comName = regexp.MustCompile(`(?i)^COM[1-9][0-9]{0,7}$`)
