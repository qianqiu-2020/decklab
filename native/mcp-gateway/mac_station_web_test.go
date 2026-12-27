//go:build decklab_registry_slice && (linux || darwin)

package main

import "testing"

func TestMacWebOrigins(t *testing.T) {
	for _, tc := range []struct {
		bind, host string
		local      bool
	}{
		{"0.0.0.0", "127.0.0.1", true},
		{"::", "[::1]", true},
		{"127.0.0.1", "127.0.0.1", true},
		{"::1", "[::1]", true},
		{"192.0.2.1", "192.0.2.1", false},
	} {
		addr, worker := macWebOrigins(tc.bind, 8898)
		want := "http://" + tc.host + ":8898"
		if addr != want+"/" || tc.local && worker != want || !tc.local && worker != "" {
			t.Fatal("incorrect browser or worker origin", tc.bind, addr, worker)
		}
	}
}
