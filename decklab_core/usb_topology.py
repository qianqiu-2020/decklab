"""Host USB topology and board locations from collector records and sysfs."""
from pathlib import Path
import re
import sys
import threading
import time

from . import uart_native


USB_DEVICES = Path('/sys/bus/usb/devices')
TTY_DEVICES = Path('/sys/class/tty')
USB_PATH = re.compile(r'[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*')
USB_ROOT = re.compile(r'usb([1-9][0-9]*)')
USB_INTERFACE = re.compile(r'(.+):[0-9]+\.[0-9]+')
TYPEC_PORT = re.compile(r'port[0-9]+')
USB_PORT_LOCATION = re.compile(r'0x8000(?!0000)[\da-f]{4}')


def _sysfs_text(path):
    try:
        return ' '.join(path.read_bytes()[:256].decode('utf-8', 'replace').split())
    except OSError:
        return ''


def _driver(path):
    try:
        return (path / 'driver').readlink().name
    except OSError:
        return ''


def _usb_net_interfaces(path):
    try:
        return {entry.name for entry in (path / 'net').iterdir()}
    except OSError:
        return set()


def _typec_connector(bus, port):
    # The kernel links companion USB 2 and USB 3 root ports to one connector,
    # even when the USB buses belong to different host controllers.
    link = USB_DEVICES / f'{bus}-0:1.0' / f'usb{bus}-port{port}' / 'connector'
    try:
        connector = link.resolve(strict=True).name
    except (OSError, RuntimeError):
        return ''
    return connector if TYPEC_PORT.fullmatch(connector) else ''


def _linux_root_hub_groups(buses, protocols, names, peers, locations):
    roots = {node['path']: node for bus in buses for node in bus['children']
             if node['hub_ports'] and not node['connector']}
    groups = {}

    def join(left, right):
        key = min(left, right, key=_port_position)
        groups[left] = groups[right] = key

    for left in roots:
        right = names.get(peers.get(left))
        if right in roots and names.get(peers.get(right)) in (None, left):
            join(left, right)

    # Some hosts split speed branches between controllers without a peer link.
    # Require unique firmware locations as well as matching USB hub layouts.
    for paths in locations.values():
        if len(paths) != 2:
            continue
        left, right = paths
        if not (left in roots and right in roots and left not in peers and right not in peers
                and left not in groups and right not in groups):
            continue
        if (protocols[left] >= 5000) != (protocols[right] >= 5000) and _hub_slots([roots[left], roots[right]]):
            join(left, right)
    return groups


def _linux_port_facts(buses, nodes, root_counts):
    """Read port capabilities and the evidence for grouped host connections."""
    hubs = [(f"usb{bus['bus']}", f"{bus['bus']}-0:1.0", f"{bus['bus']}-",
             bus['speed_mbps'], root_counts[bus['bus']]) for bus in buses]
    hubs.extend((path, path + ':1.0', path + '.', node['speed_mbps'], node['hub_ports'])
                for path, node in nodes.items() if node['hub_ports'])
    protocols, names, peers, connectors, locations = {}, {}, {}, {}, {}
    for name, interface, prefix, speed, count in hubs:
        protocol = next((rate for rate in (5000, 480, 12) if (speed or 0) >= rate), None)
        if protocol is None:
            continue
        for port in range(1, count + 1):
            path, port_name = f'{prefix}{port}', f'{name}-port{port}'
            protocols[path], names[port_name] = protocol, path
            directory = USB_DEVICES / interface / port_name
            try:
                peers[path] = (directory / 'peer').resolve(strict=True).name
            except (OSError, RuntimeError):
                pass
            if name.startswith('usb'):
                if connector := _typec_connector(int(name[3:]), port):
                    connectors.setdefault(connector, []).append(path)
                elif _sysfs_text(directory / 'connect_type') == 'hotplug':
                    location = _sysfs_text(directory / 'location').lower()
                    if USB_PORT_LOCATION.fullmatch(location):
                        locations.setdefault(location, []).append(path)
    root_groups = _linux_root_hub_groups(buses, protocols, names, peers, locations)
    for path, root in root_groups.items():
        protocols[path] = protocols[root] = max(protocols[path], protocols[root])
    for path, peer in peers.items():
        if peer_path := names.get(peer):
            protocols[path] = protocols[peer_path] = max(protocols[path], protocols[peer_path])
    for paths in connectors.values():
        protocol = max(protocols[path] for path in paths)
        for path in paths:
            protocols[path] = protocol
    return protocols, root_groups


def _usb_branch(node):
    yield node
    for child in node['children']:
        yield from _usb_branch(child)


def _hub_slots(branches, single=False):
    # Match companion hub layouts before combining their logical port paths.
    # A different dock layout or a collision stays in the Linux bus view.
    if len(branches) not in ((1, 2) if single else (2,)) or not all(branch['hub_ports'] for branch in branches):
        return []
    layouts, slots = [], []
    for root in branches:
        layout, ports = {}, {}
        for node in _usb_branch(root):
            count = node['hub_ports']
            if not count:
                continue
            suffix = node['path'][len(root['path']):]
            layout[suffix] = (node['usb_id'][:4], node['revision'], count)
            children = {child['path']: child for child in node['children']}
            for port in range(1, count + 1):
                path = f"{node['path']}.{port}"
                child = children.get(path)
                if child is None or not child['hub_ports']:
                    ports[suffix + '.' + str(port)] = (path, child is not None)
        layouts.append(layout)
        slots.append(ports)
    if len(branches) == 2:
        if layouts[0] != layouts[1] or any(not rev for _, rev, _ in layouts[0].values()):
            return []
        if slots[0].keys() != slots[1].keys() or any(used and slots[1][key][1] for key, (_, used) in slots[0].items()):
            return []
    layout = []
    for key in sorted(slots[0], key=lambda value: tuple(map(int, value[1:].split('.')))):
        endpoints = [ports[key] for ports in slots]
        layout.append({'port': key[1:], 'paths': [path for path, _ in endpoints],
                       'device_path': next((path for path, used in endpoints if used), '')})
    return layout


def _physical_connections(buses, single_hubs=False, root_groups=None):
    root_groups = root_groups or {}
    groups = {}
    for root in buses:
        for node in root['children']:
            if node['connector']:
                groups.setdefault(node['connector'], []).append(node)
            elif node['hub_ports'] or node['bindings']:
                groups.setdefault(root_groups.get(node['path'], node['path']), []).append(node)
    connections = []
    for branches in groups.values():
        connector = branches[0]['connector']
        paths = [branch['path'] for branch in branches]
        if len(branches) == 1 and any(binding['kind'] == 'serial' for binding in branches[0]['bindings']):
            row = {'kind': 'direct_serial', 'paths': paths}
            if connector:
                row['connector'] = connector
            connections.append(row)
            continue
        network = set()
        billboard = False
        port_counts = set()
        for branch in branches:
            ports = 0
            for node in _usb_branch(branch):
                if node['hub_ports']:
                    ports += node['hub_ports'] - 1
                network.update(node['network'])
                billboard |= node['billboard']
            if branch['hub_ports']:
                # Each cascaded hub occupies one port. The root has no
                # upstream port in this count, so add back its deduction.
                port_counts.add(ports + 1)
        kind = 'dock' if network and billboard else 'hub' if port_counts else 'typec' if connector else 'direct_usb'
        row = {'kind': kind, 'connector': connector, 'paths': paths, 'network': sorted(network)}
        if kind == 'hub' and len(port_counts) == 1:
            row['downstream_ports'] = next(iter(port_counts))
            slots = _hub_slots(branches, single=single_hubs)
            if len(slots) == row['downstream_ports']:
                row['slots'] = slots
        connections.append(row)
    return sorted(connections, key=lambda row: (not row.get('connector'), row.get('connector') or row['paths'][0]))


def flash_usb_path(selector):
    ports = selector.get('port_path')
    if (not isinstance(ports, list) or not 2 <= len(ports) <= 16
            or any(type(port) is not int or not 1 <= port <= 65535 for port in ports)):
        return ''
    return str(ports[0]) + '-' + '.'.join(map(str, ports[1:]))


def usb_device(path):
    """An enumeration's identity and negotiated speed from sysfs."""
    if not USB_PATH.fullmatch(path):
        return {}
    node = USB_DEVICES / path
    try:
        inode = node.stat().st_ino
        address = int((node / 'devnum').read_text())
        vendor = int((node / 'idVendor').read_text(), 16)
        product = int((node / 'idProduct').read_text(), 16)
        speed = float((node / 'speed').read_text())
        if inode == node.stat().st_ino:
            return {'generation': (inode, address, vendor, product), 'speed_mbps': speed}
    except (OSError, ValueError):
        pass
    return {}


def usb_instance(generation):
    return f'{generation[0]}:{generation[1]}'


class AdbWiringDiscovery:
    """One read-only ADB listing per topology refresh, with concurrent refreshes coalesced."""

    def __init__(self):
        self.lock = threading.Lock()
        self.snapshot = None
        self.expires = 0
        self.states = {}

    def refresh(self, manager, devices, generations, *, collect_usage=False):
        boards = {device.serial: (device, device.connection_id) for device in devices
                  if device.serial and device.present}
        snapshot = (generations, {serial: connection for serial, (_, connection) in boards.items()})
        with self.lock:
            if not collect_usage and self.snapshot == snapshot and time.monotonic() < self.expires:
                return self.states
            self.states = self._read(manager, boards, generations, collect_usage) if boards and generations else {}
            self.snapshot = snapshot
            self.expires = time.monotonic() + 2
            return self.states

    @staticmethod
    def _read(manager, boards, generations, collect_usage):
        import subprocess
        from . import platform_tools
        from .board_cases import BOOT_ID, adb_listing, select_transport, transport_identity
        from .board_usage import ssh_identity, usage_sample

        executable = platform_tools.adb_executable()
        if not executable:
            return {}
        started = time.monotonic()
        try:
            listing = adb_listing(executable)
        except (ConnectionError, OSError, subprocess.TimeoutExpired):
            return {}
        states = dict.fromkeys(generations, 'unavailable')
        for fields in map(str.split, listing.splitlines()):
            for item in fields[2:]:
                if item.startswith('usb:') and item[4:] in states:
                    states[item[4:]] = fields[1]
        matches = {}
        identified, usage, ssh = {}, {}, {}
        usage_serials = tuple(boards) if collect_usage else ()
        deadline = time.monotonic() + 8
        for path, state in states.items():
            if state != 'device' or usb_device(path).get('generation') != generations[path]:
                continue
            try:
                endpoint = select_transport(listing, path)
            except ConnectionError:
                continue
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            facts = transport_identity(executable, endpoint, min(3, remaining), usage_serials=usage_serials)
            if not BOOT_ID.fullmatch(facts.get('boot_id', '')) or usb_device(path).get('generation') != generations[path]:
                continue
            serial = facts.get('serial')
            identified[path] = serial
            if serial in boards:
                matches.setdefault(serial, []).append(path)
                if collect_usage:
                    usage[path] = usage_sample(facts, time.time())
                    ssh[path] = ssh_identity(facts)

        with manager.lock:
            if getattr(manager, 'stopping', None) and manager.stopping.is_set():
                return states
            for serial, (device, connection) in boards.items():
                if device.serial != serial or device.connection_id != connection or not device.present:
                    continue
                if device.adb_wiring.get('verified_at', 0) > started:
                    continue
                paths = matches.get(serial, ())
                valid = len(paths) == 1 and not manager.board_registry.has_conflict(serial)
                if valid and usb_device(paths[0]).get('generation') == generations[paths[0]]:
                    remember_adb_wiring(manager, device, serial, connection, paths[0], generations[paths[0]])
                    if collect_usage:
                        manager.board_usage.remember_ssh(device, serial, connection, ssh[paths[0]])
                    if usage.get(paths[0]):
                        manager.board_usage.record(serial, usage[paths[0]])
                elif device.adb_wiring.get('path') in identified:
                    device.adb_wiring = {}
        return states


def remember_adb_wiring(manager, device, serial, connection, path, generation, *, persist=True):
    device.adb_wiring = {'serial': serial, 'connection_id': connection, 'path': path,
                         'generation': generation, 'verified_at': time.monotonic()}
    if persist and USB_PATH.fullmatch(path):
        manager.remember_adb_usb_path(serial, path)


def serial_usb_path(dev, by_path):
    if sys.platform == 'win32':
        # pySerial's location may include an interface suffix. COM alone has no USB location.
        match = re.match(r'usb-(' + USB_PATH.pattern + r')(?=[:.-]|$)', by_path)
        return match[1] if match else ''
    try:
        device = (TTY_DEVICES / Path(dev).name / 'device').resolve(strict=True)
    except (OSError, RuntimeError):
        return ''
    return next((p.name for p in (device, *device.parents) if USB_PATH.fullmatch(p.name)), '')


def device_wiring(manager, device, snapshot):
    if getattr(device, 'simulated', False) is True:
        return {}
    rows = {}
    if snapshot['dev']:
        path = serial_usb_path(snapshot['dev'], snapshot['by_path'])
        rows['serial'] = {'state': 'identified' if snapshot['serial'] else 'unidentified',
                          'current': True, 'device': snapshot['dev'], 'attachment': snapshot['by_path'], 'path': path}
        speed = usb_device(path).get('speed_mbps')
        if speed is not None:
            rows['serial']['speed_mbps'] = speed

    serial = snapshot['serial']
    if not serial:
        return rows
    registered = getattr(manager.hardware, 'board_tests', {}).get(serial, {}).get('usb_port', '')
    adb = getattr(device, 'adb_wiring', {})
    if (not device.present or adb.get('serial') != serial
            or adb.get('connection_id') != snapshot['connection_id']):
        adb = {}
    path = adb.get('path', '')
    physical = usb_device(path) if USB_PATH.fullmatch(path) else {}
    remembered = getattr(manager, 'adb_usb_paths', {}).get(serial, '')
    if physical and physical['generation'] == adb['generation']:
        rows['adb'] = {'state': 'verified', 'path': path, 'speed_mbps': physical['speed_mbps']}
    elif adb and sys.platform == 'win32' and time.monotonic() - adb['verified_at'] <= 15:
        rows['adb'] = {'state': 'verified'}
    elif USB_PATH.fullmatch(remembered):
        rows['adb'] = {'state': 'last_verified', 'path': remembered}
    elif USB_PATH.fullmatch(registered):
        rows['adb'] = {'state': 'registered', 'path': registered}
    elif device.present:
        rows['adb'] = {'state': 'unverified'}

    # Use the observation that feeds the existing flash presence flag.
    flash = getattr(device, 'flash_wiring', {})
    if flash or device.present:
        rows['flash'] = {key: value for key, value in flash.items() if key not in ('connection_id', 'windows_selector')}
        if not flash:
            rows['flash']['state'] = 'unverified'
        elif device.present and flash.get('connection_id') and snapshot['connection_id'] != flash['connection_id']:
            rows['flash']['state'] = 'last_verified'
            rows['flash'].pop('speed_mbps', None)
    elif 'adb' in rows:
        rows['flash'] = {'state': 'unknown'}
    for kind in ('adb', 'flash'):
        if kind in rows:
            rows[kind]['current'] = rows[kind]['state'] == 'verified'
    return rows


def _port_position(path):
    return tuple(map(int, path.replace('-', '.').split('.')))


def _source_linux_usb():
    interfaces, network, adb_paths = {}, {}, set()
    buses, attachments, devices = [], [], []
    for entry in USB_DEVICES.iterdir():
        name = entry.name
        if root := USB_ROOT.fullmatch(name):
            try:
                controller = _driver(entry.resolve(strict=True).parent)
            except (OSError, RuntimeError):
                continue
            try:
                speed = float(_sysfs_text(entry / 'speed'))
            except ValueError:
                speed = None
            ports = _sysfs_text(entry / 'maxchild')
            buses.append({'bus': int(root[1]), 'driver': controller, 'speed_mbps': speed,
                          'ports': int(ports) if ports.isdecimal() else 0})
        elif USB_PATH.fullmatch(name):
            attachments.append(entry)
        elif interface := USB_INTERFACE.fullmatch(name):
            driver = _driver(entry)
            if driver:
                interfaces.setdefault(interface[1], set()).add(driver)
            names = _usb_net_interfaces(entry)
            if names:
                network.setdefault(interface[1], set()).update(names)
            if tuple(_sysfs_text(entry / field).lower() for field in
                     ('bInterfaceClass', 'bInterfaceSubClass', 'bInterfaceProtocol')) == ('ff', '42', '01'):
                adb_paths.add(interface[1])

    for entry in attachments:
        path = entry.name
        physical = usb_device(path)
        if not physical:
            continue
        position = _port_position(path)
        ports = _sysfs_text(entry / 'maxchild')
        node = {'path': path, **physical, 'product': _sysfs_text(entry / 'product'),
                'connector': _typec_connector(*position) if len(position) == 2 else '',
                'hub_ports': int(ports) if ports.isdecimal() else 0,
                'revision': _sysfs_text(entry / 'bcdDevice'),
                'network': sorted(network.get(path, ())), 'billboard': _sysfs_text(entry / 'bDeviceClass') == '11',
                'drivers': sorted(interfaces.get(path, ())), 'adb': path in adb_paths}
        if usb_device(path).get('generation') == physical['generation']:
            devices.append(node)
    return {'buses': buses, 'devices': devices}


def usb_tree(manager):
    """Read host topology and identify online ADB endpoints for the owner view."""
    empty = {'available': False, 'buses': [], 'recorded': [], 'physical': []}
    if getattr(manager, 'simulated', False) is True:
        return dict(empty, reason='演示环境不读取控制机的 USB 拓扑。')
    if sys.platform == 'win32':
        from .windows_usb_topology import usb_tree as windows_tree
        return windows_tree(manager)
    if sys.platform != 'linux':
        return dict(empty, reason='当前控制机不提供 Linux USB 拓扑。')
    try:
        observed = uart_native.native_linux_usb(USB_DEVICES)
        if observed is None:
            observed = _source_linux_usb()
    except OSError:
        return dict(empty, reason='无法读取控制机的 USB 拓扑。')

    roots = {row['bus']: {'bus': row['bus'], 'driver': row['driver'], 'speed_mbps': row['speed_mbps'],
                         'children': []} for row in observed['buses']}
    root_counts = {row['bus']: row['ports'] for row in observed['buses']}
    nodes, generations, adb_paths = {}, {}, set()
    for row in sorted(observed['devices'], key=lambda row: _port_position(row['path'])):
        path = row['path']
        position = _port_position(path)
        parent = roots.get(position[0]) if len(position) == 2 else nodes.get(path.rsplit('.', 1)[0])
        if parent is None:
            continue
        generation = tuple(row['generation'])
        node = {key: row[key] for key in ('path', 'speed_mbps', 'product', 'connector', 'hub_ports',
                                          'revision', 'network', 'billboard', 'drivers')}
        node.update(device_number=generation[1], instance=usb_instance(generation),
                    usb_id='%04x:%04x' % generation[2:], bindings=[], children=[])
        nodes[path], generations[path] = node, generation
        if row['adb']:
            adb_paths.add(path)
        parent['children'].append(node)

    manager.refresh_flash_presence()
    devices = sorted(manager.all_devices(), key=lambda device: device.key)
    discovery = getattr(manager, 'adb_wiring_discovery', None)
    if discovery is not None:
        adb_generations = {path: generation for path, generation in generations.items() if path in adb_paths}
        for path, state in discovery.refresh(manager, devices, adb_generations).items():
            nodes[path]['adb_state'] = state
    recorded = []
    for device in devices:
        snapshot = device.snapshot()
        for kind, row in device_wiring(manager, device, snapshot).items():
            path = row.get('path')
            if not path:
                continue
            state = row['state']
            binding = {'kind': kind, 'key': snapshot['key'], 'label': snapshot['label'],
                       'serial': snapshot['serial'], 'state': state}
            if kind == 'serial':
                binding['device'] = row['device']
                binding['label'] = snapshot.get('attachment_label') or snapshot['label']
                current = snapshot['alive'] and state in ('identified', 'unidentified')
            else:
                current = state == 'verified'
            if current and path in nodes and usb_device(path).get('generation') == generations[path]:
                nodes[path]['bindings'].append(binding)
            elif snapshot['serial']:
                recorded.append(dict(binding, path=path, state='registered' if state == 'registered' else 'last_verified'))
    buses = [roots[bus] for bus in sorted(roots)]
    protocols, root_groups = _linux_port_facts(buses, nodes, root_counts)
    return {'available': True, 'buses': buses, 'recorded': recorded,
            'physical': _physical_connections(buses, root_groups=root_groups), 'port_protocols': protocols}
