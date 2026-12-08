"""Identify an original pending UART through one verified controller and USB reader."""
from dataclasses import dataclass, field
import time

from .request_client import request_client_id, valid_client_id
from .control_slots import _slot_digest
from .esphome_control import PROVIDER
from .flash_discovery import _encoded, _selector
from .flash_runner import BoardControl, FlashBinding, SerialEndpoint, executor_capabilities
from .flash_store import validate_request
from .ha_slots import SlotAction
from .native_flash_identity import EEPROMTask
from .tasks import RegistryOutcomeUnknown, TaskError
from .transactions import transactions_for

TASK_KIND = 'hardware-enter-download'


@dataclass
class SlotConsole:
    manager: object
    device: object
    connection_id: str
    stop: object
    parent: object = field(default=None, repr=False)

    def check(self):
        if self.parent is not None:
            self.parent.check()
        device = self.device
        with self.manager.lock:
            if (self.manager.devices.get(device.by_path) is not device or not device.present or device.fd is None
                    or device.stop is not self.stop or self.stop.is_set() or device.serial
                    or getattr(device, 'simulated', False) is True
                    or device.connection_id != self.connection_id):
                raise TaskError('待识别串口已变化，无法核对接线', 409)


@dataclass
class LinkProbe:
    discovery: object
    console: SlotConsole

    @property
    def connection_id(self):
        return self.console.connection_id

    def record_verified(self):
        self.console.parent.stage('reading-board-serial')

    def __call__(self, binding, check, *, allow_bootrom=False):
        links = self.discovery.manager.console_links
        token = links.start()
        try:
            self.console.check()
            probe = self.discovery.executor.discover(self.discovery.argv, probe=True, device=binding.device,
                                                      check=check, link_token=token)
            items = probe.get('devices') if isinstance(probe, dict) else None
            if (not isinstance(items, list) or len(items) != 1 or not isinstance(items[0], dict)
                    or _selector(items[0].get('device')) != binding.device):
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            item = items[0]
            # BootROM firmware can be silent. Before reading any board
            # identity, the loader must prove that USB and UART reach the
            # same board. The staging step only loads RAM.
            if allow_bootrom and item.get('mode') == 'bootrom':
                return item
            if item.get('link_sent') is not True:
                raise TaskError('无法核实当前 USB 下载设备的串口回显', 409)
            console = links.finish(token, settle=1.0)
            if len(console) != 1 or console[0] is not self.console.device:
                raise TaskError('未在原串口收到此 USB 设备的唯一回显，请核对接线', 409)
            self.console.check()
            check()
            return item
        finally:
            links.cancel(token)


def start(slots, payload):
    if set(payload) - {'action', 'actor', 'key', 'scan', 'slot', 'revision', 'request_id', 'connection_id', 'client_id'}:
        raise TaskError('槽位识别请求无效')
    slot, scan_id, connection = (payload.get(name) for name in ('slot', 'scan', 'connection_id'))
    request_id, client = payload.get('request_id'), request_client_id(payload)
    if (not all(isinstance(value, str) and value for value in (slot, scan_id, connection))
            or not valid_client_id(client)):
        raise TaskError('请选择槽位和当前串口连接')
    manager = slots.manager
    tasks = manager.tasks
    owner = tasks.registry_owner
    digest = tasks.store.request_digest({key: payload.get(key) for key in ('action', 'slot', 'scan', 'connection_id')})
    validate_request(request_id, digest)

    def replay():
        original = owner.match_board_request('web', request_id, digest)
        if original:
            return {'task': tasks.store.get(original)}

    previous = replay()
    if previous:
        return previous
    snapshot = slots.settings.snapshot(secrets=True)
    document = snapshot['configuration']['documents'].get('hardware', {})
    if payload.get('revision') != snapshot['revision']:
        previous = replay()
        if previous:
            return previous
        raise TaskError('接线或配置已更新，请重新打开', 409)
    with manager.lock, slots.lock:
        previous = replay()
        if previous:
            return previous
        scan = slots.scans.get(scan_id)
        if (not scan or scan.expires < time.monotonic() or scan.revision != snapshot['revision']
                or manager.hardware.document != document):
            raise TaskError('接线清单已变化，请重新检测槽位', 409)
        origin, token, old = scan.origin, scan.token, scan.legacy
        live = scan.inventory.get(slot, {})
        entity = live.get('entities', {}).get('enter-download')
        if not entity:
            raise TaskError('请选择支持下载模式的槽位', 409)
        saved = document.get('home_assistant', {}).get(origin, {}).get('slots', {}).get(slot) or old.get(slot, {})
        prior = saved.get('serial', '')
        if prior and (slots._online(prior) or prior in slots.in_use):
            raise TaskError('该槽位的原板卡在线或仍被任务占用', 423)
        device = manager.resolve(payload.get('key') or '')
        if device is None:
            raise TaskError('待识别串口已变化，请重新打开', 409)
        console = SlotConsole(manager, device, connection, device.stop)
        console.check()
        command = SlotAction(origin, token, slot, 'enter-download', entity, False)
        controller = {'slot_digest': _slot_digest(origin, slot), 'prior_serial': prior,
                      'controller': live['name'], 'slot_number': live['number']}

    def check_wiring():
        with manager.lock, slots.lock:
            if (manager.hardware.document != document
                    or slots.settings.snapshot()['revision'] != snapshot['revision']):
                raise TaskError('接线清单已变化，未发送控制请求', 409)
            if prior and (slots._online(prior) or prior in slots.in_use):
                raise TaskError('该槽位的原板卡已上线或被占用，未发送控制请求', 423)

    def send(check, outcome, transport):
        command.run(check, outcome=outcome)

    return start_download(console, controller, client, request_id, digest, check_wiring, send, replay)


def start_download(console, controller, client, request_id, digest, check_wiring, send, replay, *, endpoint=None):
    from .flash_tasks import _discovery

    manager, device, connection = console.manager, console.device, console.connection_id
    tasks = manager.tasks
    transactions = transactions_for(device)
    transactions.check_owner('web', client)
    if device.operation_lock.locked() or device.file_transfer.active:
        raise TaskError('待识别串口正在使用，请结束后重试', 423)
    discovery = _discovery(manager)
    if not discovery.argv or 'eeprom_identity' not in (executor_capabilities(discovery.argv) or ()):
        raise TaskError('请安装支持板载身份读取的刷机执行器', 409)
    provider = controller.get('provider', 'home-assistant')

    def run(context):
        console.parent = context
        receipt = {'provider': provider, 'controller': controller['controller'],
                   'slot': controller['slot_number'], 'observation': 'not-checked'}
        context.store.update(context.id, result={'control': receipt})
        context.stage('checking-board-control-target')

        def check_before_control():
            console.check()
            check_wiring()

        def transport(channel):
            receipt['transport'] = channel
            context.store.update(context.id, result={'control': receipt})

        def outcome(value):
            if value == 'issued':
                check_before_control()
                context.stage('sending-board-control', endpoint)
                context.issued()
            elif value == 'written' and provider == PROVIDER:
                receipt['serial_written'] = True
                context.store.update(context.id, result={'control': receipt, 'control_result': value})
            elif value == 'acknowledged':
                receipt['acknowledged'] = True
                context.store.update(context.id, result={'control': receipt, 'control_result': value}, outcome=value)
                context.stage('board-controller-acknowledged', endpoint)
            else:
                context.mark_outcome(value)

        with transactions.actor_scope('web', client), \
                transactions.task_scope(context.cancelled, connection, console.stop, task_id=context.id), \
                transactions.begin(TASK_KIND, 31, expected_connection=connection) as lease:
            def check_dispatch():
                lease.check()
                check_before_control()

            check_dispatch()
            context.stage('recording-existing-usb-targets')
            before = {(row['target_id'], row['target_generation']) for row in _targets(discovery)}
            send(check_dispatch, outcome, transport)
            if not receipt.get('acknowledged'):
                raise TaskError('未收到控制器的下载模式确认，请核对原任务和板卡状态', 502)
        context.stage('checking-usb-identity')
        target = _wait_for_new_target(discovery, console, before)
        binding = FlashBinding('', 1, '', {}, BoardControl(), SerialEndpoint('none'), 'auto-' + target['id'],
                               discovery.argv, _selector(target['document']['device']), target_id=target['id'],
                               target_generation=target['generation'])
        read = EEPROMTask(discovery, binding, 'web', link_probe=LinkProbe(discovery, console))
        console.check()
        read.call('accept', client_id=client, target_id=target['id'], generation=target['generation'],
                  selector=_encoded(binding.device), request_id='identify-usb-' + context.id,
                  input_digest=tasks.store.request_digest({'parent': context.id, 'generation': target['generation']}),
                  parent_task_id=context.id)
        # One drain-tracked worker owns both the controller and its reader.
        # The reader still has its own durable receipt and USB holds.
        read.run(context)
        reader = tasks.store.get(read.task_id)
        result = reader.get('result') or {}
        if reader['state'] != 'completed' or not result.get('serial') or result.get('target_generation') != read.generation:
            raise TaskError(reader.get('error') or '未能核实下载设备的板载序列号', 409)
        _targets(discovery)
        console.check()
        manager.bind_linked_console(device, result['serial'], connection, slot_task=context.id)
        return {'ok': True, 'action': 'enter-download', 'control': receipt, 'control_result': 'acknowledged'}

    try:
        task = tasks.start_board(TASK_KIND, 'web', client, '', run, request_id=request_id,
                                 input_digest=digest, connection_id=connection, tracks_outcome=True, slot_control=controller)
    except RegistryOutcomeUnknown:
        task = replay()
        if task:
            return task
        raise
    return {'task': task}


def _targets(discovery):
    scan = discovery.refresh()
    if not scan['available']:
        raise TaskError(scan.get('reason') or '无法刷新刷机 USB，请核对接线', 503)
    return [target for target in scan['targets'] if target['present']]


def _wait_for_new_target(discovery, console, before):
    deadline = time.monotonic() + 15
    while True:
        console.check()
        rows = _targets(discovery)
        new = [(row['target_id'], row['target_generation']) for row in rows
               if (row['target_id'], row['target_generation']) not in before]
        if len(new) > 1:
            console.parent.stage('slot-usb-observation-stopped')
            raise TaskError('发现多个新下载设备，未自动关联，请核对 USB 接线', 409)
        if new:
            return discovery.get(*new[0])
        if time.monotonic() >= deadline:
            console.parent.stage('slot-usb-observation-stopped')
            raise TaskError('控制器已确认，但未发现新的下载设备，请核对 USB 接线', 409)
        console.parent.cancelled.wait(.25)
