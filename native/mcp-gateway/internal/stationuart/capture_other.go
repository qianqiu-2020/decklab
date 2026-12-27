//go:build !linux && !darwin

package stationuart

import "errors"

type Capture struct{}

var unsupportedCapture = errors.New("此系统没有 Linux 串口采集组件")

func OpenCapture(CaptureRequest) (*Capture, error) {
	return nil, unsupportedCapture
}

func (c *Capture) Read([]byte, <-chan struct{}) (int, bool, error) {
	return 0, false, unsupportedCapture
}

func (c *Capture) Close() {}
