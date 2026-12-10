"""Station-wide aliases for the physical USB ports that serial adapters use.

A hub may number its ports in an order unrelated to the labels on its case.
Administrators give each serial attachment path a short alias, and the device
directory can sort by those aliases or number them for addressing. The aliases
describe the machine room; they are not board identity, so they live in their
own small file.
"""
import hashlib
import json
from pathlib import Path
import re
import threading

from .web_settings import SettingsError, _atomic, _disk_lock

FILE_NAME = 'port-aliases.json'
MAX_PORTS = 1024
MAX_ALIAS = 32
_LOCK = threading.Lock()
# A Windows port without a USB location is keyed by its COM name. The number
# changes with enumeration, so such a key can label a port but cannot address it.
COM_NAME = re.compile(r'(?i)^COM[1-9][0-9]{0,7}$')


def addressable_port(port):
    """Whether a port key stays attached to the same physical socket."""
    return bool(port) and not COM_NAME.match(port)


def annotate_devices(devices, aliases):
    """Add display alias and addressability to each visible device row."""
    for row in devices:
        path = row.get('by_path') or row.get('last_path') or ''
        row['port_alias'] = aliases.get(path, '')
        row['port_addressable'] = addressable_port(path)
    return devices


def _valid_port(port):
    return (isinstance(port, str) and port and len(port.encode('utf-8')) <= 2048
            and not any(ord(char) < 32 or 127 <= ord(char) <= 159 for char in port))


def _valid_alias(alias):
    return (isinstance(alias, str) and alias == alias.strip() and 1 <= len(alias) <= MAX_ALIAS
            and not any(ord(char) < 32 or 127 <= ord(char) <= 159 for char in alias))


def _read(path):
    try:
        with open(path, 'rb') as source:
            raw = source.read(MAX_PORTS * 2200 + 1)
    except FileNotFoundError:
        return {}
    document = json.loads(raw)
    ports = document.get('ports') if isinstance(document, dict) and document.get('version') == 1 else None
    if (not isinstance(ports, dict) or len(ports) > MAX_PORTS
            or not all(_valid_port(port) and _valid_alias(alias) for port, alias in ports.items())):
        raise ValueError('port alias file is damaged')
    return ports


def _reply(ports):
    encoded = json.dumps(ports, ensure_ascii=False, sort_keys=True).encode('utf-8')
    return {'ports': ports, 'revision': hashlib.sha256(encoded).hexdigest()}


class PortAliases:
    def __init__(self, base):
        self.path = Path(base) / FILE_NAME

    def snapshot(self):
        with _LOCK:
            return _reply(_read(self.path))

    def mapping(self):
        """Current aliases without a revision, for annotating a device list."""
        with _LOCK:
            return _read(self.path)

    def set(self, port, alias):
        """Assign one alias, or remove it when alias is empty."""
        if not _valid_port(port):
            raise SettingsError('接口位置无效')
        if not isinstance(alias, str):
            raise SettingsError('接口别名无效')
        alias = alias.strip()
        if alias and not _valid_alias(alias):
            raise SettingsError('接口别名须为 1–%d 个字符，不含控制字符' % MAX_ALIAS)
        with _LOCK, _disk_lock(self.path):
            ports = _read(self.path)
            if alias:
                owner = next((other for other, value in ports.items()
                              if other != port and value.casefold() == alias.casefold()), None)
                if owner is not None:
                    raise SettingsError('别名「%s」已用于另一个接口' % alias, 409)
                if port not in ports and len(ports) >= MAX_PORTS:
                    raise SettingsError('接口别名数量已达上限', 409)
                ports[port] = alias
            else:
                ports.pop(port, None)
            data = json.dumps({'version': 1, 'ports': ports}, ensure_ascii=False, sort_keys=True).encode('utf-8')
            _atomic(self.path, data)
            return _reply(ports)

    def number(self, ports):
        """Assign 0..N-1 to the listed ports in one all-or-nothing write."""
        if (not isinstance(ports, list) or not ports or len(ports) > MAX_PORTS
                or not all(_valid_port(port) for port in ports)):
            raise SettingsError('接口编号列表无效')
        if len(set(ports)) != len(ports):
            raise SettingsError('接口编号列表包含重复接口')
        with _LOCK, _disk_lock(self.path):
            current = _read(self.path)
            assigned = {port: str(index) for index, port in enumerate(ports)}
            selected = set(assigned)
            final = {port: alias for port, alias in current.items() if port not in selected}
            final.update(assigned)
            # The request list alone is bounded; numbering new ports on top of a
            # full file must not produce a document _read() later rejects.
            if len(final) > MAX_PORTS:
                raise SettingsError('接口别名数量已达上限', 409)
            if len({alias.casefold() for alias in final.values()}) != len(final):
                raise SettingsError('编号与未选接口的别名冲突', 409)
            data = json.dumps({'version': 1, 'ports': final}, ensure_ascii=False, sort_keys=True).encode('utf-8')
            _atomic(self.path, data)
            return _reply(final)
