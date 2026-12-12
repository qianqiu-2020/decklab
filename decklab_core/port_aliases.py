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


def _revision(ports):
    encoded = json.dumps(ports, ensure_ascii=False, sort_keys=True).encode('utf-8')
    return hashlib.sha256(encoded).hexdigest()


def _reply(ports):
    return {'ports': ports, 'revision': _revision(ports), 'guarded': True}


def _check_revision(ports, revision):
    if revision is not None and revision != _revision(ports):
        raise SettingsError('接口别名已更新，请刷新后重试', 409)


def _check_registry(manager):
    # Only channel health gates station-wide writes. A single corrupt probe
    # setting can degrade a directory row while the registry remains healthy.
    registry = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
    if registry is not None and (registry.health()['state'] == 'degraded' or not registry.available()):
        from .tasks import RegistryUnavailable
        raise RegistryUnavailable('注册库暂不可用，请恢复后重试')


def _check_attachment(manager, port, connection):
    device = manager.devices.get(port)
    current = device.connection_id if device and device.present else ''
    if current != connection:
        raise SettingsError('接口接线已变化，请刷新后重试', 409)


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

    def update(self, manager, payload):
        _check_registry(manager)
        # Older pages can still assign aliases or number without removals.
        number = payload.get('action') == 'number'
        if not any(key in payload for key in ('revision', 'remove_ports', 'connection_ids', 'connection_id')):
            if number:
                return self.number(payload.get('ports'), manager=manager)
            return self.set(payload.get('port'), payload.get('alias'), manager=manager)

        revision = payload.get('revision')
        if not isinstance(revision, str) or not revision:
            raise SettingsError('缺少接口别名版本')
        # Discovery publishes devices under lock and marks them present under
        # scan_lock. Pin both through replacement, before taking alias locks.
        with manager.scan_lock, manager.lock:
            if number:
                return self.number(payload.get('ports'), payload.get('remove_ports'), revision=revision,
                                   manager=manager, connections=payload.get('connection_ids'))
            port, connection = payload.get('port'), payload.get('connection_id')
            if ('remove_ports' in payload or 'connection_ids' in payload or not _valid_port(port)
                    or not isinstance(connection, str)):
                raise SettingsError('接口位置或连接编号无效')
            _check_attachment(manager, port, connection)
            return self.set(port, payload.get('alias'), revision=revision, manager=manager)

    def _commit(self, ports, manager):
        data = json.dumps({'version': 1, 'ports': ports}, ensure_ascii=False, sort_keys=True).encode('utf-8')
        # Discovery, manager and file locks may have queued this write.
        _check_registry(manager)
        _atomic(self.path, data)
        return _reply(ports)

    def set(self, port, alias, *, revision=None, manager=None):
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
            _check_revision(ports, revision)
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
            return self._commit(ports, manager)

    def number(self, ports, remove_ports=None, *, revision=None, manager=None, connections=None):
        """Assign 0..N-1 to the listed ports in one all-or-nothing write."""
        if (not isinstance(ports, list) or not ports or len(ports) > MAX_PORTS
                or not all(_valid_port(port) for port in ports)):
            raise SettingsError('接口编号列表无效')
        if len(set(ports)) != len(ports):
            raise SettingsError('接口编号列表包含重复接口')
        if manager is None:
            if remove_ports is not None or connections is not None:
                raise SettingsError('移除别名需要核对接线')
        elif revision is not None or remove_ports is not None or connections is not None:
            if (not revision or not isinstance(remove_ports, list) or len(remove_ports) > MAX_PORTS
                    or not all(_valid_port(port) for port in remove_ports)
                    or len(set(remove_ports)) != len(remove_ports) or set(ports).intersection(remove_ports)):
                raise SettingsError('接口别名移除列表无效')
            if (not isinstance(connections, list) or len(connections) != len(ports)
                    or not all(isinstance(item, str) and item for item in connections)
                    or not all(addressable_port(port) for port in ports)):
                raise SettingsError('接口编号需要当前可寻址的连接')
            for port, connection in zip(ports, connections):
                _check_attachment(manager, port, connection)
            history = {board.record.get('last_path') for board in manager.boards.values()
                       if not board.connection or not board.connection.present}
            if not history.issuperset(remove_ports):
                raise SettingsError('历史接口已变化，请刷新后重试', 409)
            for port in remove_ports:
                _check_attachment(manager, port, '')
        removed = set(remove_ports or [])
        with _LOCK, _disk_lock(self.path):
            current = _read(self.path)
            _check_revision(current, revision)
            if not removed.issubset(current):
                raise SettingsError('待移除的接口别名不存在', 409)
            assigned = {port: str(index) for index, port in enumerate(ports)}
            selected = set(assigned) | removed
            final = {port: alias for port, alias in current.items() if port not in selected}
            final.update(assigned)
            # The request list alone is bounded; numbering new ports on top of a
            # full file must not produce a document _read() later rejects.
            if len(final) > MAX_PORTS:
                raise SettingsError('接口别名数量已达上限', 409)
            seen = set()
            for alias in final.values():
                if alias.casefold() in seen:
                    raise SettingsError('编号与保留的别名「%s」冲突，请先修改或移除该别名' % alias, 409)
                seen.add(alias.casefold())
            return self._commit(final, manager)
