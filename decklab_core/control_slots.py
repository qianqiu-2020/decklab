"""Owner setup and atomic live updates to the existing hardware document."""
from contextlib import contextmanager, nullcontext
from copy import deepcopy
from dataclasses import dataclass, field
from pathlib import PurePath
import hashlib
import secrets
import threading
import time

from . import ha_slots
from .board_maintenance import maintenance_for
from .hardware import HardwareBook
from .tasks import TaskError
from .transactions import transactions_for


def _slot_digest(origin, key):
    return hashlib.sha256((origin + '\0' + key).encode('utf-8')).hexdigest()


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
        self.settings = None
        self.lock = threading.RLock()
        self.in_use = set()
        self.onboarding = set()
        self.scans = {}
        self.active_revision = None

    @contextmanager
    def using(self, serial, action, command):
        # Reserve just this board. Other controllers/slots can operate concurrently.
        with self.lock:
            if self.manager.hardware.boards.get(serial, {}).get(action) != command:
                raise TaskError('板卡接线已变化，请重新核对', 409)
            if serial in self.in_use:
                raise TaskError('板卡控制任务正在运行', 423)
            self.in_use.add(serial)
        try:
            yield
        finally:
            with self.lock:
                self.in_use.discard(serial)

    def _registry(self):
        owner = getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None)
        return owner if getattr(owner, 'supports_board', False) else None

    def _apply(self, edited, revision, *, native_targets=None, native_slots=()):
        active = HardwareBook(edited)
        document = {'version': 1, 'documents': {'hardware': edited}}

        def activate(saved_revision):
            self.manager.hardware = active
            if self.active_revision == revision:
                self.active_revision = saved_revision

        if native_targets is not None:
            owner = self._registry()

            def commit(persist):
                # Keep the file CAS and the live provider update in the same
                # owner admission window. The callback cannot call the owner.
                owner.commit_control_wiring(native_targets, native_slots, lambda: activate(persist()))

            saved = self.settings.save(document, revision, commit=commit)
        else:
            saved = self.settings.save(document, revision)
            activate(saved['revision'])
        return saved['revision']

    def unbind(self, serial, *, restore_on_rejection=False):
        """An explicit board change empties the old board's control slot."""
        with self.lock:
            book = self.manager.hardware
            if not any(s['serial'] == serial for c in book.document.get('home_assistant', {}).values()
                       for s in c['slots'].values()):
                return
            if serial in self.in_use:
                raise TaskError('控制器动作正在执行，请稍后换板', 423)
            if self.settings is None:
                raise TaskError('控制机未启用配置管理', 503)
            snapshot = self.settings.snapshot(secrets=True)
            edited = deepcopy(snapshot['configuration']['documents'].get('hardware', {}))
            if edited != book.document:
                raise TaskError('硬件配置另有待应用的更改，请先应用', 409)
            for c in edited['home_assistant'].values():
                for key in [key for key, slot in c['slots'].items() if slot['serial'] == serial]:
                    del c['slots'][key]
            revision = self._apply(edited, snapshot['revision'])
            if restore_on_rejection:
                return lambda: self._apply(book.document, revision)

    def _online(self, serial):
        board = self.manager.boards.get(serial)
        connection = getattr(board, 'connection', None)
        flash = self.manager._flash_presence.get(serial, {})
        return bool(connection and connection.present or flash.get('connected') and time.time() - flash.get('seen', 0) <= 15)

    def execute(self, payload):
        if self.settings is None:
            raise TaskError('控制机未启用配置管理', 503)
        op = payload.get('action', 'list')
        owner = self._registry()
        if owner is not None and op == 'identify-slot':
            from .native_slot_control import start
            return start(self, payload)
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
        result = {'revision': snapshot['revision'], 'connections': sorted(connections), 'boards': boards}
        if op == 'list':
            result['controllers'] = [row for url, config in sorted(connections.items())
                                     for row in controller_rows(url, config)]
            result['bindings'] = [{'origin': url, 'key': key, **v} for url, c in connections.items()
                                  for key, v in c['slots'].items()]
            if handoff_port:
                matches = [row for row in result['bindings'] if row.get('suspended_on') == handoff_port]
                if len(matches) == 1:
                    result['handoff'] = {'origin': matches[0]['origin'], 'key': matches[0]['key']}
            return result
        if payload.get('revision') != snapshot['revision']:
            raise TaskError('接线或配置已更新，请重新打开', 409)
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
                rows.append({'key': key, 'name': s['name'], 'area': s['area'], 'entities': s['entities'],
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
            slot_keys = changes.keys() | existing.keys() | inventory.keys() if rotate else changes.keys()
            if rotate:
                conn.setdefault('controller_tokens', {})[controller] = scan.token
            assigned = set()
            for key, change in changes.items():
                if (key not in inventory and key not in existing or not isinstance(change, dict)
                        or not isinstance(change.get('serial'), str) or type(change.get('allow_agent')) is not bool):
                    raise TaskError('请选择清单中的槽位和板卡')
                serial = change['serial']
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
                    if key not in inventory:
                        raise TaskError('尚未检测到此槽位，只能解除绑定', 409)
                    if serial not in self.manager.boards or (owner is None and self.manager.store.has_conflict(serial)):
                        raise TaskError('请先确认板卡身份或解决序列号冲突', 409)
                    s = inventory[key]
                    slots[key] = dict(serial=serial, allow_agent=change['allow_agent'],
                                      name=s['name'], area=s['area'], entities=s['entities'])
                    affected.add(serial)
                    assigned.add(serial)
            maintenance = maintenance_for(self.manager)
            if affected & self.in_use or maintenance and any(maintenance.holds(sn) for sn in affected):
                raise TaskError('所选板卡仍被任务占用，请结束后再改接线', 423)
            native_targets = {serial: serial in assigned for serial in sorted(affected)} if owner is not None else None
            native_slots = [_slot_digest(url, key) for key in sorted(slot_keys)] if owner is not None else ()
            revision = self._apply(edited, snapshot['revision'], native_targets=native_targets, native_slots=native_slots)
            self.scans.pop(payload['scan'])
            return {'ok': True, 'revision': revision}

    def identify_slot(self, payload, snapshot, document, connections):
        """Use an explicitly selected slot whose current occupant is offline."""
        from .flash_tasks import FlashActions, _discovery
        from .flash_store import FlashStore

        slot, request_id = payload.get('slot'), payload.get('request_id')
        connection_id = payload.get('connection_id')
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
        client_id = payload.get('client_id', '')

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
                seen, deadline = set(), time.monotonic() + 15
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
