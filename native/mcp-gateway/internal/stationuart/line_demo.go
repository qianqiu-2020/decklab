//go:build decklab_registry_slice

package stationuart

// DemoLine has no hardware descriptor. It uses the same writer guards as a
// physical port, and never falls through to a platform serial opener.
func DemoLine(port GuardedCOMPort) *Line {
	if port == nil {
		panic("missing simulated serial port")
	}
	return &Line{com: port}
}
