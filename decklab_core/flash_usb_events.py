"""Passive Linux USB notices for the ports covered by a flash invocation."""
import socket
import sys
from pathlib import PurePosixPath


def receive_usb_event(packet, ports):
    fields = dict(tuple(field.split(b'=', 1)) for field in packet.split(b'\0') if b'=' in field)
    action = fields.get(b'ACTION')
    if (action not in (b'add', b'remove') or fields.get(b'SUBSYSTEM') != b'usb'
            or fields.get(b'DEVTYPE') != b'usb_device'):
        return None
    path = PurePosixPath(fields.get(b'DEVPATH', b'').decode('ascii', 'replace')).name
    if path not in ports:
        return None
    receipt = {'event': 'host-usb', 'status': action.decode('ascii'), 'usb_port': path}
    product = fields.get(b'PRODUCT', b'').split(b'/')
    for key, field, base, limit in (
            ('usb_address', fields.get(b'DEVNUM', b''), 10, 127),
            ('vendor_id', product[0], 16, 65535),
            ('product_id', product[1] if len(product) > 1 else b'', 16, 65535)):
        try:
            value = int(field, base)
        except ValueError:
            continue
        if 1 <= value <= limit:
            receipt[key] = value
    return receipt


def watch_usb(device):
    if sys.platform != 'linux':
        return None, set(), 'unavailable-on-host'
    from .flash_discovery import _legacy_download_ports, _valid_usb_port
    path = device.get('port_path')
    if not _valid_usb_port(path):
        return None, set(), 'no-fixed-port'
    from .usb_topology import USB_DEVICES

    def sysfs_name(hops):
        return f'{hops[0]}-' + '.'.join(map(str, hops[1:]))

    ports = {sysfs_name(path)}
    listener = None
    try:
        ports.update(sysfs_name(hops) for hops in _legacy_download_ports(sysfs_name(path), path, USB_DEVICES))
        if not hasattr(socket, 'AF_NETLINK'):
            return None, ports, 'unavailable-on-host'
        listener = socket.socket(socket.AF_NETLINK, socket.SOCK_DGRAM, 15)  # NETLINK_KOBJECT_UEVENT
        listener.setblocking(False)
        listener.bind((0, 1))
        return listener, ports, 'watching'
    except OSError:
        if listener is not None:
            listener.close()
        return None, ports, 'unavailable-on-host'
