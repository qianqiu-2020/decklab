"""Read the Windows USB hub tree without opening or changing board interfaces."""
from collections import Counter
from contextlib import contextmanager
import ctypes as c
from ctypes import wintypes as w
import hashlib
import re
import struct
import uuid

from . import uart_native


P = c.c_void_p
DWORD = w.DWORD
HANDLE = w.HANDLE
INVALID_HANDLE = P(-1).value
GUID_HUB = 'f18a0e88-c30c-11d0-8815-00a0c906bed8'
LAST_ARRIVAL = '83da6326-97a6-4088-9453-a1923f573b29'
COM_NAME = re.compile(r'\((COM[0-9]+)\)$', re.I)
CM_DRP_CAPABILITIES = 0x10
CM_DEVCAP_UNIQUEID = 0x10


class Interface(c.Structure):
    _fields_ = [('size', DWORD), ('guid', c.c_ubyte * 16), ('flags', DWORD), ('reserved', P)]


class DevInfo(c.Structure):
    _fields_ = [('size', DWORD), ('guid', c.c_ubyte * 16), ('devinst', DWORD), ('reserved', P)]


class PropertyKey(c.Structure):
    _fields_ = [('guid', c.c_ubyte * 16), ('pid', DWORD)]


def bind(dll, name, result, *args):
    function = getattr(dll, name)
    function.restype, function.argtypes = result, args
    return function


def hub_key(path):
    return re.sub(r'^(?:\\\\\?\\|\\\?\?\\)', '', path).casefold()


def device_interface_id(path):
    return hub_key(path).split('#{', 1)[0].replace('#', '\\').upper()


def decode_name(data, offset):
    return data[offset:].decode('utf-16-le', 'replace').partition('\0')[0]


class WindowsUsb:
    def __init__(self):
        kernel = c.WinDLL('kernel32', use_last_error=True)
        setup = c.WinDLL('setupapi', use_last_error=True)
        cfg = c.WinDLL('cfgmgr32', use_last_error=True)
        self.create = bind(kernel, 'CreateFileW', HANDLE, w.LPCWSTR, DWORD, DWORD, P, DWORD, DWORD, HANDLE)
        self.close = bind(kernel, 'CloseHandle', w.BOOL, HANDLE)
        self.control = bind(kernel, 'DeviceIoControl', w.BOOL, HANDLE, DWORD, P, DWORD, P, DWORD, P, P)
        self.setup_list = bind(setup, 'SetupDiGetClassDevsW', HANDLE, P, w.LPCWSTR, HANDLE, DWORD)
        self.setup_free = bind(setup, 'SetupDiDestroyDeviceInfoList', w.BOOL, HANDLE)
        self.setup_next = bind(setup, 'SetupDiEnumDeviceInterfaces', w.BOOL, HANDLE, P, P, DWORD, P)
        self.setup_details = bind(setup, 'SetupDiGetDeviceInterfaceDetailW', w.BOOL, HANDLE, P, P, DWORD, P, P)
        self.id_list_size = bind(cfg, 'CM_Get_Device_ID_List_SizeW', DWORD, P, w.LPCWSTR, DWORD)
        self.id_list = bind(cfg, 'CM_Get_Device_ID_ListW', DWORD, w.LPCWSTR, P, DWORD, DWORD)
        self.locate = bind(cfg, 'CM_Locate_DevNodeW', DWORD, P, w.LPCWSTR, DWORD)
        self.get_parent = bind(cfg, 'CM_Get_Parent', DWORD, P, DWORD, DWORD)
        self.get_id = bind(cfg, 'CM_Get_Device_IDW', DWORD, DWORD, P, DWORD, DWORD)
        self.get_registry_property = bind(cfg, 'CM_Get_DevNode_Registry_PropertyW', DWORD, DWORD, DWORD, P, P, P, DWORD)
        self.get_property = bind(cfg, 'CM_Get_DevNode_PropertyW', DWORD, DWORD, P, P, P, P, DWORD)

    def hubs(self):
        guid = (c.c_ubyte * 16).from_buffer_copy(uuid.UUID(GUID_HUB).bytes_le)
        handle = self.setup_list(guid, None, None, 0x12)  # PRESENT | DEVICEINTERFACE
        if handle == INVALID_HANDLE:
            raise c.WinError(c.get_last_error())
        try:
            for index in range(512):
                interface = Interface(size=c.sizeof(Interface))
                if not self.setup_next(handle, None, guid, index, c.byref(interface)):
                    break
                size = DWORD()
                self.setup_details(handle, c.byref(interface), None, 0, c.byref(size), None)
                if not 8 <= size.value <= 8192:
                    continue
                data = c.create_string_buffer(size.value)
                struct.pack_into('<I', data, 0, 8 if c.sizeof(P) == 8 else 6)
                info = DevInfo(size=c.sizeof(DevInfo))
                if self.setup_details(handle, c.byref(interface), data, size.value, None, c.byref(info)):
                    yield decode_name(data.raw, 4), info.devinst
        finally:
            self.setup_free(handle)

    def instance_id(self, devinst):
        data = c.create_unicode_buffer(512)
        return data.value.upper() if not self.get_id(devinst, data, len(data), 0) else ''

    def parent(self, devinst):
        value = DWORD()
        return value.value if not self.get_parent(c.byref(value), devinst, 0) else None

    def registry(self, devinst, prop):
        data = c.create_string_buffer(4096)
        size, kind = DWORD(len(data)), DWORD()
        if self.get_registry_property(devinst, prop, c.byref(kind), data, c.byref(size), 0):
            return ''
        if kind.value == 4 and size.value == 4:
            return struct.unpack_from('<I', data)[0]
        return decode_name(data.raw[:size.value], 0) if kind.value in (1, 2) else ''

    def arrival(self, devinst):
        key = PropertyKey((c.c_ubyte * 16).from_buffer_copy(uuid.UUID(LAST_ARRIVAL).bytes_le), 102)
        value, size, kind = c.c_uint64(), DWORD(8), DWORD()
        if not self.get_property(devinst, c.byref(key), c.byref(kind), c.byref(value), c.byref(size), 0):
            return value.value
        return 0

    def pnp_devices(self):
        size = DWORD()
        for _ in range(2):
            if self.id_list_size(c.byref(size), None, 0x100) or not 0 < size.value <= 1_000_000:
                break
            data = c.create_unicode_buffer(size.value)
            status = self.id_list(None, data, size.value, 0x100)
            if status == 0x1A:  # A device arrived between enumeration calls.
                continue
            if not status:
                for instance in data[:].split('\0'):
                    devinst = DWORD()
                    if instance and not self.locate(c.byref(devinst), instance, 0):
                        yield instance.upper(), devinst.value
            break

    @contextmanager
    def hub(self, path):
        # These read-only IOCTLs require no GENERIC_WRITE or administrator access.
        handle = self.create(path, 0, 3, None, 3, 0, None)
        try:
            yield handle
        finally:
            if handle != INVALID_HANDLE:
                self.close(handle)

    def query(self, handle, function, length, *fields):
        data, used = c.create_string_buffer(length), DWORD()
        struct.pack_into('<' + 'I' * len(fields), data, 0, *fields)
        ioctl = (0x22 << 16) | (function << 2)
        if self.control(handle, ioctl, data, length, data, length, c.byref(used), None):
            return data.raw[:used.value]
        return b''


def connection_speed(legacy, extended):
    flags = struct.unpack_from('<I', extended, 12)[0] if len(extended) >= 16 else 0
    if flags & 4:
        return 10000, '≥10 Gb/s'
    if flags & 1:
        return 5000, ''
    return {0: 1.5, 1: 12, 2: 480, 3: 5000}.get(legacy), ''


def connection_protocol(extended):
    if len(extended) < 16:
        return None
    supported = struct.unpack_from('<I', extended, 8)[0]
    return next((rate for mask, rate in ((4, 5000), (2, 480), (1, 12)) if supported & mask), None)


def _native_inventory(observed, port_protocols):
    nodes = {}
    try:
        buses = [{**row, 'speed_mbps': None, 'children': []} for row in observed['buses']]
        roots = {str(row['bus']): row for row in buses}
        for row in observed['devices']:
            node = {**row, 'bindings': [], 'children': []}
            serial = node.pop('serial')
            path = node['path']
            parent = nodes[path.rsplit('.', 1)[0]][0] if '.' in path else roots[path.split('-', 1)[0]]
            nodes[path] = (node, serial)
            parent['children'].append(node)
        serial_ports = {port: nodes[path][0] for port, path in observed['serial_ports'].items()}
        controllers = {int(bus): name for bus, name in observed['controllers'].items()}
        if port_protocols is not None:
            port_protocols.update(observed['port_protocols'])
    except (AttributeError, KeyError, TypeError, ValueError) as error:
        raise OSError('本机设备发现组件返回的 USB 拓扑无效') from error
    return buses, nodes, serial_ports, controllers


def read_inventory(api=None, *, port_protocols=None):
    if api is None:
        observed = uart_native.native_windows_usb(include_protocols=port_protocols is not None)
        if observed is not None:
            return _native_inventory(observed, port_protocols)
        api = WindowsUsb()
    hubs = sorted(api.hubs(), key=lambda row: hub_key(row[0]))
    by_hub = {hub_key(path): path for path, _ in hubs}
    roots = [(path, devinst) for path, devinst in hubs if api.instance_id(devinst).startswith('USB\\ROOT_HUB')]
    root_indexes = {hub_key(path): index for index, (path, _) in enumerate(roots, 1)}
    usb_drivers, com_ports = {}, {}
    for instance, devinst in api.pnp_devices():
        if instance.startswith('USB\\VID_') and (driver := api.registry(devinst, 10)):
            usb_drivers[driver.casefold()] = (instance, devinst)
        if api.registry(devinst, 8) == 'Ports':
            if match := COM_NAME.search(str(api.registry(devinst, 13))):
                com_ports.setdefault(match[1].upper(), []).append(devinst)

    controllers, nodes, node_by_devinst, ports, visited = {}, {}, {}, {}, set()

    def scan_hub(hub_path, prefix, depth, children):
        hub_id = hub_key(hub_path)
        if depth > 7 or hub_id in visited or len(nodes) >= 4096:
            return 0
        visited.add(hub_id)
        with api.hub(hub_path) as handle:
            if handle == INVALID_HANDLE:
                return 0
            info = api.query(handle, 258, 76, 0)
            count = info[6] if len(info) >= 7 else 0
            for port in range(1, count + 1):
                path = f'{prefix}{port}'
                edge = api.query(handle, 278, 4096, port)
                if len(edge) >= 18:
                    other_port = struct.unpack_from('<H', edge, 14)[0]
                    other_hub = hub_key(decode_name(edge, 16))
                    ports[path] = (hub_id, port, other_hub, other_port)
                conn = api.query(handle, 274, 512, port)
                attached = len(conn) >= 35 and struct.unpack_from('<I', conn, 31)[0] == 1
                extended = api.query(handle, 279, 16, port, 16, 4, 0) if attached or port_protocols is not None else b''
                if port_protocols is not None and (protocol := connection_protocol(extended)):
                    port_protocols[path] = protocol
                if not attached:
                    continue
                vendor, product, rev = struct.unpack_from('<HHH', conn, 12)
                address = struct.unpack_from('<H', conn, 25)[0]
                speed, label = connection_speed(conn[23], extended)
                driver = decode_name(api.query(handle, 264, 4096, port), 8)
                instance, devinst = usb_drivers.get(driver.casefold(), ('', None))
                desc, service, net, arrival, serial = '', '', [], 0, ''
                if devinst is not None:
                    desc = api.registry(devinst, 13) or api.registry(devinst, 1)
                    service = api.registry(devinst, 5)
                    if api.registry(devinst, 8) == 'Net' and desc:
                        net.append(desc)
                    arrival = api.arrival(devinst)
                    capabilities = api.registry(devinst, CM_DRP_CAPABILITIES)
                    if conn[20] and isinstance(capabilities, int) and capabilities & CM_DEVCAP_UNIQUEID:
                        serial = instance.rsplit('\\', 1)[-1]
                identity = hashlib.sha256(f'{hub_id}|{path}|{address}|{instance}|{arrival}'.encode()).hexdigest()[:24]
                node = {'path': path, 'device_number': address, 'instance': identity, 'usb_id': f'{vendor:04x}:{product:04x}',
                        'product': desc or ('USB Hub' if conn[24] else ''), 'speed_mbps': speed, 'speed_label': label,
                        'revision': f'{rev:04x}', 'connector': '', 'hub_ports': 0, 'network': net,
                        'billboard': conn[8] == 0x11, 'drivers': [service] if service else [],
                        'bindings': [], 'children': []}
                children.append(node)
                nodes[path] = (node, serial)
                if devinst is not None:
                    node_by_devinst[devinst] = node
                if conn[24]:
                    external = decode_name(api.query(handle, 261, 4096, port), 8)
                    if external:
                        child_hub = by_hub.get(hub_key(external), '\\\\.\\' + hub_key(external))
                        node['hub_ports'] = scan_hub(child_hub, path + '.', depth + 1, node['children'])
        return count

    buses = []
    for index, (path, devinst) in enumerate(roots, 1):
        parent = api.parent(devinst)
        controller = api.instance_id(parent) if parent is not None else ''
        controllers[index] = controller
        name = (api.registry(parent, 13) or api.registry(parent, 1)) if parent is not None else ''
        bus = {'bus': index, 'driver': name, 'speed_mbps': None, 'children': []}
        bus['hub_ports'] = scan_hub(path, f'{index}-', 0, bus['children'])
        if bus['hub_ports']:
            buses.append(bus)
        for node in bus['children']:
            if pair := ports.get(node['path']):
                _, _, other_hub, other_port = pair
                if other_hub in root_indexes and other_port:
                    companion = f'{root_indexes[other_hub]}-{other_port}'
                    node['connector'] = min(node['path'], companion, key=lambda value: tuple(map(int, value.split('-'))))
            node['connector'] = node['connector'] or node['path']

    if port_protocols is not None:
        by_port = {(hub, port): path for path, (hub, port, _, _) in ports.items()}
        for path, (_, _, other_hub, other_port) in ports.items():
            peer = by_port.get((other_hub, other_port))
            if peer and (protocol := max(port_protocols.get(path, 0), port_protocols.get(peer, 0))):
                port_protocols[path] = port_protocols[peer] = protocol

    serial_ports = {}
    for port, candidates in com_ports.items():
        if len(candidates) != 1:
            continue
        device = candidates[0]
        for _ in range(8):
            if device in node_by_devinst:
                serial_ports[port] = node_by_devinst[device]
                break
            device = api.parent(device)
            if device is None:
                break
    return buses, nodes, serial_ports, controllers


def _debug_rows(listing):
    by_serial = {}
    endpoint_count = Counter()
    for fields in map(str.split, listing.splitlines()):
        if len(fields) < 2 or fields[1] not in ('device', 'offline', 'unauthorized'):
            continue
        endpoint = next((part[13:] for part in fields[2:] if part.startswith('transport_id:')), '')
        by_serial.setdefault(fields[0].upper(), []).append((fields[1], endpoint))
        if endpoint:
            endpoint_count[endpoint] += 1
    return {serial: rows[0] for serial, rows in by_serial.items()
            if len(rows) == 1 and (not rows[0][1] or endpoint_count[rows[0][1]] == 1)}


def bind_debug(manager, devices, nodes):
    """Annotate the physical port only while both ends of the ADB link agree."""
    import sqlite3
    import subprocess
    import time
    from . import platform_tools
    from .adb_session import usb_endpoints
    from .board_cases import BOOT_ID, adb_listing, transport_identity
    from .tasks import TaskError

    registry = manager.terminal_registry or manager.board_registry
    executable = platform_tools.adb_executable()
    if registry is None or not executable or not devices:
        return
    serial_count = Counter(serial.upper() for _, serial in nodes.values() if serial)
    if not serial_count:
        return

    discovery_errors = (OSError, ValueError, subprocess.TimeoutExpired)
    try:
        rows = _debug_rows(adb_listing(executable))
    except discovery_errors:
        return

    candidates = []
    for path, (node, descriptor) in nodes.items():
        descriptor = descriptor.upper()
        if serial_count[descriptor] != 1 or descriptor not in rows:
            continue
        state, endpoint = rows[descriptor]
        node['adb_state'] = state
        if state == 'device' and re.fullmatch(r'[1-9][0-9]{0,19}', endpoint) and node.get('instance'):
            candidates.append((path, descriptor, endpoint))
    if not candidates:
        return
    try:
        endpoints = Counter(endpoint for _, endpoint in usb_endpoints())
    except discovery_errors:
        return

    deadline = time.monotonic() + 6
    matched = {}
    for path, descriptor, endpoint in candidates:
        remaining = deadline - time.monotonic()
        if endpoints[endpoint] != 1 or remaining <= 0:
            continue
        facts = transport_identity(executable, endpoint, min(remaining, 2))
        if (serial := facts.get('serial')) in devices and BOOT_ID.fullmatch(facts.get('boot_id', '')):
            matched.setdefault(serial, []).append((path, descriptor, endpoint))
    if not matched:
        return

    try:
        current_rows = _debug_rows(adb_listing(executable))
        current_endpoints = Counter(endpoint for _, endpoint in usb_endpoints())
        _, current_nodes, _, _ = read_inventory()
    except discovery_errors:
        return
    serial_count = Counter(serial.upper() for _, serial in current_nodes.values() if serial)
    with manager.lock:
        for serial, matches in matched.items():
            if len(matches) != 1:
                continue
            path, descriptor, endpoint = matches[0]
            node, _ = nodes[path]
            current_node, current_descriptor = current_nodes.get(path, ({}, ''))
            if (current_descriptor.upper() != descriptor or serial_count[descriptor] != 1
                    or current_node.get('instance') != node['instance']
                    or current_rows.get(descriptor) != ('device', endpoint) or current_endpoints[endpoint] != 1):
                continue

            device, state = devices[serial]
            board = manager.boards.get(serial)
            connection = state['connection_id']
            if (board is None or board.connection is not device or not device.present
                    or device.serial != serial or device.connection_id != connection):
                continue
            try:
                if registry.connection_identified_as(connection, serial):
                    node['bindings'].append(binding(state, 'adb', 'verified'))
            except (TaskError, sqlite3.Error):
                # The inventory remains available when the owner cannot confirm an attachment.
                continue


def binding(snapshot, kind, state):
    row = {'kind': kind, 'key': snapshot['key'], 'label': snapshot['label'],
           'serial': snapshot['serial'], 'state': state}
    if kind == 'serial':
        row.update(device=snapshot['dev'], label=snapshot.get('attachment_label') or snapshot['label'])
    return row


def flash_matches(node, serial, selector):
    ports = node['path'].split('-', 1)[1]
    vendor, product = (int(value, 16) for value in node['usb_id'].split(':'))
    return (selector.get('usb_address') == node['device_number']
            and selector.get('vendor_id') == vendor and selector.get('product_id') == product
            and selector.get('port_path', [])[1:] == list(map(int, ports.split('.')))
            and (not selector.get('usb_serial') or serial == str(selector['usb_serial']).upper()))


def usb_tree(manager):
    from .usb_topology import _physical_connections

    empty = {'available': False, 'platform': 'windows', 'buses': [], 'physical': [], 'recorded': []}
    port_protocols = {}
    try:
        buses, nodes, serial_ports, _ = read_inventory(port_protocols=port_protocols)
    except OSError:
        return dict(empty, reason='无法读取控制机的 USB 拓扑。')
    if not buses:
        return dict(empty, reason='无法读取控制机的 USB 拓扑。')
    manager.refresh_flash_presence()
    devices, recorded = {}, []
    for device in manager.all_devices():
        snapshot = device.snapshot()
        serial = snapshot['serial']
        if device.present and serial:
            devices[serial] = (device, snapshot)
        if snapshot['alive'] and (node := serial_ports.get(snapshot['dev'].upper())):
            node['bindings'].append(binding(snapshot, 'serial', 'identified' if serial else 'unidentified'))
        flash = getattr(device, 'flash_wiring', {})
        if serial and flash.get('path'):
            selector = flash.get('windows_selector')
            matches = ([node for node, identity in nodes.values() if flash_matches(node, identity, selector)]
                       if flash['state'] == 'verified' and selector else [])
            if len(matches) == 1:
                matches[0]['bindings'].append(binding(snapshot, 'flash', 'verified'))
            else:
                recorded.append(dict(binding(snapshot, 'flash', 'last_verified'), path=flash['path']))
    bind_debug(manager, devices, nodes)
    groups = _physical_connections(buses, single_hubs=True)
    return {'available': True, 'platform': 'windows', 'buses': buses, 'physical': groups,
            'recorded': recorded, 'port_protocols': port_protocols}
