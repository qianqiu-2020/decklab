package stationuart

import "golang.org/x/sys/windows"

func (c *comHandle) cancelPending() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		_ = windows.CancelIoEx(c.handle, nil)
	}
}
