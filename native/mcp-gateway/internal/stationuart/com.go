package stationuart

import (
	"context"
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

// GuardedCOMPort writes through the same open handle that supplies capture.
// The caller binds authorization to its current attachment, client and lease.
// Each authorization check receives the known accepted prefix before the
// next WriteFile call. An uncertain completion stops without resending it.
type GuardedCOMPort interface {
	COMPort
	WriteGuarded(context.Context, []byte, func(context.Context, int) error) (int, error)
}

var (
	ErrCOMUnsupported         = errors.New("本机串口组件不支持此 Windows COM 接口")
	ErrCOMWriteOutcomeUnknown = errors.New("Windows COM 写入结果未确认")
)

var comName = regexp.MustCompile(`(?i)^COM[1-9][0-9]{0,7}$`)
