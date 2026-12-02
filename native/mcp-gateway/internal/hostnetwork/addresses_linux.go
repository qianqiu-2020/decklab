// Package hostnetwork finds addresses the station can advertise to other clients.
package hostnetwork

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// Netlink attributes include their four-byte header, then padding to a four-byte
// boundary. IFLA_LINKINFO contains attributes in this same format.
func attributes(data []byte) (map[uint16][]byte, error) {
	values := make(map[uint16][]byte)
	for len(data) > 0 {
		if len(data) < unix.SizeofRtAttr {
			return nil, syscall.EINVAL
		}
		size := int(binary.NativeEndian.Uint16(data))
		padded := (size + 3) &^ 3
		if size < unix.SizeofRtAttr || padded > len(data) {
			return nil, syscall.EINVAL
		}
		kind := binary.NativeEndian.Uint16(data[2:]) & 0x3fff // Mask nested/network-order flags.
		values[kind] = data[unix.SizeofRtAttr:size]
		data = data[padded:]
	}
	return values, nil
}

func linkEligible(data []byte) (uint32, bool, error) {
	if len(data) < unix.SizeofIfInfomsg {
		return 0, false, syscall.EINVAL
	}
	index := binary.NativeEndian.Uint32(data[4:])
	flags := binary.NativeEndian.Uint32(data[8:])
	if flags&unix.IFF_UP == 0 {
		return index, false, nil
	}
	attrs, err := attributes(data[unix.SizeofIfInfomsg:])
	if err != nil {
		return 0, false, err
	}
	name := string(bytes.TrimRight(attrs[unix.IFLA_IFNAME], "\x00"))
	if name == "tailscale0" {
		return index, true, nil
	}
	if name == "" || flags&unix.IFF_LOOPBACK != 0 || strings.HasPrefix(name, "docker") || strings.HasPrefix(name, "br-") {
		return index, false, nil
	}
	details, err := attributes(attrs[unix.IFLA_LINKINFO])
	kind := string(bytes.TrimRight(details[unix.IFLA_INFO_KIND], "\x00"))
	return index, kind != "tun" && kind != "veth", err
}

func localAddress(data []byte, links map[uint32]bool) (netip.Addr, error) {
	if len(data) < unix.SizeofIfAddrmsg {
		return netip.Addr{}, syscall.EINVAL
	}
	if !links[binary.NativeEndian.Uint32(data[4:])] || data[3] != unix.RT_SCOPE_UNIVERSE {
		return netip.Addr{}, nil
	}
	attrs, err := attributes(data[unix.SizeofIfAddrmsg:])
	if err != nil {
		return netip.Addr{}, err
	}
	// For point-to-point links IFA_ADDRESS is the peer. iproute2 uses
	// IFA_LOCAL when present, and IFA_ADDRESS for regular IPv6 links.
	value := attrs[unix.IFA_LOCAL]
	if value == nil {
		value = attrs[unix.IFA_ADDRESS]
	}
	address, _ := netip.AddrFromSlice(value)
	if (address.Is4() && data[0] == unix.AF_INET) || (address.Is6() && data[0] == unix.AF_INET6) {
		return address, nil
	}
	return netip.Addr{}, nil
}

func messages(request int, response uint16) ([]syscall.NetlinkMessage, error) {
	raw, err := syscall.NetlinkRIB(request, unix.AF_UNSPEC)
	if err != nil {
		return nil, err
	}
	rows, err := syscall.ParseNetlinkMessage(raw)
	if err != nil {
		return nil, err
	}
	result := rows[:0]
	for _, row := range rows {
		if row.Header.Flags&unix.NLM_F_DUMP_INTR != 0 {
			return nil, syscall.EINTR
		}
		if row.Header.Type == response {
			result = append(result, row)
		}
	}
	return result, nil
}

// Addresses reads the link table and unicast address table of this process's
// network namespace. These route netlink dumps need no elevated privileges.
func Addresses() ([]string, error) {
	links, err := messages(unix.RTM_GETLINK, unix.RTM_NEWLINK)
	if err != nil {
		return nil, err
	}
	eligible := make(map[uint32]bool)
	for _, msg := range links {
		index, include, err := linkEligible(msg.Data)
		if err != nil {
			return nil, err
		}
		eligible[index] = include
	}
	addrs, err := messages(unix.RTM_GETADDR, unix.RTM_NEWADDR)
	if err != nil {
		return nil, err
	}
	found := []string{}
	for _, msg := range addrs {
		address, err := localAddress(msg.Data, eligible)
		if err != nil {
			return nil, err
		}
		if address.IsValid() {
			found = append(found, address.String())
		}
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}
