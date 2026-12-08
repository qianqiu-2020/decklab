"""Identify a pending UART through the serial controller's download mode."""
from .request_client import request_client_id, valid_client_id
from . import esphome_control
from .control_slots import _serial_slot_digest
from .flash_store import validate_request
from .native_slot_control import SlotConsole, start_download
from .task_actions import TaskActions
from .tasks import TaskError


def start(slots, payload, owner):
    fields = {'action', 'actor', 'key', 'connection_id', 'client_id', 'request_id',
              'revision', 'controller_key', 'controller_connection_id', 'slot'}
    key, connection, controller_key, controller_connection, revision = (
        payload.get(name) for name in ('key', 'connection_id', 'controller_key', 'controller_connection_id', 'revision'))
    slot, client = payload.get('slot'), request_client_id(payload)
    if (set(payload) - fields or not all(isinstance(value, str) and value
            for value in (key, connection, controller_key, controller_connection, revision))
            or type(slot) is not int or slot not in esphome_control.SLOTS or not valid_client_id(client)):
        raise TaskError('请选择当前待识别串口和控制器槽位')
    manager = slots.manager
    actions = TaskActions(manager)
    request = dict(payload, kind='identify', serial='')
    digest = actions.tasks.store.request_digest(actions._request_input(request))
    request_id = payload.get('request_id')
    validate_request(request_id, digest)

    def replay():
        original = owner.match_board_request('web', request_id, digest)
        if original:
            return {'task': actions.tasks.store.get(original)}

    previous = replay()
    if previous:
        return previous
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
        check_wiring()
    command = esphome_control.SerialControllerAction(controller_key, identity, slot, 'enter-download', False).bind(device)
    controller_info = {
        'provider': esphome_control.PROVIDER, 'controller': identity, 'prior_serial': '', 'slot_number': slot,
        'slot_digest': _serial_slot_digest({'controller_identity': identity, 'slot': slot}),
    }
    endpoint = controller.dev.rsplit('/', 1)[-1] + ':slot-' + str(slot)

    def send(check, outcome, transport):
        command.run(check, outcome=outcome, actor='web', transport=transport)

    return start_download(console, controller_info, client, request_id, digest, check_wiring, send, replay, endpoint=endpoint)
