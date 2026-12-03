//go:build !windows

package stationuart

const COMAvailable = false

func OpenCOM(string) (COMPort, error) { return nil, ErrCOMUnsupported }
