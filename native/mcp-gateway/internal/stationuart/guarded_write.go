package stationuart

import (
	"context"
	"errors"
)

// WriteGuards bind a write to the collector's already selected attachment.
// BeforeOpen checks admission. BeforeWrite checks current authorization after
// the write descriptor is verified, including before retrying a short write.
// The second argument is the byte count already accepted by the OS.
type WriteGuards struct {
	BeforeOpen  func(context.Context) error
	BeforeWrite func(context.Context, int) error
	// Bytewise lets an interactive sender wait for the previous echo
	// and revalidate the original grant before every byte. Keep the
	// verified descriptor open for this one write.
	Bytewise bool
}

var (
	ErrGuardedWriteUnsupported = errors.New("本机串口组件不支持此受控写入接口")
	ErrWriteGuardsRequired     = errors.New("串口写入需要授权检查")
)
