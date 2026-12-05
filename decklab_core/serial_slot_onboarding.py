"""Use a chosen serial controller slot to identify a still-unregistered board."""
import time

from . import esphome_control
from .actions import valid_client_id
from .control_slots import _serial_slot_digest
from .flash_store import validate_request
from .native_slot_control import SlotConsole
from .protocol import RE_LOGIN, RE_PROMPT
from .task_actions import TaskActions
from .tasks import TaskError
from .transactions import transactions_for


PROMPT = rf'(?m)(?:{RE_LOGIN}\s*$|{RE_PROMPT})'
LINUX_BOOT = r'^\[\s*\d+\.\d+\]\s+(?:Linux version |earlycon:)'


def start(slots, payload, owner):
    fields = {'action', 'actor', 'key', 'connection_id', 'client_id', 'request_id',
              'revision', 'controller_key', 'controller_connection_id', 'slot'}
    key, connection, controller_key, controller_connection, revision = (
        payload.get(name) for name in ('key', 'connection_id', 'controller_key', 'controller_connection_id', 'revision'))
    slot, client = payload.get('slot'), payload.get('client_id', '')
    if (set(payload) - fields or not all(isinstance(value, str) and value
            for value in (key, connection, controller_key, controller_connection, revision))
            or type(slot) is not int or slot not in esphome_control.SLOTS or not valid_client_id(client)):
        raise TaskError('请选择当前待识别串口和控制器槽位')
    manager = slots.manager
    actions = TaskActions(manager)
    request = dict(payload, kind='identify', serial='')
    digest = actions.tasks.store.request_digest(actions._request_input(request))
    validate_request(payload.get('request_id'), digest)
    original = owner.match_board_request('web', payload['request_id'], digest, kind='identify')
    if original:
        return {'task': actions.tasks.store.get(original)}
    snapshot = slots.settings.snapshot(secrets=True)
    document = snapshot['configuration']['documents'].get('hardware', {})
    if revision != snapshot['revision']:
        raise TaskError('接线或配置已更新，请重新打开', 409)
    with manager.lock, slots.lock:
        device = manager.resolve(key)
        selected = slots._serial_controllers().get(controller_key)
        if device is None or selected is None or selected[0].connection_id != controller_connection:
            raise TaskError('开发板串口或控制器连接已变化，请重新打开', 409)
        controller, identity = selected
        console = SlotConsole(manager, device, connection, device.stop)

        def check_wiring():
            console.check()
            with manager.lock, slots.lock:
                current = slots._serial_controllers().get(controller_key)
                if (device is controller or esphome_control.controller_role(device)
                        or current != selected or controller.connection_id != controller_connection):
                    raise TaskError('请在被控板卡的原串口上选择另一个已识别的串口控制器', 409)
                if manager.hardware.document != document or slots.settings.snapshot()['revision'] != revision:
                    raise TaskError('接线或配置已更新，请重新打开', 409)
                if any(route.controller_identity == identity and route.slot == slot
                       for route in manager.hardware.serial_controller_routes.values()):
                    raise TaskError('串口控制器槽位已绑定其他板卡，请先核对原接线', 423)
                if device.profile.probe == 'manual':
                    raise TaskError('当前串口未启用设备识别，请先选择探测模式', 409)

        check_wiring()
    command = esphome_control.SerialControllerAction(controller_key, identity, slot, 'reset', False).bind(device)
    slot_digest = _serial_slot_digest({'controller_identity': identity, 'slot': slot})
    endpoint = controller.dev.rsplit('/', 1)[-1] + ':slot-' + str(slot)

    def reset(context):
        console.parent = context
        transactions = transactions_for(device)
        with transactions.begin('slot-uart-reset', 95, expected_connection=connection) as lease:
            start_offset = None
            acknowledged = False

            def check():
                lease.check()
                check_wiring()

            def outcome(value):
                nonlocal start_offset, acknowledged
                if value == 'issued':
                    check()
                    context.issued()
                    context.stage('sending-slot-reset', endpoint, total=1)
                    start_offset = device.now_off()
                elif value == 'acknowledged':
                    acknowledged = True
                    context.stage('waiting-slot-boot', endpoint, total=1)

            command.run(check, outcome=outcome, actor='web', transport=lambda _channel: None)
            if not acknowledged:
                raise TaskError('未收到串口控制器的复位确认，请核对原任务和板卡状态', 502)
            boot = device._wait(start_offset, rf'{PROMPT}|(?P<linux>{LINUX_BOOT})', 85)
            if not boot:
                raise TaskError('串口控制器已确认复位，但原串口未收到系统启动输出', 409)
            if boot.group('linux'):
                # Some images only print the login prompt after Enter. Let
                # Linux finish booting, then let the usual probe open its shell.
                settle = min(30, lease.deadline - time.monotonic() - 1)
                if settle > 0:
                    device._wait(start_offset, PROMPT, settle)
            check()

    admitted = actions.start(request, device, 'web', slot_reset=(slot_digest, reset))
    if admitted.status != 202:
        error = TaskError(admitted.payload.get('error', '无法启动复位识别'), admitted.status)
        if blocker := admitted.payload.get('blocking_task_id'):
            error.blocking_task_id = blocker
        raise error
    return {'task': admitted.payload['task']}
