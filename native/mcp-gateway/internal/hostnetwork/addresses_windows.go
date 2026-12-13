package hostnetwork

import (
	"maps"
	"slices"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Keep numeric IPv6 scope IDs. The Web listener checks the selected adapter
// against this list, including loopback and link-local addresses.
func Addresses() ([]string, error) {
	n := uint32(15 * 1024)
	for range 3 {
		if n == 0 || n > 64<<20 {
			break
		}
		buf := make([]byte, n)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0]))
		switch e := windows.GetAdaptersAddresses(windows.AF_UNSPEC, 0xe, 0, first, &n); e {
		case windows.ERROR_BUFFER_OVERFLOW:
			continue
		case windows.ERROR_NO_DATA:
			return []string{}, nil
		case nil:
		default:
			return nil, e
		}
		found := map[string]bool{}
		for a := first; a != nil; a = a.Next {
			if uintptr(a.Length) < unsafe.Offsetof(a.OperStatus)+4 || a.OperStatus != windows.IfOperStatusUp {
				continue
			}
			for u := a.FirstUnicastAddress; u != nil; u = u.Next {
				if u.Address.Sockaddr == nil || u.Address.SockaddrLength < 2 {
					continue
				}
				ip := u.Address.IP()
				if ip == nil {
					continue
				}
				addr := ip.String()
				if len(ip) == 16 {
					raw := (*windows.RawSockaddrInet6)(unsafe.Pointer(u.Address.Sockaddr))
					if raw.Scope_id != 0 {
						addr += "%" + strconv.FormatUint(uint64(raw.Scope_id), 10)
					}
				}
				found[addr] = true
			}
		}
		return slices.Sorted(maps.Keys(found)), nil
	}
	return nil, windows.ERROR_BUFFER_OVERFLOW
}
