package hostnetwork

import (
	"net"
	"slices"
	"testing"
)

func TestLANUnicast(t *testing.T) {
	var rows []net.Addr
	for _, value := range []string{"2001:db8::1", "127.0.0.1", "0.0.0.0", "::", "::1", "ff02::1", "fe80::10", "192.0.2.8", "::ffff:192.0.2.8"} {
		rows = append(rows, &net.IPNet{IP: net.ParseIP(value)})
	}
	if got := unicast(rows); !slices.Equal(got, []string{"192.0.2.8", "2001:db8::1"}) {
		t.Fatalf("LAN addresses = %v", got)
	}
	if got := unicast(nil); got == nil || len(got) > 0 {
		t.Fatalf("empty address list = %#v", got)
	}
}
