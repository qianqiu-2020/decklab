"""Enumerate unicast addresses of active Windows adapters using IP Helper."""
import ctypes as c
import ipaddress


class _Unicast(c.Structure):
    pass


class _Adapter(c.Structure):
    pass


# Prefixes of IP_ADAPTER_UNICAST_ADDRESS_LH and IP_ADAPTER_ADDRESSES_LH.
# The pointers point into the caller-owned GetAdaptersAddresses buffer.
_Unicast._fields_ = [
    ('length', c.c_uint32), ('flags', c.c_uint32), ('next', c.POINTER(_Unicast)),
    ('sockaddr', c.c_void_p), ('sockaddr_length', c.c_int),
]
_Adapter._fields_ = [
    ('length', c.c_uint32), ('index', c.c_uint32), ('next', c.POINTER(_Adapter)),
    ('name', c.c_void_p), ('unicast', c.POINTER(_Unicast)), ('anycast', c.c_void_p),
    ('multicast', c.c_void_p), ('dns_server', c.c_void_p), ('dns_suffix', c.c_void_p),
    ('description', c.c_void_p), ('friendly_name', c.c_void_p),
    ('physical_address', c.c_ubyte * 8), ('physical_address_length', c.c_uint32),
    ('flags', c.c_uint32), ('mtu', c.c_uint32), ('type', c.c_uint32), ('status', c.c_uint32),
]


def _unicast_addresses(adapter):
    found = set()
    while adapter:
        entry = adapter.contents
        adapter = entry.next
        if entry.length < _Adapter.status.offset + 4 or entry.status != 1:  # IfOperStatusUp
            continue
        row = entry.unicast
        while row:
            item = row.contents
            row = item.next
            if not item.sockaddr or item.sockaddr_length < 2:
                continue
            family = c.c_uint16.from_address(item.sockaddr).value
            if family == 2 and item.sockaddr_length >= 16:  # Windows AF_INET
                found.add(str(ipaddress.IPv4Address(c.string_at(item.sockaddr + 4, 4))))
            if family == 23 and item.sockaddr_length >= 28:  # Windows AF_INET6
                address = str(ipaddress.IPv6Address(c.string_at(item.sockaddr + 8, 16)))
                scope = c.c_uint32.from_address(item.sockaddr + 24).value
                found.add(f'{address}%{scope}' if scope else address)
    return found


def interface_addresses():
    api = c.WinDLL('iphlpapi').GetAdaptersAddresses
    api.argtypes = (c.c_uint32, c.c_uint32, c.c_void_p, c.POINTER(_Adapter), c.POINTER(c.c_uint32))
    api.restype = c.c_uint32
    size = c.c_uint32(15 * 1024)  # Microsoft's recommended initial allocation.
    for _ in range(3):
        buffer = c.create_string_buffer(size.value)
        first = c.cast(buffer, c.POINTER(_Adapter))
        # AF_UNSPEC returns IPv4 and IPv6. Skip anycast, multicast, and DNS servers.
        status = api(0, 0x0002 | 0x0004 | 0x0008, None, first, c.byref(size))
        if status == 0:
            return _unicast_addresses(first)
        if status == 232:  # ERROR_NO_DATA
            return set()
        if status != 111:  # ERROR_BUFFER_OVERFLOW, e.g. adapter appeared during enumeration.
            break
    raise OSError(status, 'GetAdaptersAddresses failed')
