"""Device discovery, collector ownership and persistent identity binding."""
import errno
from contextlib import ExitStack, contextmanager
import json
import logging
import os
import secrets
import select
import stat
import sys
try:
    import termios
except ImportError:
    termios = None
import threading
import time

from .archive import finish_staged, stage_logs
from .config import BASE, BY_PATH, LOG_ROOT
from .device import Device
from .handoff import Handoff, valid_entry
from .esphome_detection import linux_candidate
from .identity import eeprom_serial, hardware_serial, select_identity
from .storage import (CONFIRMED_IDENTITY_SOURCES, IdentityConfirmationRequired, IdentityError, IdentityMismatch,
                      archive_component, validate_conflict_reason)
from .transport import open_serial
from .boot_marker import marker_serial
from .profiles import ProfileBook
from .port_aliases import PortAliases
from .models import Board
from .session_base import relocate_session_logs
from .maintenance import LogMaintenance, MaintenancePolicy
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskManager, TaskError
from .transfer_artifacts import TransferArtifacts
from .hardware import HardwareBook
from .board_control import BmcTarget
from .serial_relay import is_reserved
from . import uart_native


@contextmanager
def _archive_rollback():
    with ExitStack() as rollback:
        try:
            yield rollback
        except RegistryOutcomeUnknown:
            # The registry may already have committed. Keep both locations
            # until its authoritative result is known. Never replay the bind.
            rollback.pop_all()
            raise


class _HandoffExpired(Exception):
    """Only raised before an attachment write is dispatched."""


def _source_attachment_plan(observations):
    plan = {}
    for row in observations:
        old, found = row['existing'], row['found']
        retire = old is not None and old != found
        if found is None:
            action = 'none'
        elif old is None:
            action = 'create'
        else:
            action = 'replace' if retire or row['stopped'] else 'reuse'
        plan[row['key']] = (retire, action)
    return plan


def _source_archive_choice(evidence):
    if not evidence['armed']:
        if evidence['previous_record'] and not evidence['previous_busy'] and not evidence['previous_conflict']:
            return 'previous'
        if evidence['registry_available'] and evidence['handoff_matches']:
            return 'handoff'
    return 'unidentified'


def port_history_alias(port):
    """Return the current alias of a port as a snapshot for its history row.

    The alias only annotates the history. A damaged or unreadable alias file
    must never block an identity binding or a USB probe, so a failure gives ''.
    """
    try:
        alias = PortAliases(BASE).mapping().get(port, '')
    except (OSError, ValueError):
        return ''
    # The Go request limit is 32 bytes; the alias file limits 32
    # characters. Never let a wide alias fail the identity binding.
    return alias if len(alias.encode('utf-8')) <= 32 else ''


class Manager:
    """设备发现 + 每个实际 tty 一个采集线程;旧线程退出后才转移所有权。"""

    def __init__(self, store=None, handoff=None, profiles=None, artifact_dir=None, hardware=None, *,
                 registry_owner=None):
        if registry_owner is not None and (store is not None or not registry_owner.supports_board):
            raise ValueError('the native board registry requires exclusive ownership')
        self.hardware = hardware if hardware is not None else HardwareBook.from_env()
        from .control_slots import ControlSlots
        self.control_slots = ControlSlots(self)
        self.profiles = profiles if profiles is not None else ProfileBook.from_env()
        self.maintenance = LogMaintenance(MaintenancePolicy.from_env())
        self.store = store
        self.tasks = (TaskManager(store, registry_owner=registry_owner)
                      if store is not None or registry_owner is not None else None)
        self.board_registry = store
        self.terminal_registry = None
        if registry_owner is not None:
            from .native_board_catalogue import NativeBoardCatalogue
            from .native_terminal_journal import NativeTerminalJournal
            self.board_registry = NativeBoardCatalogue(registry_owner)
            self.terminal_registry = NativeTerminalJournal(registry_owner)
        self.artifacts = None
        if store is not None and (artifact_dir is not None or store.path != ':memory:'):
            directory = artifact_dir if artifact_dir is not None else os.path.join(
                os.path.dirname(os.path.abspath(store.path)), 'transfers')
            self.artifacts = TransferArtifacts(store, directory)
        elif registry_owner is not None:
            directory = artifact_dir if artifact_dir is not None else registry_owner.transfer_directory
            self.artifacts = TransferArtifacts(None, directory, registry_owner=registry_owner)
        if self.artifacts is not None:
            self.artifacts.recover()
        self.artifacts_checked = 0.0
        self.devices = {}                 # physical by-path -> current connection
        self.boards = {}                  # immutable serial -> persistent Board
        self.lock = threading.RLock()
        self.flash_discovery_lock = threading.RLock()
        from .board_cases import AdbDiscoveryScans
        from .board_usage import BoardUsageSampler
        from .usb_topology import AdbWiringDiscovery
        self.adb_discovery = AdbDiscoveryScans()
        self.adb_wiring_discovery = AdbWiringDiscovery()
        self.board_usage = BoardUsageSampler(self.board_registry)
        self.scan_lock = threading.Lock()
        self.stopping = threading.Event()
        self.management_status = {}
        self._management_polling = set()
        self.armed_paths = {}
        self._flash_presence = {}
        if registry_owner is not None:
            records, self.adb_usb_paths = self.board_registry.snapshot()
        else:
            records = store.boards() if store is not None else ()
            self.adb_usb_paths = store.adb_usb_paths() if store is not None else {}
        from .console_link import ConsoleLinks
        self.console_links = ConsoleLinks()
        for record in records:
            self.boards[record['serial']] = Board(record)
        self.handoff_candidates = {}
        self._handoff_window = handoff if isinstance(handoff, Handoff) else None
        if self._handoff_window:
            if not handoff.fresh:
                for entry in handoff.connections:
                    self.handoff_candidates.setdefault(entry['by_path'], {})[entry['serial']] = handoff.created
            handoff = handoff.connections if handoff.fresh else []
        self.handoff = {entry['by_path']: entry for entry in handoff or [] if valid_entry(entry)}
        from .desktop import DesktopSessions
        self.desktop = DesktopSessions(self)

    def port_candidate(self, device):
        """Display-only history. Never feed this into attachment selection."""
        if self.tasks and self.tasks.identification_busy(device.connection_id):
            return None
        with self.lock:
            path = device.by_path
            if (not path or self.devices.get(path) is not device or device.serial or device.fd is None
                    or not device.present or device.controller_role
                    or device._controller_running
                    or (device._controller_candidate is not None and not device._controller_input_attempted
                        and time.monotonic() < device._controller_probe_until)
                    or device.probing or device.operation_lock.locked() or device.auto_identify
                    or self.armed_paths.get(path, 0) >= time.monotonic()):
                return None
            previous = self.handoff_candidates.get(path, {})
            rows = []
            for serial, board in self.boards.items():
                if board.connection and board.connection.present:
                    continue
                record = board.record
                seen = previous.get(serial)
                if record['last_path'] == path and (seen is None or record['last_seen'] > seen):
                    source, seen = 'last-path', record['last_seen']
                elif seen is not None:
                    source = 'handoff'
                else:
                    continue
                rows.append(dict(serial=serial, label=board.label, hostname=record['info'].get('hostname', ''),
                                 source=source, observed_at=seen))
            if rows:
                rows.sort(key=lambda row: (-row['observed_at'], row['serial']))
                return dict(rows[0], ambiguous=len(rows) > 1, others=rows[1:])

    def all_devices(self):
        with self.lock:
            known = [self._board_view(board) for board in self.boards.values()]
            for device in known:
                presence = self._flash_presence.get(device.serial, {})
                recent = 0 <= time.time() - presence.get('seen', 0) <= 15
                device.flash_connected = recent and bool(presence.get('connected'))
                device.flash_mode = presence.get('mode', '')
                device.flash_last_seen = presence.get('seen', 0)
                device.flash_serial_evidence = presence.get('serial_evidence')
                device.flash_wiring = presence.get('wiring', {})
                if not recent and device.flash_wiring.get('state') == 'verified':
                    device.flash_wiring = dict(device.flash_wiring, state='last_verified')
                    for key in ('speed_mbps', 'windows_selector', 'connection_id'):
                        device.flash_wiring.pop(key, None)
            pending = [d for d in self.devices.values() if not d.serial and d.present]
            return known + pending

    def remember_adb_usb_path(self, serial, path):
        with self.lock:
            if self.adb_usb_paths.get(serial) != path:
                self.board_registry.record_adb_path(serial, path)
                self.adb_usb_paths[serial] = path

    def refresh_management_targets(self):
        """Probe a bounded set asynchronously so a BMC outage cannot stall UART discovery."""
        targets = getattr(self.hardware, 'management_targets', {})
        with self.lock:
            for serial in set(self.management_status) - targets.keys():
                del self.management_status[serial]
            available = 4 - len(self._management_polling)
            due = sorted((self.management_status.get(serial, {}).get('checked_at', 0), serial)
                         for serial in targets if serial not in self._management_polling)
            for checked, serial in due[:available]:
                if time.time() - checked < 30:
                    break
                self._management_polling.add(serial)
                threading.Thread(target=self._poll_management_target, args=(serial, targets[serial]),
                                 name='decklab-management', daemon=True).start()

    def _poll_management_target(self, serial, target):
        def check():
            if self.stopping.is_set():
                raise TaskError('collector stopping', 503)
        bmc = isinstance(target, BmcTarget)
        try:
            try:
                status = target.inspect(check)
            except TaskError as error:
                failed = {'reachable': False, 'checked_at': time.time(), 'error': str(error)}
                if bmc:
                    status = {'provider': 'bmc', 'identity_verified': False, 'availability': 'unknown', **failed}
                else:
                    status = {'provider': 'redfish', 'system_uuid': target.system_uuid,
                              'resource_id': target.resource_id, 'power_state': 'Unknown', 'actions': [], **failed}
            with self.lock:
                if self.stopping.is_set() or self.hardware.management_targets.get(serial) != target:
                    return
                if bmc:
                    if target.expected_serial and status['identity_verified']:
                        try:
                            self._register_observed_bmc(serial, target)
                        except (IdentityError, TaskError):
                            status.update(identity_verified=False, availability='unknown',
                                          error='configured BMC module could not be associated with the registered board')
                    self.management_status[serial] = status
                    return
                board = self.boards.get(serial)
                if board and board.record['info'].get('serial_source') == 'redfish' and (
                        board.record['info'].get('management_id') != target.resource_id):
                    status.update(reachable=False, actions=[], power_state='Unknown',
                                  error='configured Redfish system no longer matches the registered board')
                if status['reachable'] and self.board_registry is not None and board is None:
                    info = {'serial': serial, 'serial_source': 'redfish', 'identity_status': 'confirmed',
                            'management_id': target.resource_id}
                    record = self.board_registry.bind(info, '', '')
                    self.boards[serial] = Board(record)
                self.management_status[serial] = status
        finally:
            with self.lock:
                self._management_polling.discard(serial)

    def management_diagnostics(self):
        with self.lock:
            return [(serial, 'bmc' if isinstance(target, BmcTarget) else 'redfish',
                     dict(self.management_status.get(serial, {})))
                    for serial, target in sorted(self.hardware.management_targets.items())]

    def _register_observed_bmc(self, serial, target):
        registry = self.board_registry
        if registry is None:
            return
        # The provider can retain the last reported serial when its agent is offline.
        info = {'serial': serial, 'serial_source': 'bmc', 'identity_status': 'provisional',
                'management_id': target.resource_id, 'hostname': target.board}
        record = registry.register_observed_bmc(info)
        management_id = record['info'].get('management_id')
        if management_id and management_id != info['management_id']:
            raise IdentityError('configured BMC module does not match the registered board')
        if serial not in self.boards:
            self.boards[serial] = Board(record)

    def refresh_flash_presence(self):
        """Cache recent USB observations without changing UART connection state."""
        registry_owner = getattr(getattr(self, 'tasks', None), 'registry_owner', None)
        if self.store is None:
            if registry_owner is None:
                return
            rows = registry_owner.flash_observation('presence')
            conflicts = set()
        else:
            with self.store.lock:
                rows = self.store.db.execute('SELECT serial,generation,document,seen,present FROM flash_targets').fetchall()
                conflicts = {row['serial'] for row in self.store.db.execute('SELECT serial FROM identity_conflicts')}
        presence = {}
        ambiguous = set()
        now = time.time()
        from .usb_topology import flash_usb_path, usb_device
        from .flash_discovery import observed_mode, serial_evidence
        for row in rows:
            document = row['document'] if registry_owner is not None else json.loads(row['document'])
            # A console echo of this attachment's link nonce names the board too.
            link = document.get('uart_link') or {}
            serial = row['serial'] or (link.get('serial') if link.get('state') == 'linked' else None)
            if (not serial or serial in conflicts or document.get('superseded_by')
                    or link.get('state') in ('mismatch', 'ambiguous')):
                continue
            connected = bool(row['present'] and now - row['seen'] <= 15)
            verified = connected
            selector = document.get('device') or {}
            path = flash_usb_path(selector)
            physical = usb_device(path) if connected and path and sys.platform == 'linux' else {}
            if connected and path and sys.platform == 'linux':
                # A rediscovered address is a different USB enumeration, even at the same port.
                if not physical or any(selector.get(key, value) != value for key, value in
                        zip(('usb_address', 'vendor_id', 'product_id'), physical['generation'][1:])):
                    verified = False
            mode = observed_mode(document)
            wiring = {'state': 'verified' if verified else 'last_verified', 'path': path,
                      'mode': mode, 'seen': row['seen']}
            if verified and physical:
                wiring['speed_mbps'] = physical['speed_mbps']
            elif verified and sys.platform == 'win32' and path:
                wiring['windows_selector'] = selector
            if verified and not row['serial']:
                wiring['connection_id'] = link.get('connection_id', '')
            old = presence.get(serial)
            old_verified = bool(old and old['wiring']['state'] == 'verified')
            if verified and old_verified:
                ambiguous.add(serial)
            if old is None or (verified, row['seen']) > (old_verified, old['seen']):
                presence[serial] = {'connected': connected,
                    'mode': mode, 'endpoint': document.get('endpoint', ''),
                    'seen': row['seen'], 'wiring': wiring,
                    'serial_evidence': serial_evidence(row, document, current=verified)}
        for serial in ambiguous:
            presence[serial]['wiring'] = {'state': 'ambiguous'}
            presence[serial].pop('serial_evidence', None)
        with self.lock:
            self._flash_presence = presence

    def _board_view(self, board):
        if board.connection is not None:
            return board.connection
        if board.history is None:
            board.history = Device('', '', self, board=board)
        return board.history

    def resolve(self, key):
        with self.lock:
            return next((d for d in self.all_devices() if d.key == key), None)

    def _select_identity(self, device, info, resolved_serial=''):
        def conflicted(serial):
            return serial != resolved_serial and self.board_registry.has_conflict(serial)

        provisioned = eeprom_serial(info)
        marker_record = self.board_registry.get(marker_serial(info))
        known_marker = bool(marker_record and marker_record['info'].get('serial_source') == 'boot-marker')
        # A copied /boot must not redirect an already known hardware identity into another archive.
        if known_marker:
            for candidate in (str(info.get('serial') or '').strip(), hardware_serial(info)):
                if (candidate != marker_record['serial'] and not conflicted(candidate)
                        and self.board_registry.get(candidate)):
                    raise IdentityError('/boot 标记与已有硬件档案冲突，可能复制了其他板子的标记文件')
        return select_identity(info,
            conflicted=conflicted(str(info.get('serial') or '').strip()),
            known_soc=self.board_registry.get(hardware_serial(info)) is not None,
            known_marker=known_marker,
            soc_conflicted=conflicted(hardware_serial(info)),
            eeprom_conflicted=conflicted(provisioned))

    def _other_identity_online(self, device, serial):
        connections = list(self.devices.values()) + [board.connection for board in self.boards.values()]
        return any(other is not None and other is not device and other.present
                   and (other.serial == serial or not other.serial
                        and (other.reported_serial == serial
                             or getattr(other, 'identity_candidate_serial', '') == serial))
                   for other in connections)

    def _association_offer(self, device, info):
        """Offer only an existing conflicted archive, never guess another serial."""
        serial = eeprom_serial(info) or str(info.get('serial') or '').strip()
        record = self.board_registry.get(serial)
        if (device.serial or not record or not self.board_registry.has_conflict(serial)
                or not device.present or device.stop.is_set()):
            return None
        device.identity_candidate_serial = serial
        if self._other_identity_online(device, serial):
            return None
        try:
            if self._select_identity(device, info, serial)['serial'] != serial:
                return None
        except IdentityError:
            return None
        detected = self.board_registry.conflict_detected(serial)
        if detected is None:
            return None
        offer = {'nonce': secrets.token_hex(24), 'serial': serial, 'label': record['label'],
                 'hostname': record['info'].get('hostname', ''), 'last_seen': record['last_seen'],
                 'last_dev': record['last_dev'], 'last_path': record['last_path'],
                 'detected_at': detected, 'expires_at': time.time() + 600,
                 'connection_id': device.connection_id}
        device.identity_association = {'offer': offer,
                                      'record': json.dumps(record, sort_keys=True)}
        return dict(offer)

    def check_association_offer(self, device, association, actor):
        if actor != 'web':
            raise IdentityError('只有网页操作者可以确认关联历史档案')
        if not isinstance(association, dict) or set(association) != {'nonce', 'serial', 'reason'}:
            raise IdentityError('无效的档案关联确认')
        reason = validate_conflict_reason(association.get('reason'))
        state = getattr(device, 'identity_association', None)
        offer = state and state['offer']
        if (not offer or association.get('nonce') != offer['nonce']
                or association.get('serial') != offer['serial']
                or time.time() >= offer['expires_at'] or device.serial
                or device.connection_id != offer['connection_id']
                or not device.present or device.stop.is_set()
                or self.devices.get(device.by_path) is not device):
            raise IdentityError('档案关联确认已失效，请重新识别')
        serial = offer['serial']
        if json.dumps(self.board_registry.get(serial), sort_keys=True) != state['record']:
            raise IdentityError('历史档案已变化，请重新识别并确认')
        detected = self.board_registry.conflict_detected(serial)
        if detected != offer['detected_at']:
            raise IdentityError('冲突记录已变化，请重新识别并确认')
        if self._other_identity_online(device, serial):
            raise IdentityError('同一序列号仍在另一个串口在线，拒绝关联历史档案')
        return offer, reason

    def _confirm_association(self, device, info, association, actor):
        offer, reason = self.check_association_offer(device, association, actor)
        serial = offer['serial']
        if self._select_identity(device, info, serial)['serial'] != serial:
            raise IdentityError('重新读取的序列号已变化，请重新识别并确认')
        return {'serial': serial, 'reason': reason, 'actor': actor,
                'detected_at': offer['detected_at']}

    def identify(self, device, info, association=None, actor='web', *, identify_task=None):
        with self.lock:
            provisioned = eeprom_serial(info)
            resolution = self._confirm_association(device, info, association, actor) if association is not None else None
            try:
                selected = self._select_identity(device, info, resolution['serial'] if resolution else '')
            except IdentityError as error:
                offer = self._association_offer(device, info) if association is None else None
                if offer:
                    raise IdentityConfirmationRequired('该序列号已确认不唯一，请核实后确认关联原档案', offer) from error
                raise
            serial = selected['serial']
            if identify_task is not None and device.serial and device.serial != serial:
                raise IdentityMismatch('当前串口返回的身份与已登记板卡不符，请核对接线')
            established = self.board_registry.get(serial)
            if (established and established['info'].get('identity_status') == 'confirmed'
                    and selected.get('serial_source') in ('device-tree', 'soc-sysfs', 'boot-marker')):
                # A weaker kernel interface must not revoke identity proof recorded
                # earlier through EEPROM, U-Boot provenance or explicit verification.
                selected['serial_source'] = established['info'].get('serial_source')
                selected['identity_status'] = 'confirmed'
            promotion_record = None
            if provisioned:
                aliases = (str(info.get('serial') or '').strip(), hardware_serial(info), marker_serial(info))
                for alias in aliases:
                    alias_record = self.board_registry.get(alias) if alias and alias != serial else None
                    if (alias_record and alias_record['info'].get('identity_status') == 'provisional'
                            and not self.board_registry.get(serial)):
                        # A matching software marker on the same physical attachment is enough
                        # to promote the archive written before EEPROM provisioning.  Other
                        # aliases remain manual: firmware/SoC values can be duplicated or change.
                        safe_marker = (alias == marker_serial(info)
                            and alias_record['info'].get('serial_source') == 'boot-marker'
                            and alias_record.get('last_path') == device.by_path)
                        if safe_marker and (promotion_record is None
                                            or promotion_record['serial'] == alias):
                            promotion_record = alias_record
                        else:
                            raise IdentityError('已发现正式 EEPROM 编号 %s，但该板仍有候选档案 %s；'
                                                '请停服务后用 correct-serial 迁移' % (serial, alias))
            previous_board = self.boards.get(serial)
            device.identity_candidate_serial = serial
            previous = previous_board.connection if previous_board else None
            if previous is not None and previous is not device and previous.present:
                self.board_registry.mark_conflict(serial)
                raise IdentityError('同一序列号已在另一个串口在线，拒绝合并设备')
            if self.board_registry.has_conflict(serial) and device.serial != serial and resolution is None:
                offer = self._association_offer(device, info)
                if offer:
                    raise IdentityConfirmationRequired('该序列号已确认不唯一，请核实后确认关联原档案', offer)
                raise IdentityError('该序列号已确认不唯一；排除重复并核实档案归属后，'
                                    '请管理员用 resolve-conflict 解除冲突')
            if device.serial and device.serial != serial:
                raise IdentityError('当前连接的序列号改变，请重新连接后识别')
            if identify_task is not None and promotion_record is not None:
                raise IdentityError('当前探测涉及旧身份合并，请先核实历史档案')
            board, pairing = self._bind_identity_archive(device, selected, previous_board, promotion_record, resolution,
                                                         identify_task=identify_task)
            if promotion_record:
                self.boards.pop(promotion_record['serial'], None)
            self.boards[serial] = board
            self.armed_paths.pop(device.by_path, None)
            device.auto_identify = False
            device.identity_association = None
            device.identity_candidate_serial = ''
            info.update(selected)
            if identify_task is not None and pairing is not None:
                saved = self.control_slots.close_paired_slot(pairing, serial, task_id=identify_task)
                if saved is not None:
                    self._record_slot_binding(identify_task, saved)
            if identify_task is None:
                self.board_registry.record_identification(serial, 'identified', device.by_path)

    def _record_slot_binding(self, task_id, receipt):
        """Keep the slot-save outcome in the running identification receipt."""
        owner = getattr(getattr(self, 'tasks', None), 'registry_owner', None)
        if owner is None:
            return
        try:
            owner.board_state(task_id, 'slot-binding', identify=True, result={'slot_binding': receipt})
        except (TaskError, RegistryUnavailable) as error:
            # The identity binding is already committed; only the receipt hint
            # is lost, so the identification itself still succeeds.
            logging.getLogger(__name__).warning('Task %s could not record its slot save (%s)', task_id, error)

    def _bind_identity_archive(self, device, selected, previous_board, promotion_record, resolution=None, *,
                               slot_task=None, identify_task=None):
        """Commit identity and relocate all live log writers under stable ownership."""
        serial = selected['serial']
        # Port history belongs to the Go registry owner. The Python store has
        # no interval writer, so it must not receive the extra keyword.
        native_registry = getattr(getattr(self, 'tasks', None), 'registry_owner', None) is not None
        alias_option = {}
        if native_registry:
            alias_option['port_alias'] = port_history_alias(device.by_path)
        previous_record = self.board_registry.get(serial)
        promoted_board = self.boards.get(promotion_record['serial']) if promotion_record else None
        pairing = None
        registries = {device._sessions}
        for board in (previous_board, promoted_board):
            if board:
                registries.add(board.sessions)
        # Same ordering as SessionRegistry.transfer_to; SSH creation cannot reserve
        # an old catalog while identity binding switches it to a different board.
        with ExitStack() as ownership:
            for registry in sorted(registries, key=id):
                ownership.enter_context(registry.lock)
            with device.log_lock:
                pending_dir = device.stable_dir()
                target = os.path.join(LOG_ROOT, archive_component(serial, selected.get('serial_source', '')))
                previous_dir = (os.path.join(LOG_ROOT, archive_component(
                    serial, previous_record['info'].get('serial_source', '')))
                    if previous_record else '')
                promotion_dir = (os.path.join(LOG_ROOT, archive_component(
                    promotion_record['serial'], promotion_record['info'].get('serial_source', '')))
                    if promotion_record else '')
                sources = list(dict.fromkeys(path for path in (
                    previous_dir, promotion_dir, pending_dir) if path and path != target))
                target_registry = previous_board.sessions if previous_board else device._sessions
                if (sources or device._sessions is not target_registry) and any(
                        registry.pending for registry in registries):
                    raise IdentityError('终端会话正在建立，稍后再迁移身份档案')
                ids = []
                for registry in registries:
                    ids.extend(registry.sessions)
                if len(ids) != len(set(ids)):
                    raise IdentityError('SSH session ID collision; refusing identity migration')
                sessions = [session for registry in registries for session in registry.sessions.values()]
                device.close_log()
                with relocate_session_logs(sessions, target) as relocation, _archive_rollback() as rollback:
                    staged = []
                    if previous_dir and previous_dir != target:
                        staged += stage_logs(previous_dir, target, rollback=rollback)
                    if promotion_dir and promotion_dir not in (target, previous_dir):
                        staged += stage_logs(promotion_dir, target, rollback=rollback)
                    if pending_dir not in (target, previous_dir, promotion_dir):
                        staged += stage_logs(pending_dir, target,
                                             'serial-' + device.connection_id + '-', rollback=rollback)
                    if promotion_record:
                        record = self.board_registry.promote_eeprom_identity(
                            promotion_record['serial'], selected, device.by_path, device.dev,
                            connection_id=device.connection_id, **alias_option)
                    elif slot_task is not None:
                        record = self.board_registry.bind_slot_control(
                            selected, device.by_path, device.dev, device.connection_id, slot_task,
                            **alias_option)
                    elif identify_task is not None:
                        bind_options = {'conflict_resolution': resolution} if resolution is not None else {}
                        record, pairing = self.board_registry.bind_uart_identify(
                            selected, device.by_path, device.dev, device.connection_id, identify_task,
                            **alias_option, **bind_options)
                    else:
                        bind_options = {'connection_id': device.connection_id}
                        if resolution is not None:
                            bind_options['conflict_resolution'] = resolution
                        record = self.board_registry.bind(selected, device.by_path, device.dev,
                                                          **alias_option, **bind_options)
                    rollback.pop_all()
                    relocation.commit(staged)  # Cleanup failure cannot revert committed log ownership.
                    board = previous_board or device.board or Board(record)
                    board.update(record)
                    board.attach(device)
                    if promoted_board is not None and promoted_board is not board:
                        promoted_board.sessions.transfer_to(board.sessions)
                    finish_staged(staged, sources)
                return board, pairing

    def bind_linked_console(self, device, serial, connection_id, *, slot_task=None, registry_bound=False):
        """Bind an unidentified console that echoed this USB board's link nonce.

        The serial itself comes from the USB side (EEPROM or Fastboot); the
        echo only proves both cables reach the same board. An identified
        console is never re-bound here: a different board needs "准备换板".

        registry_bound means the Go registry already bound this connection,
        recorded the identification event and opened the port interval in the
        USB probe transaction, so only the event is skipped here. The board
        record is still written: it moves serial_source from the USB read
        ('fastboot' or 'eeprom') to 'usb-link' unless the source is already
        confirmed, which keeps the record's archive directory equal to the one
        the logs move to, and it stores the console's path and device for the
        port ordering. The connection and the open interval are unchanged.
        """
        with self.lock:
            if not self._echo_console_current(device, connection_id):
                raise IdentityError('串口连接已变化，请重新检测 USB 设备')
            if self.board_registry.has_conflict(serial):
                raise IdentityError('该序列号存在身份冲突，未自动绑定串口')
            previous_board = self.boards.get(serial)
            previous = previous_board.connection if previous_board else None
            if previous is not None and previous is not device and previous.present:
                raise IdentityError('该板已有另一个在线串口，未自动绑定')
            record = self.board_registry.get(serial)
            selected = dict(record['info']) if record else {}
            selected['serial'] = serial
            if not (record and record['info'].get('serial_source') in CONFIRMED_IDENTITY_SOURCES):
                selected.update(serial_source='usb-link', identity_status='confirmed')
            board, _ = self._bind_identity_archive(device, selected, previous_board, None, slot_task=slot_task)
            self.boards[serial] = board
            self.armed_paths.pop(device.by_path, None)
            device.auto_identify = False
            device.identity_association = None
            device.identity_candidate_serial = ''
            device.identity_error = ''
            if slot_task is None and not registry_bound:
                self.board_registry.record_identification(serial, 'identified-usb-link', device.by_path)
            return board

    def apply_batch_rotation(self, device, previous_serial, serial, pending):
        """Attach board B where a batch identification rotated board A out.

        The Go registry already retired A's connection generation and bound
        B to ``pending`` in the bind-slot transaction. Locally the console
        closes A's log and sessions and starts the pending generation before
        B attaches, so A's grants stop resolving through this console even
        when the adapter never re-enumerates. Same steps as a board switch.
        """
        sessions = []
        try:
            with self.lock:
                board = self.boards.get(previous_serial)
                if (board is None or board.connection is not device or device.serial != previous_serial
                        or not device.present or device.stop.is_set() or self.devices.get(device.by_path) is not device):
                    raise IdentityError('串口连接已变化，请重新检测 USB 设备')
                if not device.operation_lock.acquire(blocking=False):
                    raise IdentityError('串口正在使用，换板未在本机生效')
                try:
                    line_ending = self.profiles.resolve('', device.by_path).line_ending
                    with board.sessions.lock, device.log_lock:
                        device.close_log()
                        sessions.extend(board.sessions.sessions.values())
                        board.sessions.sessions.clear()
                        board.detach(device)
                        board.history = None
                        device.detach_identity(pending, line_ending)
                        self.adb_usb_paths.pop(previous_serial, None)
                        self._flash_presence.pop(previous_serial, None)
                        self.handoff.pop(device.by_path, None)
                finally:
                    device.operation_lock.release()
                return self.bind_linked_console(device, serial, pending, registry_bound=True)
        finally:
            for session in sessions:
                session.close()

    def _echo_console_current(self, device, connection_id):
        """Whether the echoing console is still the same present, unidentified attachment."""
        return not (device.serial or device.connection_id != connection_id or not device.present
                    or device.stop.is_set() or self.devices.get(device.by_path) is not device)

    def usb_link_facts(self, serial, connection_id):
        """Collector facts the Go registry needs before it binds a USB echo.

        Only the collector knows which consoles are live. Returns None when the
        echoing console is no longer the same present, unidentified attachment.
        Otherwise returns that console and the sorted connection IDs of present
        consoles already attached to the serial, read from the same state as
        bind_linked_console. Hold self.lock until the registry has answered.
        """
        with self.lock:
            device = next((item for item in self.devices.values() if item.connection_id == connection_id), None)
            if device is None or not self._echo_console_current(device, connection_id):
                return None
            live = {item.connection_id for item in self.devices.values() if item.present and item.serial == serial}
            board = self.boards.get(serial)
            previous = board.connection if board else None
            if previous is not None and previous is not device and previous.present:
                live.add(previous.connection_id)
            return device, sorted(live)

    def rename(self, device, label, connection_id=None, expected_serial=None, *, actor='web'):
        with self.lock:
            if expected_serial is not None and device.serial != expected_serial:
                raise IdentityError('设备身份已变化，请刷新后修改标签')
            if connection_id is not None and device.connection_id != connection_id:
                raise IdentityError('串口连接已变化，请刷新后修改标签')
            native = self.store is None and self.board_registry is not None
            if not device.serial:
                if (expected_serial != '' or connection_id != device.connection_id
                        or not device.present or device.stop.is_set()
                        or self.devices.get(device.by_path) is not device):
                    raise IdentityError('串口连接已变化，请刷新后修改标签')
                if native:
                    previous = device.attachment_label
                    device.attachment_label = self.board_registry.rename_attachment(
                        device.by_path, label, device.connection_id)
                    if previous != device.attachment_label:
                        logging.getLogger(__name__).info('web changed attachment label for %r from %r to %r',
                                                         device.by_path, previous, device.attachment_label)
                else:
                    device.attachment_label = self.store.rename_attachment(device.by_path, label)
                return device.key
            if native:
                board = self.boards.get(device.serial)
                if board is None or self._board_view(board) is not device:
                    raise IdentityError('设备身份已变化，请刷新后修改标签')
                device.record = self.board_registry.rename(
                    device.serial, label, device.connection_id if device.present else None, actor=actor)
            else:
                device.record = self.store.rename(device.serial, label, actor=actor)
            return device.key

    def prepare_switch(self, device, actor='web', *, serial=None, connection_id=None, client_id=''):
        """Detach the board's UART, flash USB and control slot for replacement."""
        owner = getattr(self.tasks, 'registry_owner', None)
        if owner is not None and owner.supports_board:
            return self._prepare_native_switch(owner, device, actor, serial, connection_id, client_id)
        if device.file_transfer.active:
            raise IdentityError('串口文件传输中，请完成或取消后再换板')
        if not device.operation_lock.acquire(blocking=False):
            raise IdentityError('已有控制台操作在进行中，稍后再进入换板模式')
        try:
            from .flash_discovery import FlashDiscovery
            discovery = getattr(self, 'flash_discovery', None) or FlashDiscovery(self, None, ())
            with discovery.lock, self.lock, self.store.lock:
                if self.stopping.is_set():
                    raise IdentityError('采集器正在关闭，请重新打开后准备换板')
                if not device.serial or not device.present:
                    raise IdentityError('只有已识别且在线的设备可以进入换板识别模式')
                if ((serial is not None and serial != device.serial)
                        or (connection_id is not None and connection_id != device.connection_id)):
                    raise IdentityError('板卡或串口连接已变化，请刷新后准备换板')
                old_serial, old_record = device.serial, device.record
                try:
                    targets = discovery.switch_bindings(old_serial, device.connection_id)
                    self.control_slots.unbind(old_serial)
                    discovery.clear_switch_bindings(old_serial, targets)
                except (ValueError, TaskError) as error:
                    raise IdentityError(str(error)) from None
                for sid in list(device.ssh_sessions):
                    device.close_session(sid)
                with device.log_lock:
                    device.close_log()
                    old_record['last_seen'] = self.store.touch(old_serial)
                    self.boards[old_serial].detach(device)
                    self.boards[old_serial].history = None
                    self.store.event(old_serial, actor, 'switch-armed', device.by_path)
                    device.detach_identity()
                self.refresh_flash_presence()
                deadline = time.monotonic() + 15 * 60
                self.armed_paths[device.by_path] = deadline
                device.auto_identify = True
                device.auto_identify_until = deadline
                return device.key
        finally:
            device.operation_lock.release()

    def _prepare_native_switch(self, owner, device, actor, serial, connection_id, client_id):
        from contextlib import nullcontext
        from .board_maintenance import check_local_attachment
        if actor != 'web':
            raise TaskError('只有主访问身份可以准备换板', 403)
        if not serial or not connection_id:
            raise TaskError('请选择当前板号和串口连接', 409)
        check_local_attachment(self, serial, actor, client_id)
        if not device.operation_lock.acquire(blocking=False):
            raise TaskError('已有控制台操作在进行中，稍后再进入换板模式', 423)
        sessions = []
        try:
            discovery = getattr(self, 'flash_discovery', None)
            with (discovery.lock if discovery else nullcontext()), self.lock, self.control_slots.lock:
                if self.stopping.is_set():
                    raise TaskError('采集器正在关闭，请重新打开后准备换板', 409)
                board = self.boards.get(serial)
                if (board is None or board.connection is not device or not device.present or device.stop.is_set()
                        or device.serial != serial or device.connection_id != connection_id
                        or self.devices.get(device.by_path) is not device):
                    raise TaskError('板卡身份或连接已变化，请重新打开', 409)
                if device.file_transfer.active or serial in self.control_slots.in_use:
                    raise TaskError('板卡还有操作进行中，请结束后再换板', 423)
                deadline = time.monotonic() + 15 * 60
                pending = secrets.token_hex(12)
                line_ending = self.profiles.resolve('', device.by_path).line_ending
                fields = {'serial': serial, 'path': device.by_path, 'connection_id': connection_id,
                          'pending_connection_id': pending}

                def clear_control():
                    return self.control_slots.unbind(serial, restore_on_rejection=True)

                def apply(saved):
                    device.close_log()
                    sessions.extend(board.sessions.sessions.values())
                    board.sessions.sessions.clear()
                    board.record['last_seen'] = saved['switched_at']
                    board.detach(device)
                    board.history = None
                    device.detach_identity(pending, line_ending)
                    self.adb_usb_paths.pop(serial, None)
                    self._flash_presence.pop(serial, None)
                    self.handoff.pop(device.by_path, None)
                    self.armed_paths[device.by_path] = deadline
                    device.auto_identify = True
                    device.auto_identify_until = deadline

                with board.sessions.lock, device.log_lock:
                    if board.sessions.pending:
                        raise TaskError('终端会话正在建立，请稍后再换板', 423)
                    owner.switch_attachment(fields, clear_control, apply)
        finally:
            device.operation_lock.release()
            for session in sessions:
                session.close()
        return device.key

    def disarm(self, by_path):
        with self.lock:
            self.armed_paths.pop(by_path, None)

    @staticmethod
    def _handoff_matches(entry, dev, identity):
        return tuple(entry['identity']) == identity and entry['dev'] == dev

    @staticmethod
    def _matches(d):
        try:
            matched = uart_native.linux_matches(BY_PATH, d.by_path, d.identity)
            if matched is not None:
                return matched
        except uart_native.UartDiscoveryError:
            # A discovery worker error does not disconnect an open UART. Verify
            # the attachment directly before retaining or opening the reader.
            pass
        try:
            s = os.stat(os.path.join(BY_PATH, d.by_path))
            return (s.st_dev, s.st_ino, s.st_rdev) == d.identity
        except OSError:
            return False

    @staticmethod
    def _attachment_plan(existing, found, gateway):
        candidates = []
        for key in dict.fromkeys((*existing, *found)):
            previous, observed = existing.get(key), found.get(key)
            candidates.append({'key': key, 'stopped': bool(previous and previous.stop.is_set()),
                'existing': {'device': previous.dev, 'identity': previous.identity} if previous else None,
                'found': {'device': observed[0], 'identity': observed[1]} if observed else None})
        if gateway is not None:
            return uart_native.reconcile_attachments(gateway, candidates)
        return _source_attachment_plan(candidates)

    def _attachment_archive(self, gateway, key, previous, dev, identity, armed):
        # Read and apply the archive decision under the manager lock. A new
        # connection or an explicit swap cannot interleave with this selection.
        record = previous.record if previous else None
        board = self.boards.get(previous.serial) if record and previous.serial else None
        active = board.connection if board else None
        busy = bool(active is not None and active is not previous and active.present)
        registry = self.board_registry
        conflict = bool(record and not armed and not busy and registry and registry.has_conflict(previous.serial))
        entry = self.handoff.get(key)
        matches = bool(entry and registry and not armed and self._handoff_matches(entry, dev, identity))
        if matches and self.tasks is not None and self.tasks.registry_owner is not None:
            matches = not registry.has_conflict(entry['serial'])
        evidence = {'armed': armed, 'previous_record': bool(record), 'previous_busy': busy,
                    'previous_conflict': conflict, 'handoff_matches': matches, 'registry_available': bool(registry)}
        choice = (uart_native.choose_attachment_archive(gateway, evidence) if gateway is not None
                  else _source_archive_choice(evidence))
        if choice == 'previous':
            if not record or armed or busy or conflict:
                raise uart_native.UartDiscoveryError('本机设备组件返回的串口历史档案无效')
            return record, None
        if choice == 'handoff' and not matches:
            raise uart_native.UartDiscoveryError('本机设备组件没有核实串口交接档案')
        selected = registry.get(entry['serial']) if choice == 'handoff' else None
        if entry and not self._handoff_valid(key, entry):
            return None, None
        return selected, entry

    def _handoff_valid(self, key, entry):
        if not self._handoff_window or self._handoff_window.eligible():
            return True
        self.handoff.pop(key, None)
        self.handoff_candidates.setdefault(key, {})[entry['serial']] = self._handoff_window.created
        return False

    def scan(self):
        with self.scan_lock:
            if self.stopping.is_set():
                return {}
            blocked = set()
            native = getattr(getattr(self, 'tasks', None), 'registry_owner', None)
            if native is not None and native.supports_board:
                paths = native.board_directory('serial-rescue-blocked').get('paths')
                if not isinstance(paths, list) or not all(isinstance(path, str) for path in paths):
                    raise RegistryUnavailable()
                blocked = set(paths)
            found = self._discover()
            reserved = self.hardware.control_ports()
            if reserved:
                found = {key: row for key, row in found.items() if not is_reserved(row[0], reserved)}
            gateway = uart_native.station_gateway()
            with self.lock:
                existing = dict(self.devices)
            plan = self._attachment_plan(existing, found, gateway)
            if self.stopping.is_set():
                return {}
            stopping = []
            with self.lock:
                for key, d in existing.items():
                    if plan[key][0] and self.devices.get(key) is d:
                        d.present = False
                        d.stop_capture()
                        if d.thread and d.thread.is_alive():
                            stopping.append(d.thread)
            for thread in stopping:
                thread.join(timeout=0.1)
            # 不能直接改 d.dev 让旧线程重开被复用的 ttyUSB;必须先等 close/finally 完成。
            if any(thread.is_alive() for thread in stopping):
                return {key: value[0] for key, value in found.items()}
            for key, (dev, identity) in found.items():
                if self.stopping.is_set():
                    return {}
                if key in blocked:
                    continue
                _, action = plan[key]
                with self.lock:
                    d = self.devices.get(key)
                    if d is not None and d.rescue_paused:
                        d.rescue_paused = False
                        d.capture_paused.clear()
                if d is not existing.get(key) or d is not None and d.capture_paused.is_set():
                    continue
                if action == 'reuse' and (d.stop.is_set() or (d.dev, d.identity) != (dev, identity)):
                    # The old generation changed while the plan was in flight.
                    continue
                if action == 'replace':
                    if d.thread and d.thread.is_alive():
                        continue
                    if not d.operation_lock.acquire(blocking=False):
                        continue
                    d.operation_lock.release()
                    d.present = False
                    d = None
                if action in ('create', 'replace'):
                    with self.lock:
                        previous = existing.get(key)
                        armed = self.armed_paths.get(key, 0) >= time.monotonic()
                        registry = self.board_registry
                        if self.tasks is not None and self.tasks.registry_owner is not None:
                            pending_since = registry.switch_pending(key)
                        else:
                            pending_since = None
                        if pending_since is None:
                            record, entry = self._attachment_archive(gateway, key, previous, dev, identity, armed)
                        else:
                            record = entry = None
                            self.handoff.pop(key, None)
                            remaining = pending_since + 15 * 60 - time.time()
                            if remaining > 0:
                                self.armed_paths[key] = time.monotonic() + remaining
                                armed = True
                        board = self.boards.get(record['serial']) if record else None
                        d = Device(key, dev, self if registry is not None else None, record, board=board)
                        if record:
                            # Device construction reads the attachment label. The native
                            # owner can also wait for admission. Only reselect before send.
                            def check_handoff():
                                if entry and not self._handoff_valid(key, entry):
                                    raise _HandoffExpired

                            try:
                                check_handoff()
                                if native is not None:
                                    registry.attach_connection(record['serial'], d.connection_id,
                                                               before_dispatch=check_handoff)
                            except _HandoffExpired:
                                d.terminal.screen.close()
                                record = entry = None
                                d = Device(key, dev, self, attachment_label=d.attachment_label)
                            except BaseException:
                                d.terminal.screen.close()
                                raise
                        snapshot = entry.get('terminal_snapshot') if entry and record else None
                        geometry = entry.get('terminal_geometry') if entry and record else None
                        if previous and record is previous.record and not armed:
                            snapshot = previous.terminal.screen.snapshot()
                            geometry = previous.terminal.geometry
                        if snapshot and d.terminal.screen.restore(snapshot):
                            d.base = snapshot['off']
                            d.terminal.geometry = geometry
                            d.terminal.input_pending = bool(previous and previous.terminal.input_pending)
                            d.history_loaded = True
                        if record:
                            d.board.attach(d)
                            self.boards[record['serial']] = d.board
                        if armed:
                            d.auto_identify = True
                            d.auto_identify_until = self.armed_paths[key]
                        else:
                            self.armed_paths.pop(key, None)
                        self.devices[key] = d
                        if entry is not None:
                            self.handoff.pop(key, None)
                if d.thread and d.thread.is_alive():
                    continue
                if not d.operation_lock.acquire(blocking=False):
                    continue
                try:
                    if self.stopping.is_set() or action == 'reuse' and d.stop.is_set():
                        continue
                    if d.identity != identity:
                        d.probe_info = dict(d.record['info']) if d.record else {}
                        d.hostname = d.probe_info.get('hostname', '')
                    d.dev, d.identity = dev, identity
                    d.present = True
                    d.dead = False
                    d.stop = threading.Event()
                    d.console_tail = ''
                    d.newline = None
                    d.thread = threading.Thread(target=self._capture, args=(d,), daemon=True)
                    d.thread.start()
                finally:
                    d.operation_lock.release()
            return {key: value[0] for key, value in found.items()}

    def _discover(self):
        with self.lock:
            existing = dict(self.devices)
        found = uart_native.linux_snapshot(BY_PATH, existing)
        if found is not None:
            return found
        found = {}
        try:
            names = sorted(os.listdir(BY_PATH))
        except OSError:
            names = []
        # 新 udev 会给同一 tty 多个别名;优先保留原锚点,按设备号去重。
        names.sort(key=lambda key: (key not in existing, key))
        seen = set()
        for key in names:
            path = os.path.join(BY_PATH, key)
            try:
                dev = os.path.realpath(path)
                st = os.stat(path)
                if not stat.S_ISCHR(st.st_mode) or st.st_rdev in seen:
                    continue
                seen.add(st.st_rdev)
                found[key] = (dev, (st.st_dev, st.st_ino, st.st_rdev))
            except OSError:
                continue
        return found

    @staticmethod
    def _close_reader(d, close_handle=None):
        # 写入最多等待 5 秒;关闭不能和写侧交错,更不能占用输出 cv 等待串口。
        chunks = ()
        released = True
        with d.write_lock:
            fd = d.fd
            if isinstance(fd, uart_native.NativeUartCapture):
                released, chunks = fd.close()
                if not released:
                    # Fence the old connection before allowing the manager to
                    # rediscover it. An external helper cannot inherit it.
                    d.stop_capture()
            elif fd is not None:
                try:
                    (close_handle or os.close)(fd)
                except OSError:
                    pass
            d.fd = None
        for data in chunks:
            d.append(data)
        if not released:
            d._say('本机串口组件未确认读者已退出，不能交给外部工具')
        with d.cv:
            d.cv.notify_all()

    def _capture(self, d):
        opened = False
        try:
            while not d.stop.is_set() and not d.capture_paused.is_set() and self._matches(d):
                if d.fd is None:
                    try:
                        with d.write_lock:
                            if d.stop.is_set() or d.capture_paused.is_set() or not self._matches(d):
                                break
                            settings = d.prepare_reader()
                            path = os.path.join(BY_PATH, d.by_path)
                            d.fd = uart_native.open_capture(path, d.identity, settings)
                            if d.fd is None:
                                d.fd = open_serial(path, flush=False, identity=d.identity, settings=settings)
                            else:
                                d.last_health_check = time.time()
                            d.serial_settings = settings
                            # 重连也可能已有启动日志排队,flush 会直接丢掉这些字节。
                        d.fail_count = 0
                        opened = True
                        d.capture_event('serial-capture-started')
                        d._say('decklab 已接入 %s' % d.dev)
                        d.flush_capture_events()
                        if not d.serial:
                            d.set_controller_candidate(linux_candidate(d.dev))
                    except (OSError, termios.error) as e:
                        self._close_reader(d)
                        d.fail_count += 1
                        delay = min(5 * (2 ** min(d.fail_count - 1, 4)), 60)
                        if d.fail_count == 1 or time.time() - d.fail_logged > 60:
                            d.fail_logged = time.time()
                            d._say('打不开 %s: %s (退避 %ds 重试)' % (d.dev, e, delay))
                        self._capture_wait(d, delay)
                        continue
                try:
                    if isinstance(d.fd, uart_native.NativeUartCapture):
                        data, checked = d.fd.receive()
                    else:
                        ready, _, _ = select.select([d.fd], [], [], 0.5)
                        data, checked = None, False
                        if ready:
                            data, checked = os.read(d.fd, 65536), True
                            if not data:
                                # EOF 的 fd 会一直 readable;不关闭/退避会空转占满 CPU。
                                raise OSError(errno.EIO, '串口 EOF')
                        elif time.time() - d.last_health_check >= 30:
                            # Verify liveness without writing to a quiet board.
                            termios.tcgetattr(d.fd)
                            checked = True
                    if data:
                        d.append(data)
                        d.flush_capture_events()
                    if checked:
                        d.last_health_check = time.time()
                    d.probe_controller()
                except (BlockingIOError, InterruptedError):
                    continue
                except (OSError, ValueError, termios.error) as e:
                    self._close_reader(d)
                    d._say('%s 读取中断: %s' % (d.dev, e))
                    self._capture_wait(d, 1.0)
                    # 断线后的重开也属于新连接;交回 scan 等旧操作退出,不能原地换 fd。
                    break
        finally:
            self._close_reader(d)
            if opened:
                d.capture_event('serial-collector-stopped' if self.stopping.is_set()
                                else 'serial-capture-paused' if d.capture_paused.is_set()
                                else 'serial-reader-disconnected')
                d.flush_capture_events()
            if not d.capture_paused.is_set() or d.stop.is_set():
                d.stop_capture()
                d.dead = True
                d.present = False
                d.close_log()
                d.terminal.screen.close()
                if self.board_registry and d.serial:
                    try:
                        d.record['last_seen'] = self.board_registry.touch(d.serial)
                    except RegistryUnavailable:
                        logging.getLogger(__name__).warning('Could not persist last-seen after serial capture closed')

    @staticmethod
    def _capture_wait(device, seconds):
        deadline = time.monotonic() + seconds
        while not device.stop.is_set() and not device.capture_paused.is_set():
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                break
            device.stop.wait(min(remaining, 0.1))

    @contextmanager
    def exclusive_serial(self, device, check, *, manual_rescue=False):
        """Caller holds the console lease; never reopen before helper cleanup."""
        with self.scan_lock:
            check()
            if (self.stopping.is_set() or device.stop.is_set() or not device.present
                    or not manual_rescue and (not device.thread or not device.thread.is_alive())):
                raise TaskError('exclusive serial requires an active collector', 409)
            device.capture_paused.set()
            thread, stop = device.thread, device.stop
        permit = {'resume': True}
        try:
            deadline = time.monotonic() + 5
            while thread is not None and thread.is_alive():
                check()
                if time.monotonic() >= deadline:
                    raise TaskError('collector did not release serial port', 504)
                thread.join(timeout=0.05)
            check()
            if device.fd is not None or stop.is_set():
                raise TaskError('collector serial release was not confirmed', 409)
            if not manual_rescue:
                device._say('decklab 串口交给外部工具；此期间不采集输出')
            yield permit
        finally:
            with self.scan_lock:
                if manual_rescue:
                    # Discovery reopens only after the journal releases this physical
                    # port. Uncertain effects survive an entire collector restart.
                    device.rescue_paused = True
                elif permit['resume']:
                    device.capture_paused.clear()
                else:
                    device._say('decklab 外部工具清理失败；串口保持暂停，请确认工具退出后重启采集器')
                # A late/changed attachment is left for normal discovery. Never
                # start a second reader while the old one is still exiting.
                if (not manual_rescue and permit['resume'] and not self.stopping.is_set() and device.stop is stop and not stop.is_set()
                        and self.devices.get(device.by_path) is device and self._matches(device)):
                    if not thread.is_alive():
                        device._say('decklab 外部工具结束，恢复串口采集')
                        device.thread = threading.Thread(target=self._capture, args=(device,), daemon=True)
                        device.thread.start()
                elif not manual_rescue and permit['resume'] and not thread.is_alive():
                    device.stop_capture()
                    device.dead = True
                    device.present = False
                    device.close_log()

    def _handoff_entries(self):
        return [{'by_path': d.by_path, 'dev': d.dev, 'serial': d.serial,
                 'identity': list(d.identity), 'device': d}
                for d in self.devices.values() if d.present and d.serial and d.identity]

    def close(self):
        self.stopping.set()
        if self.tasks is not None:
            self.tasks.begin_close()
        try:
            self.desktop.close_actor()
        finally:
            devices = []
            try:
                # Wait for an in-flight scan before taking the final collectors.
                with self.scan_lock, self.lock:
                    devices = list(self.devices.values())
                    views = [self._board_view(board) for board in self.boards.values()]
                    devices = list({id(d): d for d in devices + views}.values())
                    handoff = self._handoff_entries()
            finally:
                for d in devices:
                    d.stop_capture()
                try:
                    if self.tasks is not None:
                        self.tasks.close(timeout=None)
                finally:
                    # CollectorLock still fences readers if a shutdown step
                    # raises. Join all readers before session or log cleanup.
                    for d in devices:
                        if d.thread:
                            d.thread.join()
            for d in devices:
                for s in list(d.ssh_sessions):
                    d.close_session(s)
                d.close_log()
                d.terminal.screen.close()
            terminal_registry = getattr(self, 'terminal_registry', None)
            if terminal_registry is not None and not terminal_registry.flush_capture_events(closing=True):
                print('decklab: serial capture event archive was not confirmed', file=sys.stderr, flush=True)
        for entry in handoff:
            device = entry.pop('device')
            snapshot = device.terminal.screen.snapshot()
            if snapshot:
                entry.update(terminal_snapshot=snapshot, terminal_geometry=device.terminal.geometry)
        return handoff

    def loop(self):
        while not self.stopping.is_set():
            try:
                self.scan()
                self.refresh_management_targets()
                self.refresh_flash_presence()
                devices = self.all_devices()
                terminal_registry = getattr(self, 'terminal_registry', None)
                if terminal_registry is not None:
                    terminal_registry.flush_capture_events()
                self.board_usage.tick(self, devices)
                for d in devices:
                    d.reap_sessions()
                    d.health.tick()
                    if self.board_registry and d.serial and d.present:
                        try:
                            d.record['last_seen'] = self.board_registry.touch(d.serial)
                        except RegistryUnavailable:
                            continue
                self.maintenance.run_due(self, LOG_ROOT)
                if self.artifacts is not None and time.monotonic() - self.artifacts_checked >= 60:
                    self.artifacts.expire()
                    if self.tasks is not None:
                        from .flash_tasks import FlashActions
                        FlashActions(self).expire()
                    self.artifacts_checked = time.monotonic()
                # 启动/重连只被动采集;自动回车或 USB 软拔插会干扰正在使用的控制台。
            except RegistryUnavailable:
                # The owner logs timeout and recovery once per incident.
                owner = getattr(self.tasks, 'registry_owner', None)
                if not owner or owner.health()['state'] != 'degraded':
                    logging.getLogger(__name__).exception('Registry unavailable during scan')
            except Exception as e:
                print('decklab scan: %s' % e, file=sys.stderr, flush=True)
            self.stopping.wait(3)
