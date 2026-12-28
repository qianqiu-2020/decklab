//go:build decklab_registry_slice

package stationfleet

import (
	"errors"
	"net/netip"
	"testing"
)

func TestEnrollmentSource(t *testing.T) {
	// The virtual endpoint belongs to the benchmarking range. The two
	// private addresses are synthetic interface fixtures, not configuration.
	tunnel := netip.MustParseAddr("198.18.0.1")
	a := netip.AddrFrom4([4]byte{192, 168, 1, 7})
	b := a.Next()
	for _, tc := range []struct {
		name         string
		source, want netip.Addr
		addrs        []string
		err          error
	}{
		{"direct", a, a, []string{b.String()}, nil},
		{"loopback", netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("127.0.0.1"), []string{a.String()}, nil},
		{"ipv6", netip.MustParseAddr("fe80::1%test"), netip.MustParseAddr("fe80::1"), []string{a.String()}, nil},
		{"public", netip.MustParseAddr("192.0.2.7"), netip.MustParseAddr("192.0.2.7"), []string{a.String()}, nil},
		{"tunnel", tunnel, a, []string{"127.0.0.1", "fc00::7", "::1", "fe80::7", tunnel.String(), a.String(), a.String()}, nil},
		{"mapped", netip.MustParseAddr("::ffff:198.19.0.1"), a, []string{"::ffff:" + a.String()}, nil},
		{"multiple", tunnel, tunnel, []string{b.String(), a.String()}, nil},
		{"empty", tunnel, tunnel, []string{tunnel.String(), "bad", "169.254.1.1", "192.0.2.7"}, nil},
		{"failed-enumeration", tunnel, tunnel, []string{a.String()}, errors.New("partial list")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := enrollmentSource(tc.source, func() ([]string, error) {
				if !benchmarkNetwork.Contains(tc.source.Unmap()) {
					t.Fatal("unexpected inventory on a normal route")
				}
				return tc.addrs, tc.err
			})
			if got != tc.want {
				t.Fatalf("candidate = %v, want %v", got, tc.want)
			}
		})
	}
}
