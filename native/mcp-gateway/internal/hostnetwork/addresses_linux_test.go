package hostnetwork

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/sys/unix"
)

func attr(kind uint16, payload []byte) []byte {
	size := unix.SizeofRtAttr + len(payload)
	b := make([]byte, (size+3)&^3)
	binary.NativeEndian.PutUint16(b, uint16(size))
	binary.NativeEndian.PutUint16(b[2:], kind)
	copy(b[4:], payload)
	return b
}

func TestLinkEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		flags      uint32
		want       bool
	}{
		{"enp4s0", "", unix.IFF_UP, true},
		{"lan0", "bridge", unix.IFF_UP, true},
		{"lo", "", unix.IFF_UP | unix.IFF_LOOPBACK, false},
		{"down0", "", 0, false},
		{"docker0", "bridge", unix.IFF_UP, false},
		{"br-example", "bridge", unix.IFF_UP, false},
		{"containerlink", "veth", unix.IFF_UP, false},
		{"vpn1", "tun", unix.IFF_UP, false},
		{"tailscale0", "tun", unix.IFF_UP, true},
		{"tailscale0", "tun", 0, false},
	} {
		msg := make([]byte, unix.SizeofIfInfomsg)
		binary.NativeEndian.PutUint32(msg[4:], 42)
		binary.NativeEndian.PutUint32(msg[8:], tc.flags)
		msg = append(msg, attr(unix.IFLA_IFNAME, []byte(tc.name+"\x00"))...)
		msg = append(msg, attr(unix.IFLA_LINKINFO|unix.NLA_F_NESTED, attr(unix.IFLA_INFO_KIND, []byte(tc.kind+"\x00")))...)
		index, eligible, err := linkEligible(msg)
		if err != nil || index != 42 || eligible != tc.want {
			t.Errorf("interface %s/%s flags=%d: got %d %v %v", tc.name, tc.kind, tc.flags, index, eligible, err)
		}
	}
}

func TestLocalAddress(t *testing.T) {
	active := map[uint32]bool{17: true}
	for _, tc := range []struct {
		family, scope     byte
		index             uint32
		local, addr, want string
	}{
		{unix.AF_INET, unix.RT_SCOPE_UNIVERSE, 17, "192.0.2.1", "192.0.2.2", "192.0.2.1"},
		{unix.AF_INET6, unix.RT_SCOPE_UNIVERSE, 17, "", "2001:db8::1", "2001:db8::1"},
		{unix.AF_INET6, unix.RT_SCOPE_LINK, 17, "", "fe80::1", ""},
		{unix.AF_INET, unix.RT_SCOPE_HOST, 17, "192.0.2.3", "", ""},
		{unix.AF_INET, unix.RT_SCOPE_UNIVERSE, 19, "192.0.2.1", "", ""},
		{unix.AF_INET, unix.RT_SCOPE_UNIVERSE, 17, "", "", ""},
		{unix.AF_INET6, unix.RT_SCOPE_UNIVERSE, 17, "", "192.0.2.1", ""},
	} {
		msg := make([]byte, unix.SizeofIfAddrmsg)
		msg[0], msg[3] = tc.family, tc.scope
		binary.NativeEndian.PutUint32(msg[4:], tc.index)
		for kind, value := range map[uint16]string{unix.IFA_LOCAL: tc.local, unix.IFA_ADDRESS: tc.addr} {
			if value != "" {
				msg = append(msg, attr(kind, netip.MustParseAddr(value).AsSlice())...)
			}
		}
		got, err := localAddress(msg, active)
		var want netip.Addr
		if tc.want != "" {
			want = netip.MustParseAddr(tc.want)
		}
		if got != want || err != nil {
			t.Errorf("%+v: got %v %v", tc, got, err)
		}
	}
}

func TestTruncatedNetlinkFails(t *testing.T) {
	if _, _, err := linkEligible([]byte{0, 0}); err == nil {
		t.Fatal("truncated link accepted")
	}
	if _, err := localAddress([]byte{0, 0}, nil); err == nil {
		t.Fatal("truncated address accepted")
	}
	for _, raw := range [][]byte{{0}, {3, 0, 0, 0}, {8, 0, 12, 0, 0}} {
		if _, err := attributes(raw); err == nil {
			t.Fatal("truncated attribute accepted")
		}
	}
}
