"""Read-only USB discovery and explicit flash targets, separate from UART identity."""
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import sqlite3
import threading
import time
from types import SimpleNamespace

from .board_maintenance import maintenance_for
from .flash_runner import FlashBinding, BoardControl, SerialEndpoint
from .flash_snapshot import plan_flash_snapshot
from .models import Board
from .storage import IdentityError
from .tasks import RegistryUnavailable, TaskError
from .uart_native import UartDiscoveryError, native_linux_download_ports


def executor_command():
    override = os.environ.get('DECKLAB_FLASH_EXECUTOR')
    candidates = ([Path(override)] if override else [
        Path('/usr/libexec/decklab/decklab-flash'),
        Path(__file__).resolve().parents[1] / 'decklab-flash',
        Path(__file__).resolve().parents[1] / 'decklab-flash.exe'])
    for candidate in candidates:
        if candidate.is_absolute() and candidate.is_file() and os.access(candidate, os.X_OK):
            return (str(candidate),)
    return ()


def _encoded(value):
    return json.dumps(value, sort_keys=True, separators=(',', ':'), allow_nan=False)


def _valid_usb_port(port):
    return isinstance(port, list) and 2 <= len(port) <= 16 and all(
        type(hop) is int and 1 <= hop <= (65535 if index == 0 else 255)
        for index, hop in enumerate(port))


def _numeric_usb_port(path):
    if (not isinstance(path, str) or len(path) > 65
            or not re.fullmatch(r'[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*', path)):
        return None
    port = [int(part) for part in path.replace('-', '.').split('.')]
    return port if _valid_usb_port(port) else None


def download_ports(adb_port, sys_usb=Path('/sys/bus/usb/devices')):
    """Resolve known Fastboot paths from the platform's verified ADB binding."""
    from .board_cases import WINDOWS_ADB_BINDING
    if isinstance(adb_port, str) and WINDOWS_ADB_BINDING.fullmatch(adb_port):
        # A Windows ADB board key carries no Fastboot USB address. The
        # generation scan must require a new device and an exact UART echo.
        return []
    original = _numeric_usb_port(adb_port)
    if original is None:
        raise TaskError('已核实的 ADB 接线位置无效，请重新检测', 409)
    try:
        ports = native_linux_download_ports(sys_usb, adb_port)
    except UartDiscoveryError as error:
        raise TaskError(str(error), 503) from error
    if ports is not None:
        if (not 1 <= len(ports) <= 2 or not all(_valid_usb_port(port) for port in ports)
                or ports[0] != original or len(ports) == 2 and ports[1] == original):
            raise TaskError('本机设备发现组件返回了无效的下载口', 502)
        return ports
    return _legacy_download_ports(adb_port, original, sys_usb)


def _legacy_download_ports(adb_port, original, sys_usb):
    ports = [original]
    bus, _, path = adb_port.partition('-')
    upstream, separator, port = path.rpartition('.')
    hub = bus + '-' + (upstream if separator else '0')
    port_name = (hub if separator else 'usb' + bus) + '-port' + port
    entries = list(sys_usb.glob(hub + ':*/' + port_name))
    if len(entries) == 1:
        try:
            entry = entries[0].resolve(strict=True)
            peer = (entry / 'peer').resolve(strict=True)
            if (peer / 'peer').resolve(strict=True) == entry:
                parent, _, _ = peer.parent.name.partition(':')
                match = re.fullmatch(r'([1-9][0-9]*)-(0|[1-9][0-9]*(?:\.[1-9][0-9]*)*)', parent)
                suffix = re.fullmatch(r'(?:usb' + match[1] + '|' + re.escape(parent) +
                                      r')-port([1-9][0-9]*)', peer.name) if match else None
                if suffix and peer != entry:
                    path = match[1] + '-' + (match[2] + '.' if match[2] != '0' else '') + suffix[1]
                    companion = _numeric_usb_port(path)
                    if companion is not None and companion != original:
                        ports.append(companion)
        except (OSError, RuntimeError):
            pass  # A missing or unstable kernel link leaves the original port as the only candidate.
    return ports


def _diagnostic(value):
    if value is None:
        return ''
    if not isinstance(value, str):
        raise TaskError('flashing discovery returned an invalid diagnostic', 502)
    return ''.join(char if char.isprintable() else ' ' for char in value).strip()[:512]


def _selector(value):
    if not isinstance(value, dict):
        raise TaskError('flashing discovery returned an invalid USB selector', 502)
    ports = value.get('port_path')
    if not _valid_usb_port(ports):
        raise TaskError('flashing discovery did not return a fixed physical USB path', 502)
    result = {'port_path': list(ports)}
    for key in ('vendor_id', 'product_id', 'usb_address'):
        if key in value:
            upper = 127 if key == 'usb_address' else 65535
            if type(value[key]) is not int or not 1 <= value[key] <= upper:
                raise TaskError('flashing discovery returned an invalid USB identifier', 502)
            result[key] = value[key]
    if value.get('usb_serial'):
        serial = value['usb_serial']
        if not isinstance(serial, str) or len(serial.encode()) > 128 or any(ord(c) < 32 for c in serial):
            raise TaskError('flashing discovery returned an invalid USB serial', 502)
        result['usb_serial'] = serial
    return result


def _link_speed(candidate):
    speed = candidate.get('usb_link_speed')
    return speed if type(speed) is int and 1 <= speed <= 6 else None


def _profile(value):
    if not isinstance(value, dict) or len(_encoded(value).encode()) > 512 * 1024:
        raise TaskError('flashing discovery returned an invalid board profile', 502)
    # These profiles come from fixed executor templates. USB data cannot name
    # host loaders, executables, paths or a different attachment.
    def inspect(item):
        if isinstance(item, dict):
            if set(item) & {'path', 'argv', 'prepare', 'download_device', 'source_path', 'workspace'}:
                raise TaskError('automatic board profile contains host-controlled fields', 502)
            for child in item.values():
                inspect(child)
        elif isinstance(item, list):
            for child in item:
                inspect(child)
    inspect(value)
    if value.get('id') not in ('auto-live-layout-v1', 'auto-spacemit-gpt-v1'):
        raise TaskError('automatic board profile is not a supported executor template', 502)
    if set(value) - {'id', 'identity', 'storages', 'chip_family', 'bootrom_identity', 'ram_loader_protocol'}:
        raise TaskError('automatic board profile contains unsupported capabilities', 502)
    if value.get('ram_loader_protocol') and (value['ram_loader_protocol'] != 'spacemit-ram-v1'
            or value['id'] != 'auto-spacemit-gpt-v1' or value.get('chip_family') != 'k3'
            or value.get('bootrom_identity')):
        raise TaskError('unsupported live RAM loader capability', 502)
    if value.get('chip_family') not in (None, '', 'k1', 'k3'):
        raise TaskError('automatic board profile contains an unsupported chip family', 502)
    storages = value.get('storages')
    if not isinstance(storages, list) or len(storages) != 1:
        raise TaskError('automatic board profile must describe one checked storage', 502)
    for storage in storages:
        if not isinstance(storage, dict) or storage.get('select_oem') or storage.get('layout_target') or storage.get('verify_getvar'):
            raise TaskError('automatic board profile contains unsupported device commands', 502)
        storage_id = storage.get('id')
        if not isinstance(storage_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{1,64}', storage_id):
            raise TaskError('automatic board profile contains an invalid storage', 502)
        if value['id'] == 'auto-live-layout-v1':
            expected = {'size_getvar': 'storage-size:' + storage_id,
                        'sector_size_getvar': 'logical-sector-size:' + storage_id,
                        'layout_getvar': 'partition-layout:' + storage_id}
            if any(storage.get(key) != item for key, item in expected.items()) or storage.get('layout_source'):
                raise TaskError('automatic live layout queries differ from the fixed template', 502)
            if storage.get('full_disk_target') not in (None, '', 'disk'):
                raise TaskError('automatic profile contains an unsupported whole-disk target', 502)
        elif (storage_id != 'active' or storage.get('layout_source') != 'spacemit-gpt'
              or storage.get('size_getvar') != '__decklab_gpt_capacity'
              or any(storage.get(key) for key in ('full_disk_target', 'sector_size_getvar', 'layout_getvar'))):
            raise TaskError('automatic GPT layout differs from the fixed executor template', 502)
    return value


def _strong_serial(candidate):
    serial = candidate.get('serial')
    identity = candidate.get('identity')
    if (candidate.get('strong_serial') is not True or candidate.get('serial_source') not in ('fastboot', 'eeprom')
            or not isinstance(identity, dict) or identity.get('serialno') != serial
            or not isinstance(serial, str) or not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9_.:-]{3,99}', serial)):
        return ''
    if candidate.get('serial_source') == 'eeprom' and identity.get('eeprom-serial') != serial:
        return ''
    return '' if placeholder_serial(serial) else serial


def placeholder_serial(serial):
    """A default value firmware reports instead of a board serial, such as U-Boot's 0123456789ABCDEF."""
    compact = str(serial or '').strip().lower().replace('-', '').replace(':', '')
    # Same table as sequenceBoardSerial in
    # native/mcp-gateway/internal/stationtask/flash_sequence.go;
    # tests/test_placeholder_serials.py keeps the two copies equal.
    return (compact in ('unknown', 'unknow', 'default', 'serial', 'serialno', '0123456789', '123456789',
                        '12345678', '1234567890', 'abcdef', 'none', 'null', 'dfudevice', 'spacemit', 'fastboot',
                        'device', '123456789abcdef', '0123456789abcdef') or len(set(compact)) <= 1)


def serial_evidence(row, data, *, current):
    """An old attachment's identity is not a reading from this enumeration."""
    serial = row['serial'] or ''
    proof = data.get('serial_evidence')
    if (serial and isinstance(proof, dict) and proof.get('serial') == serial
            and proof.get('target_generation') == row['generation']):
        if proof.get('source') == 'board-binding' and proof.get('verified') is False:
            return proof
        if (current and data.get('mode') in ('loader', 'fastboot') and proof.get('verified') is True
                and proof.get('source') in ('eeprom', 'fastboot-serialno', 'usb-descriptor')):
            return proof
    return {'serial': serial, 'source': 'board-binding' if serial else 'none',
            'verified': False, 'attachment_proof': 'none'}


def observed_mode(document):
    """For display only. A scan hint cannot authorize a serial-less probe."""
    return document.get('mode', document.get('scan_mode', 'unknown'))


def historical_serial_evidence(proof):
    """Retain the origin of a past reading, without claiming a current attachment."""
    return {'serial': proof['serial'], 'target_generation': proof['target_generation'],
            'source': 'board-binding', 'verified': False, 'attachment_proof': 'none',
            'previous_source': proof['source']}


def _reuse_snapshot(row, mode):
    # Enumeration can reuse a selector without reading the board identity.
    document = row['document']
    proof = serial_evidence(row, document, current=True)
    if proof['verified']:
        document['serial_evidence'] = historical_serial_evidence(proof)
    if mode == 'bootrom' and document.get('mode') != mode:
        # Never expose loader capabilities or identity on a BootROM scan.
        for key in ('identity', 'profile', 'inspection', 'modes', 'preparable', 'chip'):
            document.pop(key, None)
        # A bound 'mode=bootrom' authorizes serial-less probes, including
        # on older registries. Keep the enumeration hint separate.
        document.pop('mode', None)
        document.update(scan_mode=mode, supported=False, reason='select this USB device to read its flashing capabilities')
    elif mode in ('loader', 'fastboot') and not document.get('supported'):
        document.pop('scan_mode', None)
        document['mode'] = mode
    return document


class FlashDiscovery:
    def __init__(self, manager, executor, argv=None):
        self.manager, self.store, self.executor = manager, manager.store, executor
        self.registry_owner = getattr(getattr(manager, 'tasks', None), 'registry_owner', None)
        self.argv = tuple(argv) if argv is not None else executor_command()
        self.lock = manager.flash_discovery_lock if hasattr(manager, 'flash_discovery_lock') else threading.RLock()

    def _rows(self):
        with self.store.lock:
            return [dict(row) for row in self.store.db.execute('SELECT * FROM flash_targets')]

    def _save(self, row):
        with self.store.lock, self.store.db:
            self._write_row(row)

    def _write_row(self, row):
        self.store.db.execute('INSERT INTO flash_targets VALUES(?,?,?,?,?,?) '
            'ON CONFLICT(id) DO UPDATE SET generation=excluded.generation,serial=excluded.serial,'
            'document=excluded.document,seen=excluded.seen,present=excluded.present',
            (row['id'], row['generation'], row.get('serial') or None,
             _encoded(row['document']), row['seen'], int(row['present'])))

    def get(self, target_id, generation=None, require_present=True):
        if not isinstance(target_id, str) or not re.fullmatch(r'[0-9a-f]{24}', target_id):
            raise TaskError('USB flash target not found', 404)
        if self.registry_owner is not None:
            return self.registry_owner.flash_observation(
                'get', target_id=target_id, generation=generation, require_present=require_present)
        with self.store.lock:
            row = self.store.db.execute('SELECT * FROM flash_targets WHERE id=?', (target_id,)).fetchone()
        if row is None:
            raise TaskError('USB flash target not found', 404)
        result = dict(row)
        result['document'] = json.loads(result['document'])
        if (generation is not None and result['generation'] != generation
                or require_present and not result['present']):
            raise TaskError('USB flash connection changed; detect the device again', 409)
        return result

    def public(self, row, *, routing_hint=False):
        data = row['document']
        return {'id': row['id'], 'target_id': row['id'], 'generation': row['generation'],
                'target_generation': row['generation'], 'serial': row.get('serial') or '',
                'serial_evidence': serial_evidence(row, data, current=row['present']),
                'label': data.get('label', 'USB ' + '.'.join(map(str, data['device']['port_path']))),
                'usb': data['device'], 'mode': observed_mode(data),
                'usb_link_speed': _link_speed(data) if row['present'] else None,
                'supported': bool(data.get('supported')), 'reason': data.get('reason', ''),
                'diagnostic': data.get('diagnostic', ''),
                'present': bool(row['present']), 'identity': data.get('identity', {}),
                'chip': data.get('chip', ''), 'console_link': self._public_link(row),
                **({'last_verified_serial': data['last_verified_serial']}
                   if routing_hint and not row.get('serial') and data.get('last_verified_serial') else {})}

    def _public_link(self, row):
        link = row['document'].get('uart_link')
        if not link:
            return None
        catalogue = self.manager.board_registry if self.registry_owner is not None else self.store
        result = {'state': link.get('state', ''), 'reason': link.get('reason', '')}
        for key in ('serial', 'usb_serial'):
            if link.get(key):
                result[key] = link[key]
                result[key.replace('serial', 'label')] = (catalogue.get(link[key]) or {}).get('label', '')
        return result

    def switch_bindings(self, serial, connection_id):
        """Snapshot inactive associations before detaching a UART identity."""
        rows = []
        maintenance = maintenance_for(self.manager)
        if maintenance.holds(serial):
            raise IdentityError('板卡仍被刷机或恢复任务占用，请先结束原任务')
        for row in self._rows():
            row['document'] = json.loads(row['document'])
            link = row['document'].get('uart_link') or {}
            if row.get('serial') != serial and link.get('connection_id') != connection_id and link.get('serial') != serial:
                continue
            if maintenance.target_holds(row['id']):
                raise IdentityError('刷机 USB 仍被任务占用，请先结束原任务')
            rows.append(row)
        return rows

    def clear_switch_bindings(self, serial, rows):
        for row in rows:
            data = row['document']
            data.pop('uart_link', None)
            if row['serial'] in (None, '', serial):
                row['serial'], row['generation'] = None, secrets.token_hex(12)
                keys = ('endpoint', 'fingerprint', 'device', 'mode', 'superseded_by')
                row['document'] = {name: data[name] for name in keys if name in data}
                row['document'].update(supported=False, reason='select this USB device to read its flashing capabilities')
            self._save(row)

    def refresh(self):
        with self.lock:
            try:
                return self._refresh()
            except RegistryUnavailable:
                raise
            except (TaskError, ValueError, OSError):
                retained = self._recoverable_targets()
                if retained:
                    return {'available': False, 'reason': 'USB discovery is unavailable; retained tasks can still be managed',
                            'targets': retained}
                raise

    def current_for_board(self, serial):
        """Resolve a probed download target using the current USB enumeration."""
        result = self.refresh()
        if not result['available'] or self.manager.board_registry.has_conflict(serial):
            return None
        matches = []
        for target in result['targets']:
            if not target['present']:
                continue
            link = target['console_link'] or {}
            if link.get('state') in ('ambiguous', 'mismatch') and serial in (
                    target['serial'], link.get('serial'), link.get('usb_serial')):
                return None
            if target['serial'] == serial:
                matches.append(target)
        if len(matches) != 1 or not matches[0]['supported']:
            return None
        return {key: matches[0][key] for key in ('serial', 'target_id', 'target_generation')}

    def wait_for_download(self, serial, ports, previous, context, *, actor, client_id,
                          expected_console_connection=None):
        """Prefer the verified socket and require a serial echo on a different path."""
        deadline = time.monotonic() + 15
        while True:
            context.check()
            scan = self.refresh()
            if not scan['available']:
                raise TaskError(scan.get('reason') or 'USB discovery is unavailable', 503)
            fresh = [target for target in scan['targets'] if target['present']
                     and target['target_generation'] not in previous]
            matches = [target for target in fresh if target['usb']['port_path'] in ports]
            if len(matches) > 1:
                raise TaskError('同一 USB 插座出现多个下载目标，无法确认当前板卡', 409)
            if not matches and (ports or len(fresh) != 1) and time.monotonic() < deadline:
                context.cancelled.wait(.25)
                continue
            alternate_path = not matches
            if alternate_path and len(fresh) != 1:
                break
            target = (matches or fresh)[0]
            context.check()
            verified = self.probe(target['target_id'], target['target_generation'], actor=actor,
                                  client_id=client_id, require_identity=serial,
                                  require_console_link=alternate_path,
                                  expected_console_connection=expected_console_connection)
            if verified['mode'] == 'bootrom' and verified['supported']:
                verified = self._identify_download(verified, serial, context, actor, client_id)
            link = verified['console_link'] or {}
            if (not verified['supported'] or verified['serial'] != serial or self.store.has_conflict(serial)
                    or link.get('state') in ('ambiguous', 'mismatch')):
                raise TaskError(verified.get('reason') or 'USB flash target is not ready', 409)
            return {key: verified[key] for key in ('serial', 'target_id', 'target_generation', 'serial_evidence')}
        if not ports:
            raise TaskError('控制器已确认请求，但未发现唯一的新下载设备', 409)
        raise TaskError('控制器已确认请求，但已核实的 USB 端口未出现新的下载设备', 409)

    def _identify_download(self, target, serial, context, actor, client_id):
        from .flash_tasks import FlashActions
        tasks = self.manager.tasks
        result = FlashActions(self.manager).backup({
            'target_id': target['target_id'], 'target_generation': target['target_generation'],
            'binding_revision': 1, 'request_id': 'identify-usb-' + context.id, 'client_id': client_id,
        }, None, actor, identity_only=True, expected_serial=serial)
        if result.status != 202:
            raise TaskError(result.payload['error'], result.status)
        identity_task = result.payload['task']['id']
        receipt = context.store.get(context.id)['result'] or {}
        context.store.update(context.id, result=dict(receipt, identity_task_id=identity_task))
        context.on_cancel(lambda: tasks.cancel(identity_task, actor))
        context.stage('reading-board-serial')
        while True:
            receipt = tasks.store.get(identity_task)
            if receipt['state'] not in ('queued', 'running'):
                break
            context.check()
            context.cancelled.wait(.25)
        context.check()
        if receipt['state'] != 'completed' or (receipt.get('result') or {}).get('serial') != serial:
            raise TaskError(receipt['error'] or '未能核实下载设备的板载序列号', 409)
        generation = receipt['result']['target_generation']
        return self.probe(target['target_id'], generation, actor=actor, client_id=client_id,
                          expected_serial=serial, require_identity=serial)

    def _recoverable_targets(self, exclude=()):
        """Outstanding executions stay reachable even after their cable vanishes."""
        if self.registry_owner is not None:
            rows = self.registry_owner.flash_observation('recoverable')
        else:
            with self.store.lock:
                rows = self.store.db.execute('SELECT DISTINCT f.* FROM flash_targets f '
                    'JOIN task_flash_targets x ON x.target_id=f.id JOIN tasks t ON t.id=x.task_id '
                    "WHERE t.state IN ('queued','running') OR EXISTS "
                    '(SELECT 1 FROM flash_resource_holds h WHERE h.task_id=t.id) ORDER BY f.id').fetchall()
        result = []
        for value in rows:
            if value['id'] in exclude:
                continue
            row = dict(value)
            if self.registry_owner is None:
                row['document'] = json.loads(row['document'])
            row['present'] = False
            target = self.public(row)
            target.update(supported=False,
                          reason='USB device is offline or unverified; an active or recovery task remains')
            result.append(target)
        return result

    def _refresh(self):
        if self.registry_owner is not None and self.registry_owner.health()['state'] == 'degraded':
            raise RegistryUnavailable('注册库响应慢，已暂停 USB 设备刷新')
        if not self.argv:
            return {'available': False, 'reason': 'bundled flashing executor is unavailable',
                    'targets': self._recoverable_targets()}
        result = self.executor.discover(self.argv, probe=False)
        devices = result.get('devices')
        if not isinstance(devices, list) or len(devices) > 128:
            raise TaskError('flashing discovery returned an invalid device list', 502)
        candidates = []
        for candidate in devices:
            if not isinstance(candidate, dict):
                raise TaskError('flashing discovery returned an invalid device', 502)
            selector = _selector(candidate.get('device'))
            candidates.append((selector, candidate))
        observed = [{'endpoint': '.'.join(map(str, selector['port_path'])),
                     'fingerprint': hashlib.sha256(_encoded(selector).encode()).hexdigest()}
                    for selector, _ in candidates]
        seen = self._commit_snapshot(observed, candidates)
        targets = [self.public(self.get(target_id), routing_hint=True) for target_id in sorted(seen)]
        targets.extend(self._recoverable_targets(exclude=seen))
        self.manager.refresh_flash_presence()
        response = {'available': True, 'targets': targets}
        if os.name == 'nt' and not candidates:
            from .windows_flash_usb import empty_scan_reason
            response['reason'] = empty_scan_reason()
        return response

    def _snapshot_rows(self, observed):
        if not observed:
            return {}
        placeholders = ','.join('?' for _ in observed)
        rows = self.store.db.execute('SELECT * FROM flash_targets WHERE '
            "json_extract(document,'$.endpoint') IN (" + placeholders + ') ORDER BY rowid',
            [entry['endpoint'] for entry in observed])
        existing = {}
        for value in rows:
            row = dict(value)
            document = row['document'] = json.loads(row['document'])
            if not document.get('superseded_by'):
                existing.setdefault(document['endpoint'], row)
        return existing

    def _commit_snapshot(self, observed, candidates):
        if self.registry_owner is not None:
            return self.registry_owner.flash_observation('snapshot', observed=[
                {'selector': _encoded(selector), 'mode': candidate.get('mode', 'unknown'),
                 'link_speed': _link_speed(candidate)}
                for selector, candidate in candidates
            ])
        try:
            with self.store.lock, self.store.db:
                # Keep the durable read, Go plan and writes in one transaction.
                self.store.db.execute('BEGIN IMMEDIATE')
                existing = self._snapshot_rows(observed)
                stored = {endpoint: {
                    'endpoint': endpoint, 'id': row['id'], 'generation': row['generation'],
                    'fingerprint': row['document'].get('fingerprint') or '', 'present': bool(row['present']),
                } for endpoint, row in existing.items()}
                attachments = plan_flash_snapshot(observed, stored)
                created = [entry['id'] for found, entry in zip(observed, attachments)
                           if found['endpoint'] not in existing]
                if created:
                    placeholders = ','.join('?' for _ in created)
                    if self.store.db.execute('SELECT 1 FROM flash_targets WHERE id IN (' + placeholders + ')',
                                             created).fetchone():
                        raise TaskError('flashing discovery attachment plan conflicts with stored identity', 502)
                for found, (selector, candidate), entry in zip(observed, candidates, attachments):
                    old = existing.get(found['endpoint'])
                    reuse = entry['reuse']
                    document = _reuse_snapshot(old, candidate.get('mode')) if reuse else {
                        **found, 'device': selector, 'mode': candidate.get('mode', 'unknown'), 'supported': False,
                        'reason': 'select this USB device to read its flashing capabilities',
                    }
                    document['usb_link_speed'] = _link_speed(candidate)
                    self._write_row({'id': entry['id'], 'generation': entry['generation'],
                                     'serial': old['serial'] if reuse else None, 'document': document,
                                     'seen': time.time(), 'present': True})
                seen = [entry['id'] for entry in attachments]
                if seen:
                    placeholders = ','.join('?' for _ in seen)
                    self.store.db.execute('UPDATE flash_targets SET present=0 WHERE present<>0 AND id NOT IN ('
                                          + placeholders + ')', seen)
                else:
                    self.store.db.execute('UPDATE flash_targets SET present=0 WHERE present<>0')
                return seen
        except sqlite3.Error:
            raise TaskError('flashing discovery could not update the target registry', 502) from None

    def view(self, target_id, generation=None, require_present=True):
        row = self.get(target_id, generation, require_present)
        return SimpleNamespace(serial=row.get('serial') or '', target_id=row['id'],
                               target_generation=row['generation'], key='', row=row)

    def binding(self, target_id, generation=None):
        row = self.get(target_id, generation)
        data = row['document']
        if not data.get('supported') or not data.get('profile'):
            raise TaskError(data.get('reason') or 'USB device does not provide a supported flashing layout', 409)
        profile = _profile(data['profile'])
        return FlashBinding(row.get('serial') or '', 1, str(profile.get('id') or 'auto-detected'), profile,
            BoardControl(), SerialEndpoint('none'), 'auto-' + row['id'], self.argv, data['device'],
            target_id=row['id'], target_generation=row['generation'])

    def probe(self, target_id, generation, *, actor='web', client_id='', expected_serial=None,
              require_identity=None, require_console_link=False, expected_console_connection=None):
        if not isinstance(generation, str) or not generation:
            raise TaskError('USB target generation is required')
        self.refresh()
        maintenance = maintenance_for(self.manager)
        links = getattr(self.manager, 'console_links', None)
        token = links.start() if links is not None else None
        try:
            with self.lock:
                row = self.get(target_id, generation)
                serial = row.get('serial') or ''
                if (expected_serial is not None and expected_serial != serial
                        or require_identity and serial and require_identity != serial):
                    raise TaskError('USB flash target board identity changed', 409)
                data = row['document']
                resources = ['flash-usb:local:' + '.'.join(map(str, data['device']['port_path']))]
                with maintenance.inspect_target_scope(target_id, generation, serial, resources, actor, client_id):
                    row, pending_bind = self._probe_locked(row, data, target_id, generation, resources,
                                                           maintenance, links, token, actor, client_id,
                                                           require_identity, require_console_link,
                                                           expected_console_connection)
        finally:
            if token:
                links.cancel(token)
        if pending_bind is not None:
            self._bind_console(row, *pending_bind)
        self.manager.refresh_flash_presence()
        return self.public(row)

    def _probe_locked(self, row, data, target_id, generation, resources, maintenance, links, token,
                      actor, client_id, require_identity, require_console_link, expected_console_connection):
        pending_bind = None
        try:
            if token:
                result = self.executor.discover(self.argv, probe=True, device=data['device'], link_token=token)
            else:
                result = self.executor.discover(self.argv, probe=True, device=data['device'])
        except BaseException as error:
            if getattr(error, 'cleanup_confirmed', True) is False:
                task = maintenance.retain_target_inspection_failure(target_id, generation,
                    row.get('serial') or '', resources, actor, client_id, attempt_id=secrets.token_hex(12),
                    details={'target_id': target_id, 'target_generation': generation})
                error.recovery_task_id = task['id']
            raise
        devices = result.get('devices')
        if not isinstance(devices, list) or len(devices) != 1:
            raise TaskError('selected USB flash target is missing or ambiguous', 409)
        candidate = devices[0]
        if not isinstance(candidate, dict) or not isinstance(candidate.get('identity', {}), dict):
            raise TaskError('flashing discovery returned invalid identity metadata', 502)
        if _selector(candidate.get('device')) != data['device']:
            raise TaskError('USB connection changed during capability detection', 409)
        serial = _strong_serial(candidate)
        can_read_bootrom = not (serial or row.get('serial')) and candidate.get('mode') == 'bootrom' and (
            candidate.get('preparable') is True or candidate.get('can_prepare_from_image') is True)
        if require_identity and require_identity != serial and not can_read_bootrom:
            raise TaskError('下载设备未返回与原板一致的硬件序列号，需先核实身份', 409)
        echoed = links.finish(token) if token and candidate.get('link_sent') is True else []
        link, console = self._link_document(echoed, serial)
        if require_console_link and (not link or link['state'] != 'linked' or link['serial'] != require_identity):
            raise TaskError('下载设备换了 USB 路径，原板串口没有返回唯一匹配的识别回显', 409)
        if expected_console_connection is not None and (
                not link or link.get('connection_id') != expected_console_connection):
            raise TaskError('下载设备的串口连接已变化，请重新检测', 409)
        if serial:
            duplicate = any(other['id'] != row['id'] and other['present'] and other['serial'] == serial
                            for other in self._rows())
            if duplicate or self.store.has_conflict(serial):
                self.store.mark_conflict(serial)
                for other in self._rows():
                    if other['serial'] == serial:
                        other['document'] = json.loads(other['document'])
                        other['document'].update(supported=False, reason='conflicting USB board identity')
                        self._save(other)
                raise TaskError('conflicting USB board identity; resolve the duplicate before flashing', 409)
            record = self.store.get(serial)
            if record is None:
                info = {'serial': serial, 'serial_source': candidate.get('serial_source', 'fastboot'), 'identity_status': 'confirmed',
                        'hostname': candidate.get('identity', {}).get('product', '')}
                record = self.store.bind(info, '', '')
            with self.manager.lock:
                if serial not in self.manager.boards:
                    self.manager.boards[serial] = Board(record)
        profile = _profile(candidate['profile']) if candidate.get('profile') is not None else None
        data.pop('scan_mode', None)
        data.pop('serial_evidence', None)
        if serial and candidate.get('mode') in ('loader', 'fastboot'):
            source = 'eeprom' if candidate['serial_source'] == 'eeprom' else 'fastboot-serialno'
            data['serial_evidence'] = {'serial': serial, 'target_generation': generation, 'source': source,
                                       'verified': True, 'attachment_proof': source}
        data.update(identity=candidate.get('identity') or {}, mode=candidate.get('mode', 'unknown'),
                    usb_link_speed=_link_speed(candidate),
                    chip=candidate.get('chip', ''), profile=profile,
                    inspection=candidate.get('inspection'), modes=candidate.get('modes') or [],
                    supported=candidate.get('supported') is True and profile is not None,
                    reason=str(candidate.get('reason') or '')[:512],
                    diagnostic=_diagnostic(candidate.get('diagnostic')))
        data['preparable'] = bool(candidate.get('preparable') or candidate.get('can_prepare_from_image'))
        if 'usb_address' not in data['device']:
            data.update(supported=False, reason='USB connection generation is unavailable; reconnect and detect again')
        if link is None:
            data.pop('uart_link', None)
        else:
            data['uart_link'] = link
            if link['state'] == 'pending-bind':
                pending_bind = (console, serial, link['connection_id'])
        named = serial or (link or {}).get('state') == 'linked' and link.get('serial')
        data['label'] = ((self.store.get(named) or {}).get('label') if named else None) or (
            str(data['identity'].get('product') or data.get('chip') or 'USB') + ' · ' + data['endpoint'])
        row.update(serial=serial or None, document=data, seen=time.time())
        self._save(row)
        return row, pending_bind

    @staticmethod
    def _link_document(echoed, usb_serial):
        """Classify one link nonce's console echoes; only a unique echo is evidence."""
        if not echoed:
            return None, None
        if len(echoed) > 1:
            return {'state': 'ambiguous', 'consoles': len(echoed), 'seen': time.time()}, None
        console = echoed[0]
        uart = console.serial or ''
        link = {'connection_id': console.connection_id, 'by_path': console.by_path,
                'serial': uart, 'seen': time.time()}
        if usb_serial and uart and uart != usb_serial:
            link.update(state='mismatch', usb_serial=usb_serial)
        elif usb_serial and not uart:
            link.update(state='pending-bind', serial=usb_serial)
        else:
            link['state'] = 'linked' if (uart or usb_serial) else 'paired'
            link['serial'] = uart or usb_serial
        return link, console

    def _bind_console(self, row, console, serial, connection_id):
        """Bind a linked, unidentified console after discovery locks are released."""
        try:
            self.manager.bind_linked_console(console, serial, connection_id)
            state, reason = 'linked', ''
        except (IdentityError, OSError) as error:
            state, reason = 'bind-failed', str(error)[:256]
        with self.lock:
            try:
                current = self.get(row['id'], row['generation'], require_present=False)
            except TaskError:
                return
            link = current['document'].get('uart_link') or {}
            if link.get('connection_id') != connection_id:
                return
            link.update(state=state, serial=serial)
            if reason:
                link['reason'] = reason
            else:
                link.pop('reason', None)
                current['document']['label'] = (self.store.get(serial) or {}).get('label') or current['document'].get('label')
            current['document']['uart_link'] = link
            self._save(current)
            row.update(document=current['document'])

    def _linked_console(self, link):
        connection_id = (link or {}).get('connection_id')
        if not connection_id:
            return None
        with self.manager.lock:
            return next((device for device in self.manager.devices.values()
                         if device.connection_id == connection_id and device.present), None)

    def accept_prepared_target(self, target_id, initial_generation, final_device, task_id, attempt_id,
                               expected_serial='', board_serial=''):
        """Record one engine-verified mode transition owned by the active task.

        Ordinary discovery still changes generations on attachment changes;
        this method supplies the task with its explicitly approved final one.
        """
        selector = _selector(final_device)
        if 'usb_address' not in selector:
            raise TaskError('prepared USB connection generation is unavailable', 409)
        with self.lock:
            original = self.get(target_id, require_present=False)['document']['device']
            # A SuperSpeed link moves the RAM U-Boot to the USB 3 side of the
            # same connector. The executor followed it only by the board serial
            # the FSBL stage reported; the task also holds the new address.
            relocated = selector['port_path'] != original['port_path']
            # SuperSpeed RAM U-Boot has no USB serial; the executor matched its
            # EEPROM serial with the one the FSBL stage reported.
            if relocated and (not board_serial or expected_serial and board_serial != expected_serial
                              or selector.get('usb_serial') and selector['usb_serial'] != board_serial):
                raise TaskError('prepared loader moved to another USB address without the board serial', 409)
            moved_resource = 'flash-usb:local:' + '.'.join(map(str, selector['port_path']))
            with self.store.lock:
                task = self.store.db.execute('SELECT state FROM tasks WHERE id=?', (task_id,)).fetchone()
                snapshot = self.store.db.execute('SELECT generation FROM task_flash_targets '
                    'WHERE task_id=? AND target_id=?', (task_id, target_id)).fetchone()
                details = self.store.db.execute('SELECT document FROM flash_details WHERE task_id=?',
                                                (task_id,)).fetchone()
                needed = ['flash-target:' + target_id,
                          'flash-usb:local:' + '.'.join(map(str, original['port_path']))]
                holds = self.store.db.execute('SELECT resource,task_id,state FROM flash_resource_holds '
                    'WHERE resource IN (?,?)', needed).fetchall()
                if (relocated and task is not None and task['state'] == 'running' and len(holds) == len(needed)
                        and all(value['task_id'] == task_id and value['state'] == 'active' for value in holds)):
                    with self.store.db:
                        taken = self.store.db.execute('SELECT task_id FROM flash_resource_holds WHERE resource=?',
                                                      (moved_resource,)).fetchone()
                        if taken is not None and taken['task_id'] != task_id:
                            raise TaskError('the USB address the loader moved to belongs to another task', 409)
                        if taken is None:
                            self.store.db.execute('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                                                  (moved_resource, task_id, 'active', time.time()))
            if (task is None or task['state'] != 'running' or snapshot is None
                    or snapshot['generation'] != initial_generation or details is None
                    or json.loads(details['document']).get('attempt_id') != attempt_id
                    or len(holds) != len(needed) or any(value['task_id'] != task_id or value['state'] != 'active'
                                                     for value in holds)):
                raise TaskError('USB transition does not belong to the active flashing attempt', 409)
            # The engine-verified transition keeps the same board, so its console
            # pairing survives the loader's USB re-enumeration.
            link = self.get(target_id, require_present=False)['document'].get('uart_link')
            if relocated:
                # Keep this target: refresh matches rows by endpoint.
                row = self.get(target_id, require_present=False)
                endpoint = '.'.join(map(str, selector['port_path']))
                with self.store.lock, self.store.db:
                    used = {value['target_id'] for value in
                            self.store.db.execute('SELECT target_id FROM task_flash_targets').fetchall()}
                    for other in self._rows():
                        data = json.loads(other['document'])
                        if other['id'] == target_id or data.get('endpoint') != endpoint or data.get('superseded_by'):
                            continue
                        if maintenance_for(self.manager).target_holds(other['id']):
                            raise TaskError('the previous USB target is reserved by another task', 423)
                        if other['id'] in used:
                            # Keep historical task references, but remove the old
                            # target from future discovery at this physical path.
                            data['superseded_by'] = target_id
                            self.store.db.execute('UPDATE flash_targets SET present=0,document=? WHERE id=?',
                                                  (_encoded(data), other['id']))
                        else:
                            self.store.db.execute('DELETE FROM flash_targets WHERE id=?', (other['id'],))
                row['document'].update(endpoint=endpoint, device=selector,
                                       fingerprint=hashlib.sha256(_encoded(selector).encode()).hexdigest())
                self._save(row)
            self.refresh()
            row = self.get(target_id, require_present=False)
            data = row['document']
            if link:
                data['uart_link'] = link
            if selector != data['device'] or not row['present']:
                raise TaskError('prepared USB target changed before its transition was recorded', 409)
            # A fresh USB-only board has no registry row yet. Its verified
            # identity is registered by accept_eeprom_identity, once that
            # method has checked conflicts and the board lease.
            known_serial = expected_serial if expected_serial and self.store.get(expected_serial) else None
            row.update(generation=secrets.token_hex(12), serial=known_serial, present=True, seen=time.time())
            data.update(device=selector, fingerprint=hashlib.sha256(_encoded(selector).encode()).hexdigest(),
                        mode='loader', supported=False, preparable=False,
                        reason='task prepared this loader; detect again after the task finishes')
            row['document'] = data
            self._save(row)
            return row['generation']

    def accept_eeprom_identity(self, target_id, generation, identity, task_id, attempt_id):
        """Associate a checked RAM identity while extending the same board lease.

        Original request/artifact scopes stay immutable. The resolved serial is
        additional task visibility, never an inferred USB descriptor identity.
        """
        serial = identity.get('serialno') if isinstance(identity, dict) and identity.get('eeprom-serial') == identity.get('serialno') else ''
        if not serial:
            return ''
        if not _strong_serial({'serial': serial, 'serial_source': 'eeprom',
                'strong_serial': True, 'identity': identity}):
            raise TaskError('invalid EEPROM board identity', 409)
        maintenance = maintenance_for(self.manager)
        with maintenance._lock, self.lock:
            row = self.get(target_id, generation)
            with self.store.lock:
                task = self.store.db.execute('SELECT state,actor,client_id FROM tasks WHERE id=?', (task_id,)).fetchone()
                details = self.store.db.execute('SELECT document FROM flash_details WHERE task_id=?', (task_id,)).fetchone()
            holds = maintenance.target_holds(target_id)
            if (task is None or task['state'] != 'running' or details is None
                    or json.loads(details['document']).get('attempt_id') != attempt_id
                    or not holds or any(h['task_id'] != task_id or h['state'] != 'active' for h in holds)):
                raise TaskError('EEPROM identity does not belong to the active flash task', 409)
            if row.get('serial') and row['serial'] != serial:
                raise TaskError('EEPROM board identity differs from the selected board', 409)
            if self.store.has_conflict(serial) or any(other['id'] != target_id and other['present']
                    and other['serial'] == serial for other in self._rows()):
                self.store.mark_conflict(serial)
                raise TaskError('conflicting EEPROM board identity', 409)
            record = self.store.get(serial)
            if record is None:
                record = self.store.bind({'serial': serial, 'serial_source': 'eeprom',
                    'identity_status': 'confirmed', 'hostname': identity.get('product', '')}, '', '')
            with self.manager.lock:
                if serial not in self.manager.boards:
                    self.manager.boards[serial] = Board(record)
            board_holds = maintenance.holds(serial)
            if not board_holds:
                maintenance.reserve(serial, task_id, actor=task['actor'], client_id=task['client_id'])
            elif any(h['task_id'] != task_id or h['state'] != 'active' for h in board_holds):
                raise TaskError('identified board is reserved by another task', 423)
            with self.store.lock, self.store.db:
                self.store.db.execute('INSERT OR IGNORE INTO task_board_targets VALUES(?,?)', (task_id, serial))
            row['serial'] = serial
            row['document']['identity'] = dict(identity)
            row['document']['label'] = record.get('label') or serial
            link = row['document'].get('uart_link') or {}
            console = None
            if link.get('state') == 'paired':
                console = self._linked_console(link)
                if console is None:
                    row['document'].pop('uart_link', None)
                elif console.serial:
                    link.update(state='linked' if console.serial == serial else 'mismatch',
                                serial=console.serial, usb_serial=serial)
                    console = None
            elif link.get('state') == 'linked' and link.get('serial') != serial:
                link.update(state='mismatch', usb_serial=serial)
            self._save(row)
        if console is not None:
            # The RAM loader supplied the identity this paired console lacked.
            self._bind_console(row, console, serial, link['connection_id'])
        self.manager.refresh_flash_presence()
        return serial
