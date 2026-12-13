package stationuart

// CancelPending leaves final close to the owning reader. It is a no-op on
// ports that do not implement cancellation of pending COM operations.
func (l *Line) CancelPending() {
	if l == nil {
		return
	}
	if c, ok := l.com.(interface{ cancelPending() }); ok {
		c.cancelPending()
	}
}
