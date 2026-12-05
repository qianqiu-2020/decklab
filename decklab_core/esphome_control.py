"""Use the collector's existing USB UART to control a verified ESPHome unit."""
from dataclasses import dataclass, field
import re
import time

from .tasks import TaskError


PROVIDER = 'esphome-board'
SLOTS = (0, 1, 2, 3)
POWER_SLOTS = (0,)
POWER_DURATIONS = {'wake': 1, 'power-on': 3, 'power-off': 8}
STATUS = re.compile(r'b0=[01] b1=[01] b2=[01] b3=[01]')
IDENTITY = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}')


def controller_role(device):
    role = getattr(device, 'controller_role', None)
    return role if isinstance(role, dict) and role.get('provider') == PROVIDER else {}


def serial_command(action, slot):
    if type(slot) is int and slot in SLOTS:
        if action == 'reset':
            return f'reset {slot}', 1.0
        if action == 'enter-download':
            return f'fastboot {slot}', 1.0
        if slot in POWER_SLOTS and action in POWER_DURATIONS:
            duration = POWER_DURATIONS[action]
            return f'power {slot} {duration}', duration + 1.0
    raise ValueError('串口控制器不支持该槽位或动作')


def command_acknowledged(command, line):
    receipt = 'ok: ' + command
    return line == receipt or (command.startswith('power ') and line == receipt + '.0s')


def actions(config):
    allowed = {'provider', 'controller_key', 'controller_identity', 'slot', 'allow_agent', 'fallback'}
    key, identity, slot, agent = (config.get(k) for k in ('controller_key', 'controller_identity', 'slot', 'allow_agent'))
    if (set(config) - allowed or not isinstance(key, str) or not 1 <= len(key) <= 256 or not key.isprintable()
            or not isinstance(identity, str) or not IDENTITY.fullmatch(identity)
            or type(slot) is not int or slot not in SLOTS or type(agent) is not bool):
        raise ValueError('请选择已核实的串口控制器、槽位和授权')
    fallback = config.get('fallback')
    if fallback is not None:
        from .ha_slots import origin
        if (not isinstance(fallback, dict) or set(fallback) != {'origin', 'key'}
                or origin(fallback.get('origin')) != fallback['origin']
                or not isinstance(fallback['key'], str)
                or not re.fullmatch(r'[a-zA-Z0-9_-]{1,100}/' + str(slot), fallback['key'])):
            raise ValueError('请选择同一个控制器的 Home Assistant 槽位兜底')
    supported = ('reset', 'enter-download', *POWER_DURATIONS) if slot == 0 else ('reset', 'enter-download')
    return {action: SerialControllerAction(key, identity, slot, action, agent) for action in supported}


@dataclass(frozen=True)
class SerialControllerAction:
    controller_key: str
    controller_identity: str
    slot: int
    action: str
    allow_agent: bool
    fallback: object = field(default=None, repr=False)
    provider = PROVIDER
    timeout = 35
    exclusive_serial = False

    def bind(self, device):
        return BoundSerialController(self, device.manager)

    def fallback_for(self, actor):
        if self.fallback is not None and (actor == 'web' or self.fallback.allow_agent):
            return self.fallback
        return None


class SerialUnavailable(TaskError):
    """A transport preflight failed before the action could be sent."""


class PowerKeyBusy(TaskError):
    """The controller rejected this power request before pressing the key."""

    message = '电源键仍在执行上一次操作，请等按键释放后再试。'

    def __init__(self):
        super().__init__('esphome-power-key-busy', 423)


def wait_line(device, offset, timeout, check, expected, *, action=False):
    deadline = time.monotonic() + timeout
    while True:
        check()
        text = device._since(offset)
        for line in text.split('\n')[:-1]:
            line = line.rstrip('\r')
            if expected(line):
                return True
            if action and line.startswith('err:'):
                raise TaskError('串口控制器未确认请求，请核对原任务', 502)
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            return False
        with device.cv:
            device.cv.wait(min(remaining, .05))


@dataclass(frozen=True)
class BoundSerialController:
    route: SerialControllerAction
    manager: object

    def matching_device(self):
        route = self.route
        with self.manager.lock:
            devices = list(self.manager.devices.values())
            candidates = [device for device in devices if device.present and device.fd is not None
                          and not device.stop.is_set()
                          and controller_role(device).get('controller_identity') == route.controller_identity]
            if len(candidates) > 1:
                raise TaskError('检测到重复的串口控制器身份，请核对 USB 接线', 409)
            if candidates:
                return candidates[0]
            if any(device.key == route.controller_key and device.present and device.fd is not None
                   for device in devices):
                raise TaskError('原 USB 接线仍有设备，但控制器身份未核实', 409)
        raise SerialUnavailable('串口控制器未连接', 503)

    def run(self, check, cleanup_failed=None, outcome=None, *, actor='web', transport=None):
        try:
            return self.run_serial(check, outcome, transport)
        except SerialUnavailable:
            fallback = self.route.fallback_for(actor)
            if fallback is None:
                raise
            check()
            transport('home-assistant')
            fallback.run(check, cleanup_failed, outcome)
            return {}

    def run_serial(self, check, outcome, transport):
        from .transactions import transactions_for

        device = self.matching_device()
        route = self.route
        generation = device.connection_id
        command, confirm_timeout = serial_command(route.action, route.slot)
        check()
        with transactions_for(device).begin('board-controller', confirm_timeout + 6,
                                            expected_connection=generation) as lease:
            def verify_link():
                check()
                lease.check()
                if controller_role(device).get('controller_identity') != route.controller_identity:
                    raise TaskError('串口控制器身份已变化', 409)

            verify_link()
            offset = device.now_off()
            if not device._write('status\n')[0] or not wait_line(device, offset, 1.5, verify_link, STATUS.fullmatch):
                raise SerialUnavailable('串口控制器未回复状态，未发送板卡控制命令', 503)
            verify_link()
            offset = device.now_off()
            transport('serial')
            outcome('issued')
            if not device._write(command + '\n')[0]:
                raise TaskError('串口写入结果未知，请核对原任务和设备', 502)
            lease.input_written = True
            outcome('written')

            def match_reply(line):
                if route.action in POWER_DURATIONS and line == 'err: power key busy':
                    raise PowerKeyBusy()
                return command_acknowledged(command, line)

            if wait_line(device, offset, confirm_timeout, verify_link, match_reply, action=True):
                outcome('acknowledged')
            return {}
