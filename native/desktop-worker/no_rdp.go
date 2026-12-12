//go:build !cgo

package main

// A VNC-only build is useful for transport tests. The package builder must
// include the FreeRDP bridge.
func openRDP(config, *frames) (transport, error) { return nil, errRuntime }
