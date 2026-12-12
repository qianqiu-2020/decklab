"""Owner setup and atomic live updates to the existing hardware document."""
from collections import Counter
from contextlib import contextmanager, nullcontext
from copy import deepcopy
from dataclasses import dataclass, field
from pathlib import PurePath
import hashlib
import secrets
import threading
import time

from .request_client import request_client_id, valid_client_id
from . import esphome_control, ha_slots
from .board_maintenance import maintenance_for
from .hardware import HardwareBook
from .tasks import TaskError
from .transactions import TransactionError, transactions_for
from .web_settings import SettingsError

SLOT_UNSAVED_MESSAGE = '身份已绑定、槽位未保存'


class _SlotSaveSkipped(Exception):
    def __init__(self, reason):
        super().__init__(reason)
        self.reason = reason


def _unsaved(reason):
    """The receipt of an identity that is bound while its slot is not saved."""
    return {'state': 'identity-bound-slot-unsaved', 'reason': reason, 'message': SLOT_UNSAVED_MESSAGE}


def _slot_digest(origin, key):
    return hashlib.sha256((origin + '\0' + key).encode('utf-8')).hexdigest()


def _serial_slot_digest(binding):
    return _slot_digest(esphome_control.PROVIDER, f"{binding['controller_identity']}/{binding['slot']}")


def controller_rows(url, config, inventory=None):
    saved = config.get('slots', {})
    controllers = {controller: {} for controller in config.get('controller_tokens', {})}
    for key, row in (saved | (inventory or {})).items():
        controllers[ha_slots.controller_id(key)] = row
    return [{'origin': url, 'id': controller, 'name': row.get('name', controller), 'area': row.get('area', ''),
             'credential_saved': bool(ha_slots.controller_token(config, controller))}
            for controller, row in sorted(controllers.items())]


@dataclass(frozen=True)
class SlotScan:
    expires: float
    revision: str
    origin: str
    controller: str
    token: str = field(repr=False)
    store_token: bool
    inventory: dict
    legacy: dict


def legacy_slots(document, url, inventory):
    """Recognize only the fixed helper shipped before the slot editor existed."""
    by_entity = {entity: (key, action) for key, s in inventory.items() for action, entity in s['entities'].items()}
    result = {}
    for serial, actions in document.get('boards', {}).items():
        for action in ('reset', 'enter-download'):
            config = actions.get(action, {})
            argv = config.get('argv', [])
            if (len(argv) != 6 or argv[1] != '-I' or PurePath(argv[2]).name != 'home_assistant_control.py'
                    or argv[3].rstrip('/') != url or argv[-1] not in by_entity):
                continue
            key, expected = by_entity[argv[-1]]
            if action != expected:
                raise TaskError('旧配置的动作和控制器实体不符', 409)
            old = result.setdefault(key, {'serial': serial, 'actions': [], 'allow_agent': True})
            if old['serial'] != serial:
                raise TaskError('同一槽位的旧命令指向不同板卡，请先核对硬件配置', 409)
            old['actions'].append(action)
            old['allow_agent'] &= config.get('allow_agent', False)
    return result


class ControlSlots:
    def __init__(self, manager):
        self.manager = manager
        self._settings = None
        self.serial_controller_numbers = {}
        self.lock = threading.RLock()
        self.in_use = set()
        self.in_use_tasks = {}
        self.onboarding = set()
        self.scans = {}
        self.active_revision = None

    @property
    def settings(self):
        return self._settings

    @settings.setter
    def settings(self, settings):
        self.serial_controller_numbers = settings.serial_controller_numbers() if settings else {}
        self._settings = settings

    @contextmanager
    def using(self, serial, action, command, *, task_id=None):
        # Reserve just this board. Other controllers/slots can operate concurrently.
        with self.lock:
            if self.manager.hardware.boards.get(serial, {}).get(action) != command:
                raise TaskError('板卡接线已变化，请重新核对', 409)
            if serial in self.in_use:
                raise TaskError('板卡控制任务正在运行', 423)
            self.in_use.add(serial)
            if task_id:
                self.in_use_tasks[serial] = task_id
        try:
            yield
        finally:
            with self.lock:
                self.in_use.discard(serial)
                self.in_use_tasks.pop(serial, None)

    def _registry(self):
        owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        return owner if getattr(owner, 'supports_board', False) else None

    def _apply(self, edited, revision, *, native_targets=None, native_slots=(), ignore_task_id=''):
        active = HardwareBook(edited)
        document = {'version': 1, 'documents': {'hardware': edited}}

        def activate(saved_revision):
            self.manager.hardware = active
            if self.active_revision == revision:
                self.active_revision = saved_revision

        if native_targets is not None:
            owner = self._registry()
            options = {'ignore_task_id': ignore_task_id} if ignore_task_id else {}

            def commit(persist):
                # Keep the file CAS and the live provider update in the same
                # owner admission window. The callback cannot call the owner.
                owner.commit_control_wiring(native_targets, native_slots, lambda: activate(persist()), **options)

            saved = self.settings.save(document, revision, commit=commit)
        else:
            saved = self.settings.save(document, revision)
            activate(saved['revision'])
        return saved['revision']

    def save_identified_slot(self, origin, key, serial, *, allow_agent=None, task_id='', inventory=None,
                             expected_revision=''):
        """Save the Home Assistant slot binding of an identified board.

        Shared by the single-slot identification and the batch. The identity
        is already bound, so a failure here never undoes it: the caller puts
        the returned receipt in its task result and the user can save the
        slot manually. Each attempt re-reads the settings snapshot; a revision
        conflict is retried once.

        ``expected_revision`` pins the wiring revision the caller last saw.
        When someone else changed the settings since then, nothing is saved
        and the result is ``identity-bound-slot-unsaved`` with reason
        ``wiring-changed``; the batch uses this to stop instead of silently
        adopting a foreign wiring change.

        ``allow_agent`` None keeps the value of the same board already bound
        to this slot. A board new to the slot starts with its AI permission
        enabled. Label and port interval live in the registry and are
        untouched here. ``task_id`` names a running batch whose own holds the
        Go wiring check may ignore; a finished single-slot task has none.

        Returns {'state': 'saved', 'revision': ...} or
        {'state': 'identity-bound-slot-unsaved', 'reason': ..., 'message': ...}.
        """
        last = 'rejected'
        for _ in range(2):
            try:
                return self._save_identified_slot(origin, key, serial, allow_agent, task_id, inventory,
                                                  expected_revision)
            except _SlotSaveSkipped as skipped:
                return _unsaved(skipped.reason)
            except SettingsError as error:
                # The settings file revision moved between the snapshot and
                # the compare-and-swap: re-read and try once more.
                if error.status != 409:
                    return _unsaved('rejected')
                last = 'revision-conflict'
            except (TaskError, TransactionError) as error:
                status = getattr(error, 'status', 409)
                return _unsaved('board-busy' if status == 423 else 'unavailable' if status >= 500 else 'rejected')
            except (ValueError, OSError):
                return _unsaved('unavailable')
        return _unsaved(last)

    def close_paired_slot(self, pairing, serial, *, task_id=''):
        """Save the slot of a pair-only record after serial login.

        The pairing names the origin, key and scanned entities, so an empty
        slot can still be created. The digest is recomputed before the save:
        if the wiring changed since the pairing, nothing is saved and the
        receipt offers the manual save. A slot whose previous board is still
        online is refused by ``save_identified_slot`` the same way.
        """
        if not isinstance(pairing, dict) or not isinstance(serial, str) or not serial:
            return None
        digest, origin, key = (pairing.get(name) for name in ('slot_digest', 'origin', 'key'))
        if (not isinstance(digest, str) or not isinstance(origin, str) or not origin
                or not isinstance(key, str) or not key or _slot_digest(origin, key) != digest):
            # The pairing itself is valid, but the wiring changed or it came
            # from a path without slot ownership. The identity is already
            # bound, so the receipt must say the slot was not saved instead of
            # leaving the task on pending-save forever.
            return _unsaved('wiring-changed')
        entities = pairing.get('entities')
        entities = ({name: value for name, value in entities.items()
                     if name in ('reset', 'enter-download') and isinstance(value, str) and value}
                    if isinstance(entities, dict) else {})
        if not entities:
            # The empty slot cannot be created without its control entities;
            # the manual save with a fresh scan stays available.
            return _unsaved('wiring-changed')
        inventory = {'name': pairing.get('name', ''), 'area': pairing.get('area', ''),
                     'entities': entities}
        try:
            return self.save_identified_slot(origin, key, serial, task_id=task_id, inventory=inventory)
        except Exception:
            # The identity binding is already committed. A save that fails in
            # an unexpected way still offers the manual save.
            return _unsaved('unavailable')

    def _save_identified_slot(self, origin, key, serial, allow_agent, task_id, inventory, expected_revision):
        if self.settings is None:
            raise _SlotSaveSkipped('unavailable')
        owner = self._registry()
        with (self.manager.lock if owner is not None else nullcontext()), self.lock:
            snapshot = self.settings.snapshot(secrets=True)
            if expected_revision and snapshot['revision'] != expected_revision:
                raise _SlotSaveSkipped('wiring-changed')
            document = snapshot['configuration']['documents'].get('hardware', {})
            if self.manager.hardware.document != document:
                raise _SlotSaveSkipped('wiring-changed')
            config = document.get('home_assistant', {}).get(origin)
            if config is None or not ha_slots.controller_token(config, ha_slots.controller_id(key)):
                # The slot's controller credential was never saved: only the
                # manual save with a fresh scan can store it.
                raise _SlotSaveSkipped('token-not-saved')
            if legacy_slots(document, origin, {key: inventory} if inventory else {}).get(key):
                raise _SlotSaveSkipped('legacy-slot')
            current = config.get('slots', {}).get(key)
            for url, other in document.get('home_assistant', {}).items():
                for other_key, row in other.get('slots', {}).items():
                    if row.get('serial') == serial and (url, other_key) != (origin, key):
                        raise _SlotSaveSkipped('bound-elsewhere')
            same = current is not None and current.get('serial') == serial
            keep = current.get('allow_agent', False) if same else True
            permission = keep if allow_agent is None else allow_agent is True
            if same and current.get('allow_agent', False) == permission and not current.get('suspended_on'):
                return {'state': 'saved', 'revision': snapshot['revision']}
            source = inventory or current
            entities = {action: entity for action, entity in (source or {}).get('entities', {}).items()
                        if action in ('reset', 'enter-download')}
            if not entities:
                raise _SlotSaveSkipped('wiring-changed')
            affected = {serial}
            if current and current.get('serial') and current['serial'] != serial:
                if self._online(current['serial']):
                    raise _SlotSaveSkipped('board-busy')
                affected.add(current['serial'])
            maintenance = maintenance_for(self.manager)
            if affected & self.in_use or maintenance and any(maintenance.holds(sn) for sn in affected):
                raise _SlotSaveSkipped('board-busy')
            edited = deepcopy(document)
            slots = edited['home_assistant'][origin].setdefault('slots', {})
            row = dict(current) if same else {}
            row.pop('suspended_on', None)
            row.update(serial=serial, allow_agent=permission, name=source.get('name', row.get('name', '')),
                       area=source.get('area', row.get('area', '')), entities=entities)
            slots[key] = row
            native_targets = ({sn: sn == serial for sn in sorted(affected)} if owner is not None else None)
            native_slots = [_slot_digest(origin, key)] if owner is not None else ()
            revision = self._apply(edited, snapshot['revision'], native_targets=native_targets,
                                   native_slots=native_slots, ignore_task_id=task_id if owner is not None else '')
            return {'state': 'saved', 'revision': revision}

    def _retry_slot_save(self, payload):
        """Save one already identified slot again after an automatic save failed.

        The identity is bound; only the Home Assistant slot write failed.
        This is the same write as the automatic save, so a repeated request
        is harmless and later changes are reported the same way. The caller
        supplies the Home Assistant origin, the slot key it scanned and the
        serial the receipt identified. Batch retries include the binding
        reviewed by the operator (empty string for a free slot) and the
        explicit permission for a new board. Older clients omit the binding.
        """
        fields = {'action', 'origin', 'key', 'serial', 'allow_agent', 'expected_serial'}
        origin, key, serial = payload.get('origin'), payload.get('key'), payload.get('serial')
        allow_agent = payload.get('allow_agent')
        expected = payload.get('expected_serial')
        if set(payload) - fields or ('expected_serial' in payload and
                                     (not isinstance(expected, str) or type(allow_agent) is not bool)):
            raise TaskError('补存槽位的请求无效')
        if (not isinstance(origin, str) or not isinstance(key, str) or not key
                or not isinstance(serial, str) or not serial or len(serial.encode()) > 100
                or not (allow_agent is None or type(allow_agent) is bool)):
            raise TaskError('请选择要补存的槽位和板卡')
        controller, separator, number = key.partition('/')
        if (not separator or not ha_slots.CONTROLLER_ID.fullmatch(controller)
                or number not in ('0', '1', '2', '3')):
            raise TaskError('请选择要补存的槽位和板卡')
        try:
            url = ha_slots.origin(origin)
        except ValueError:
            raise TaskError('请输入 Home Assistant 根地址') from None
        # A slot that was never saved has no entity metadata of its own. Read
        # it from the controller once, as the automatic save did from its scan,
        # so the retry writes the same reset and download entities.
        snapshot = self.settings.snapshot(secrets=True)
        document = snapshot['configuration']['documents'].get('hardware', {})
        config = document.get('home_assistant', {}).get(url) or {}
        current = (config.get('slots') or {}).get(key)
        # Pin this decision through discovery and the settings compare-and-swap.
        # Other slots may have been saved since the operator reviewed this one.
        bound = (current or {}).get('serial', '')
        if expected is not None and (bound != expected or (current or {}).get('suspended_on')):
            return dict(_unsaved('wiring-changed'), ok=True)
        if bound == serial:
            allow_agent = None
        inventory = None
        if current is None:
            token = ha_slots.controller_token(config, controller)
            if isinstance(token, str) and token:
                try:
                    rows = ha_slots.inventory(url, token)
                except ValueError as error:
                    raise TaskError(str(error) or '请核对控制器的访问令牌', 409) from None
                inventory = rows.get(key) if isinstance(rows, dict) else None
                if not isinstance(inventory, dict) or not inventory.get('entities'):
                    raise TaskError('没有读到这个槽位的控制实体，请重新检测槽位', 409)
        return dict(self.save_identified_slot(url, key, serial, allow_agent=allow_agent,
                                              inventory=inventory, expected_revision=snapshot['revision']), ok=True)

    def unbind(self, serial, *, restore_on_rejection=False):
        """An explicit board change empties the old board's control slot."""
        with self.lock:
            book = self.manager.hardware
            if (serial not in book.serial_controller_routes
                    and not any(s['serial'] == serial for c in book.document.get('home_assistant', {}).values()
                                for s in c['slots'].values())):
                return
            if serial in self.in_use:
                raise TaskError('控制器动作正在执行，请稍后换板', 423)
            if self.settings is None:
                raise TaskError('控制机未启用配置管理', 503)
            snapshot = self.settings.snapshot(secrets=True)
            edited = deepcopy(snapshot['configuration']['documents'].get('hardware', {}))
            if edited != book.document:
                raise TaskError('硬件配置另有待应用的更改，请先应用', 409)
            for c in edited.get('home_assistant', {}).values():
                for key in [key for key, slot in c['slots'].items() if slot['serial'] == serial]:
                    del c['slots'][key]
            if serial in book.serial_controller_routes:
                del edited['boards'][serial]['control']
            revision = self._apply(edited, snapshot['revision'])
            if restore_on_rejection:
                return lambda: self._apply(book.document, revision)

    def _online(self, serial):
        board = self.manager.boards.get(serial)
        connection = getattr(board, 'connection', None)
        flash = self.manager._flash_presence.get(serial, {})
        return bool(connection and connection.present or flash.get('connected') and time.time() - flash.get('seen', 0) <= 15)

    def _serial_controllers(self):
        candidates = []
        for device in getattr(self.manager, 'devices', {}).values():
            role = esphome_control.controller_role(device)
            identity = role.get('controller_identity', '')
            if (not isinstance(identity, str) or not esphome_control.IDENTITY.fullmatch(identity)
                    or device.serial or not device.present or device.fd is None or device.stop.is_set()):
                continue
            candidates.append((device, identity))
        keys = Counter(device.key for device, _ in candidates)
        identities = Counter(identity for _, identity in candidates)
        return {device.key: (device, identity) for device, identity in candidates
                if keys[device.key] == 1 and identities[identity] == 1}

    def _number_serial_controller(self, payload, snapshot, document):
        number = payload.get('number')
        key, generation = payload.get('controller_key'), payload.get('connection_id')
        if type(number) is not int or not 1 <= number <= 9999:
            raise TaskError('请输入 1 到 9999 之间的控制器编号')
        fields = {'action', 'revision', 'actor', 'client_id', 'controller_key', 'connection_id', 'number'}
        if (set(payload) - fields or not valid_client_id(request_client_id(payload))
                or not isinstance(key, str) or not key or not isinstance(generation, str) or not generation):
            raise TaskError('请选择已核实的串口控制器')
        with self.manager.lock, self.lock:
            if self.manager.hardware.document != document:
                raise TaskError('硬件配置另有待应用的更改，请先应用', 409)
            current = self._serial_controllers().get(key)
            if current is None or current[0].connection_id != generation:
                raise TaskError('串口控制器已断开、身份重复或连接已变化，请重新打开', 409)
            self.serial_controller_numbers = self.settings.save_serial_controller_number(current[1], number)
            return {'ok': True, 'revision': snapshot['revision']}

    def _edit_serial(self, payload, snapshot, document, owner):
        assigning = payload['action'] == 'save-serial'
        fields = {'action', 'actor', 'client_id', 'revision', 'serial'}
        if assigning:
            fields |= {'controller_key', 'connection_id', 'slot', 'allow_agent', 'fallback'}
        serial = payload.get('serial')
        if (set(payload) - fields or not valid_client_id(request_client_id(payload))
                or not isinstance(serial, str) or not serial or len(serial.encode()) > 100):
            raise TaskError('请选择要修改串口接线的板卡')
        with self.manager.lock, self.lock:
            book = self.manager.hardware
            if book.document != document:
                raise TaskError('硬件配置另有待应用的更改，请先应用', 409)
            edited = deepcopy(document)
            board_config = edited.setdefault('boards', {}).get(serial, {})
            old = board_config.get('control') if serial in book.serial_controller_routes else None
            if not assigning and old is None:
                raise TaskError('这块板没有已保存的串口接线', 404)
            maintenance = maintenance_for(self.manager)
            if serial in self.in_use:
                raise TaskError('所选板卡仍被任务占用，请结束后再改接线', 423)
            controller = None
            if assigning:
                if serial not in self.manager.boards or (owner is None and self.manager.store.has_conflict(serial)):
                    raise TaskError('请先确认板卡身份或解决序列号冲突', 409)
                if not self._online(serial):
                    raise TaskError('请先连接要绑定的开发板', 409)
                key, generation = payload.get('controller_key'), payload.get('connection_id')
                slot, allow_agent = (payload.get(name) for name in ('slot', 'allow_agent'))
                if (not isinstance(key, str) or not key or not isinstance(generation, str) or not generation
                        or type(slot) is not int or slot not in esphome_control.SLOTS
                        or type(allow_agent) is not bool or type(payload.get('fallback', False)) is not bool):
                    raise TaskError('请选择已核实的串口控制器、槽位和授权')
                current = self._serial_controllers().get(key)
                if current is None or current[0].connection_id != generation:
                    raise TaskError('串口控制器已断开、身份重复或连接已变化，请重新打开', 409)
                controller, identity = current
                if getattr(self.manager.boards[serial], 'connection', None) is controller:
                    raise TaskError('请在被控板卡的页面绑定槽位', 409)
                if any(sn != serial and route.controller_identity == identity and route.slot == slot
                       for sn, route in book.serial_controller_routes.items()):
                    raise TaskError('串口控制器槽位已绑定其他板卡，请先移除原接线', 409)
                new = {'provider': esphome_control.PROVIDER, 'controller_key': key, 'controller_identity': identity,
                       'slot': slot, 'allow_agent': allow_agent}
                if (old is None and 'control' in board_config
                        or esphome_control.actions(new).keys() & board_config.keys()):
                    raise TaskError('这块板有其他板控配置，请先核对原配置', 409)
                board_config['control'] = new
                edited['boards'][serial] = board_config
            else:
                del board_config['control']
                new = None
            changes = [binding for binding in (old, new) if binding is not None]
            network = ha_slots.active_slot_for_serial(edited.get('home_assistant', {}), serial)
            network_slot = network[:2] if network is not None else None
            board = self.manager.boards.get(serial)
            board_connection = getattr(board, 'connection', None)
            connections = {generation for device in (controller, board_connection)
                           if (generation := getattr(device, 'connection_id', ''))}
            if any((origin, key) == network_slot or generation in connections
                   for origin, key, generation in self.onboarding):
                raise TaskError('所选槽位正在识别新板或等待恢复', 423)
            digests = {_serial_slot_digest(binding) for binding in changes}
            if network_slot is not None:
                digests.add(_slot_digest(*network_slot))
            try:
                with maintenance.operation(serial, exclusive=True) if maintenance else nullcontext():
                    revision = self._apply(edited, snapshot['revision'], native_targets={serial: assigning}
                                           if owner is not None else None, native_slots=sorted(digests))
            except TransactionError as error:
                raise TaskError(str(error), error.status) from error
            return {'ok': True, 'revision': revision}

    def execute(self, payload):
        if self.settings is None:
            raise TaskError('控制机未启用配置管理', 503)
        op = payload.get('action', 'list')
        owner = self._registry()
        if op == 'identify-serial-slot':
            if owner is None:
                raise TaskError('当前工位未启用可追踪的串口识别任务', 503)
            from .serial_slot_onboarding import start
            return start(self, payload, owner)
        if owner is not None and op == 'identify-slot':
            from .native_slot_control import start
            return start(self, payload)
        if op == 'verify-slot':
            # Reset verification needs the Go owner's exclusive USB
            # enumeration lock and its slot-verified transaction.
            if owner is None:
                raise TaskError('当前工位无法独占 USB 枚举，无法复位核对槽位', 409)
            from .native_slot_control import start
            return start(self, payload, verify=True)
        if op == 'retry-slot-save':
            # The batch and single-slot flows keep an identified board's
            # identity when the settings write fails. This retries exactly
            # that write against the current revision; the caller reviews the
            # returned saved/unsaved record. It never touches the board.
            return self._retry_slot_save(payload)
        snapshot = self.settings.snapshot(secrets=True)
        document = snapshot['configuration']['documents'].get('hardware', {})
        connections = document.get('home_assistant', {})
        with self.manager.lock:
            boards = []
            handoff_port = None
            for board in self.manager.boards.values():
                connection = getattr(board, 'connection', None)
                uart = connection if connection and connection.present else None
                if uart and board.serial == payload.get('serial'):
                    handoff_port = uart.by_path
                flash = self.manager._flash_presence.get(board.serial, {})
                boards.append({'serial': board.serial, 'label': board.label,
                               'uart': uart.dev if uart else '',
                               'flash_usb': flash.get('endpoint', '') if flash.get('connected') else ''})
            boards.sort(key=lambda row: (not row['uart'], row['label'].casefold(), row['serial']))
            serial_controllers = self._serial_controllers() if op == 'list' else {}
            pending_uarts = [{'key': device.key, 'connection_id': device.connection_id, 'port': device.dev}
                             for device in self.manager.devices.values() if op == 'list' and device.present
                             and not device.serial and not esphome_control.controller_role(device)
                             and not getattr(device, 'simulated', False) and getattr(device, 'fd', None) is not None
                             and getattr(device, 'dev', '')]
        result = {'revision': snapshot['revision'], 'connections': sorted(connections), 'boards': boards}
        if op == 'list':
            result['pending_uarts'] = sorted(pending_uarts, key=lambda row: row['port'])
            result['controllers'] = [row for url, config in sorted(connections.items())
                                     for row in controller_rows(url, config)]
            result['bindings'] = [{'origin': url, 'key': key, **v} for url, c in connections.items()
                                  for key, v in c['slots'].items()]
            numbers = self.serial_controller_numbers
            result['serial_controllers'] = [
                {'key': key, 'connection_id': device.connection_id, 'label': device.label, 'port': device.dev,
                 'slots': list(esphome_control.SLOTS), 'power_slots': list(esphome_control.POWER_SLOTS),
                 **({'number': numbers[identity]} if identity in numbers else {})}
                for key, (device, identity) in sorted(serial_controllers.items())]
            current_keys = {identity: key for key, (_, identity) in serial_controllers.items()}
            result['serial_bindings'] = []
            for serial, board in sorted(document.get('boards', {}).items()):
                binding = board.get('control', {})
                if binding.get('provider') == esphome_control.PROVIDER:
                    result['serial_bindings'].append(
                        {'serial': serial, 'controller_key': current_keys.get(binding['controller_identity'],
                                                                              binding['controller_key']),
                         'slot': binding['slot'], 'allow_agent': binding['allow_agent'],
                         'fallback': ha_slots.active_slot_for_serial(connections, serial) is not None})
            if handoff_port:
                matches = [row for row in result['bindings'] if row.get('suspended_on') == handoff_port]
                if len(matches) == 1:
                    result['handoff'] = {'origin': matches[0]['origin'], 'key': matches[0]['key']}
            return result
        revision = payload.get('revision')
        if revision in (None, ''):
            # Only scans may use the current snapshot implicitly. The scan
            # still pins this exact revision for the subsequent save.
            if op not in ('discover', 'saved'):
                raise TaskError('缺少接线版本，请先读取工位接线后再修改', 400)
        elif revision != snapshot['revision']:
            raise TaskError('接线或配置已更新，请重新打开', 409)
        if op in ('save-serial', 'remove-serial'):
            return self._edit_serial(payload, snapshot, document, owner)
        if op == 'number-serial':
            return self._number_serial_controller(payload, snapshot, document)
        if op in ('discover', 'saved'):
            url = ha_slots.origin(payload.get('origin'))
            config = connections.get(url, {})
            controller = payload.get('controller', '')
            if (not isinstance(controller, str)
                    or controller and not ha_slots.CONTROLLER_ID.fullmatch(controller)):
                raise TaskError('请选择 Home Assistant 控制器')
            supplied = payload.get('token', '')
            if op == 'saved' and (not config or supplied):
                raise TaskError('仅可查看已保存接线')
            token = supplied or (ha_slots.controller_token(config, controller) if controller else config.get('secret_token'))
            if op == 'discover' or controller:
                ha_slots.validate_token(token)
            inventory = ha_slots.inventory(url, token) if op == 'discover' else {}
            result.update(origin=url, controller=controller, controllers=controller_rows(url, config, inventory))
            saved_slots = config.get('slots', {})
            if controller:
                inventory = {key: slot for key, slot in inventory.items() if ha_slots.controller_id(key) == controller}
                saved_slots = {key: slot for key, slot in saved_slots.items() if ha_slots.controller_id(key) == controller}
                if supplied and not inventory:
                    raise TaskError('该控制器未出现在此令牌可读取的清单中，请核对设备和令牌', 409)
            elif not supplied and config.get('secret_token') and not config.get('controller_tokens'):
                # Legacy clients may still inspect and edit existing bindings with their original credential.
                inventory = {key: inventory[key] for key in saved_slots if key in inventory}
            else:
                # A registry response is an inventory preview, not authority to bind or identify its slots.
                return dict(result, scan='', slots=[])
            old = legacy_slots(document, url, inventory)
            rows = []
            for key in sorted(inventory.keys() | saved_slots.keys()):
                s = inventory.get(key) or saved_slots[key]
                binding = saved_slots.get(key) or old.get(key, {})
                rows.append({'key': key, 'slot_digest': _slot_digest(url, key),
                             'name': s['name'], 'area': s['area'], 'entities': s['entities'],
                             'timed_power': bool(s.get('power_key')),
                             'present': key in inventory, 'serial': binding.get('serial', ''),
                             'occupied_online': self._online(binding.get('serial', '')),
                             'suspended': bool(binding.get('suspended_on')), 'legacy': key in old, 'allow_agent': binding.get('allow_agent', False)})
            scan = secrets.token_hex(16)
            with self.lock:
                now = time.monotonic()
                self.scans = {k: v for k, v in self.scans.items() if v.expires > now}
                if len(self.scans) >= 32:
                    self.scans.pop(next(iter(self.scans)))
                self.scans[scan] = SlotScan(now + 600, snapshot['revision'], url, controller, token,
                                            bool(supplied), inventory, old)
            return dict(result, scan=scan, slots=rows)
        if op == 'identify-slot':
            return self.identify_slot(payload, snapshot, document, connections)
        if op != 'save':
            raise TaskError('未知接线操作')
        with (self.manager.lock if owner is not None else nullcontext()), self.lock:
            scan = self.scans.get(payload.get('scan')) if isinstance(payload.get('scan'), str) else None
            if not scan or scan.expires < time.monotonic() or scan.revision != snapshot['revision']:
                raise TaskError('槽位清单已过期，请重新检测', 409)
            if self.manager.hardware.document != document:
                raise TaskError('硬件配置另有待应用的更改，请先应用', 409)
            url, controller, inventory, old = scan.origin, scan.controller, scan.inventory, scan.legacy
            if any(origin == url and (not controller or ha_slots.controller_id(key) == controller)
                   for origin, key, _ in self.onboarding):
                raise TaskError('此控制器正在识别新板，请等待任务结束', 423)
            changes = payload.get('changes')
            if not isinstance(changes, dict) or len(changes) > 512:
                raise TaskError('槽位变更无效')
            edited = deepcopy(document)
            conn = edited.setdefault('home_assistant', {}).setdefault(url, {'slots': {}})
            slots = conn['slots']
            existing = {key: row for key, row in slots.items()
                        if not controller or ha_slots.controller_id(key) == controller}
            rotate = scan.store_token and conn.get('controller_tokens', {}).get(controller) != scan.token
            affected = {row['serial'] for row in existing.values()} if rotate else set()
            slot_keys = changes.keys() | existing.keys() | inventory.keys() if rotate else set(changes)
            touched_slots = {(url, key) for key in slot_keys}
            saved_bindings = {row['serial']: (origin, key)
                              for origin, config in connections.items() for key, row in config['slots'].items()}
            if rotate:
                conn.setdefault('controller_tokens', {})[controller] = scan.token
            assigned = set()
            for key, change in changes.items():
                if (key not in inventory and key not in existing or not isinstance(change, dict)
                        or set(change) - {'serial', 'allow_agent', 'move_from'}
                        or not isinstance(change.get('serial'), str) or type(change.get('allow_agent')) is not bool):
                    raise TaskError('请选择清单中的槽位和板卡')
                serial = change['serial']
                previous = saved_bindings.get(serial)
                move = change.get('move_from')
                if move is not None:
                    if (not serial or not isinstance(move, dict) or set(move) != {'origin', 'key'}
                            or not previous or previous == (url, key) or previous != (move['origin'], move['key'])
                            or previous[0] == url and previous[1] in changes):
                        raise TaskError('原 Home Assistant 接线已变化，请重新打开并确认移交', 409)
                    old_origin, old_key = previous
                    del edited['home_assistant'][old_origin]['slots'][old_key]
                    touched_slots.add(previous)
                elif previous and previous != (url, key):
                    cleared = changes.get(previous[1]) if previous[0] == url else None
                    if not isinstance(cleared, dict) or cleared.get('serial') == serial:
                        raise TaskError('该板仍绑定在旧的 Home Assistant 槽位，请确认移交后保存', 409)
                current = slots.pop(key, None) or old.get(key)
                if current:
                    if serial and serial != current['serial'] and self._online(current['serial']):
                        raise TaskError('该槽位的原板卡仍在线，请先从原设备页换板', 423)
                    affected.add(current['serial'])
                if key in old:
                    previous = edited['boards'][old[key]['serial']]
                    for action in old[key]['actions']:
                        previous.pop(action)
                if serial:
                    if serial in assigned:
                        raise TaskError('同一块开发板只能绑定一个 Home Assistant 槽位', 409)
                    if serial not in self.manager.boards or (owner is None and self.manager.store.has_conflict(serial)):
                        raise TaskError('请先确认板卡身份或解决序列号冲突', 409)
                    if key not in inventory:
                        if key not in existing or serial != current['serial'] or current.get('suspended_on'):
                            raise TaskError('尚未检测到此槽位，只能修改 AI 权限或解除绑定', 409)
                        slots[key] = {**current, 'allow_agent':change['allow_agent']}
                    else:
                        s = inventory[key]
                        entities = {action: entity for action, entity in s['entities'].items()
                                    if action in ('reset', 'enter-download')}
                        if not entities:
                            raise TaskError('绑定 Home Assistant 槽位需要可识别的复位或下载模式实体', 409)
                        slots[key] = dict(serial=serial, allow_agent=change['allow_agent'],
                                          name=s['name'], area=s['area'], entities=entities)
                    affected.add(serial)
                    assigned.add(serial)
            maintenance = maintenance_for(self.manager)
            if affected & self.in_use or maintenance and any(maintenance.holds(sn) for sn in affected):
                raise TaskError('所选板卡仍被任务占用，请结束后再改接线', 423)
            native_targets = {serial: serial in assigned for serial in sorted(affected)} if owner is not None else None
            native_slots = [_slot_digest(origin, key) for origin, key in sorted(touched_slots)] if owner is not None else ()
            revision = self._apply(edited, snapshot['revision'], native_targets=native_targets, native_slots=native_slots)
            self.scans.pop(payload['scan'])
            return {'ok': True, 'revision': revision}

    def identify_slot(self, payload, snapshot, document, connections):
        """Use an explicitly selected slot whose current occupant is offline."""
        from .flash_tasks import FlashActions, _discovery
        from .flash_store import FlashStore

        slot, request_id = payload.get('slot'), payload.get('request_id')
        connection_id = payload.get('connection_id')
        if connection_id is None and payload.get('key') is None and isinstance(slot, str) and slot:
            # Only the Go owner's exclusive USB enumeration lock allows an
            # identification without a preselected UART.
            raise TaskError('当前工位无法独占 USB 枚举，请先选择待识别串口', 409)
        if not all(isinstance(value, str) and value for value in (slot, request_id, connection_id)):
            raise TaskError('请选择槽位和当前串口连接')
        tasks = self.manager.tasks
        digest = tasks.store.request_digest({key: payload.get(key) for key in ('action', 'slot', 'scan', 'connection_id')})
        previous = FlashStore(self.manager.store).find_request('web', request_id, digest)
        if previous:
            return {'task': tasks.store.get(previous)}
        with self.lock:
            scan = self.scans.get(payload.get('scan')) if isinstance(payload.get('scan'), str) else None
            if (not scan or scan.expires < time.monotonic() or scan.revision != snapshot['revision']
                    or self.manager.hardware.document != document):
                raise TaskError('接线清单已变化，请重新检测槽位', 409)
            origin, token, old = scan.origin, scan.token, scan.legacy
            live = scan.inventory.get(slot, {})
            entity = live.get('entities', {}).get('enter-download')
            binding = connections.get(origin, {}).get('slots', {}).get(slot) or old.get(slot, {})
            prior_serial = binding.get('serial', '')
            if not entity:
                raise TaskError('请选择支持下载模式的槽位', 409)
            if prior_serial and self._online(prior_serial):
                raise TaskError('该槽位的原板卡仍在线，请先从原设备页换板', 423)
            if prior_serial and (prior_serial in self.in_use or maintenance_for(self.manager).holds(prior_serial)):
                raise TaskError('该槽位的原板卡仍被任务占用', 423)
        device = self.manager.resolve(payload.get('key'))
        if not device or not device.present or device.serial or device.connection_id != connection_id:
            raise TaskError('待识别串口已变化，请重新打开', 409)
        command = ha_slots.SlotAction(origin, token, slot, 'enter-download', entity, False)
        transactions = transactions_for(device)
        client_id = request_client_id(payload)

        def run(context):
            from .board_control import record_control_outcome
            receipt = {'provider': 'home-assistant', 'controller': live['name'], 'slot': live['number'],
                       'observation': 'waiting'}
            context.store.update(context.id, result={'control': receipt})
            context.stage('checking-board-control-target')

            def verified_target(identity_task=None):
                receipt['observation'] = 'usb-identity-verified'
                context.stage('board-usb-identity-verified', done=1, total=1)
                context.mark_outcome('observed')
                result = {'serial': device.serial, 'key': device.key, 'control_result': 'acknowledged', 'control': receipt}
                if identity_task:
                    result['identity_task_id'] = identity_task
                return result

            def check():
                context.check()
                if device.connection_id != connection_id or not device.present or device.stop.is_set():
                    raise TaskError('串口连接已变化，无法核对接线', 409)

            with self.lock:
                resource = (origin, slot, connection_id)
                if (any(item[:2] == resource[:2] or item[2] == connection_id for item in self.onboarding)
                        or self.manager.hardware.document != document):
                    raise TaskError('槽位正在识别或配置已变化', 423)
                self.onboarding.add(resource)
            try:
                discovery = _discovery(self.manager)
                if not discovery.argv:
                    raise TaskError('控制机未安装 USB 刷机执行器', 409)
                with transactions.actor_scope('web', client_id), transactions.begin('hardware-enter-download', 31, require_open=False):
                    check()
                    context.stage('recording-existing-usb-targets')
                    before = {target['target_generation'] for target in discovery.refresh()['targets'] if target['present']}
                    def check_before_control():
                        check()
                        if prior_serial and self._online(prior_serial):
                            raise TaskError('该槽位的原板卡已上线，未触发下载模式', 423)
                    command.run(check_before_control, outcome=lambda value: record_control_outcome(context, value, receipt))
                context.stage('checking-usb-identity')
                from .native_control_download import VERIFY_SECONDS
                seen, deadline = set(), time.monotonic() + VERIFY_SECONDS
                while time.monotonic() < deadline:
                    check()
                    for target in discovery.refresh()['targets']:
                        generation = target['target_generation']
                        if not target['present'] or generation in before or generation in seen:
                            continue
                        seen.add(generation)
                        target_id = target['target_id']
                        try:
                            probed = discovery.probe(target_id, generation)
                            row = discovery.get(target_id, generation)
                        except (TaskError, OSError) as error:
                            if getattr(error, 'recovery_task_id', None):
                                raise
                            continue
                        link = row['document'].get('uart_link') or {}
                        if link.get('connection_id') != connection_id:
                            continue
                        if link.get('state') == 'linked' and device.serial and device.serial == probed['serial']:
                            return verified_target()
                        if link.get('state') != 'paired' or probed['mode'] != 'bootrom' or probed['serial']:
                            raise TaskError('刷机 USB 与当前串口身份不一致，请核对接线', 409)
                        result = FlashActions(self.manager).backup({'target_id': target_id, 'target_generation': generation,
                            'binding_revision': 1, 'request_id': 'identify-usb-' + context.id, 'client_id': client_id},
                            None, identity_only=True)
                        if result.status != 202:
                            raise TaskError(result.payload['error'], result.status)
                        identity_task = result.payload['task']['id']
                        context.store.update(context.id, result={'identity_task_id': identity_task, 'control_result': 'acknowledged', 'control': receipt})
                        context.stage('reading-board-serial')
                        while True:
                            identity = tasks.store.get(identity_task)
                            if identity['state'] not in ('queued', 'running'):
                                break
                            time.sleep(.5)
                        check()
                        if identity['state'] != 'completed':
                            raise TaskError(identity['error'] or '未能从下载设备读取序列号', 409)
                        if not device.serial or device.serial != (identity.get('result') or {}).get('serial'):
                            raise TaskError('已读取 USB 序列号，但无法关联到当前串口', 409)
                        return verified_target(identity_task)
                    context.cancelled.wait(.5)
                raise TaskError('控制器已确认请求，尚未核实板卡的下载 USB 与串口关联。请核对两根线', 409)
            finally:
                with self.lock:
                    self.onboarding.discard(resource)

        task = tasks.start('hardware-enter-download', 'web', client_id, [{'serial': '', 'connection_id': connection_id}],
                           run, request_id=request_id, input_digest=digest, tracks_outcome=True)
        return {'task': task}
