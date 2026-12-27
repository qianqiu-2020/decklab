package hostnetwork

import (
	"net"
	"slices"
)

// UnicastAddresses supplies the same LAN candidates for the CLI, the
// workstation access page, and local certificate names on macOS.
func UnicastAddresses() ([]string, error) {
	local, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	return unicast(local), nil
}

func unicast(local []net.Addr) []string {
	addresses := []string{}
	for _, raw := range local {
		if a, ok := raw.(*net.IPNet); ok && a.IP.IsGlobalUnicast() {
			addresses = append(addresses, a.IP.String())
		}
	}
	slices.Sort(addresses)
	return slices.Compact(addresses)
}
