"""Private client for the compiled Home Assistant discovery and control transport."""
from contextlib import contextmanager
import json
import logging
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_START, _CONTROL_CONFLICT, _ERROR, _EXIT, _HEADER, _READY
from .native_binary import bundled_gateway
from .tasks import ControllerUnreachable, SlotEntityUnavailable, TaskError


_HTTP_STATUS = 19
_INVENTORY_DATA = 24
_MAX_REGISTRY = 8 * 1024 * 1024
_REGISTRY_ERROR = '无法读取 Home Assistant 控制器清单，请检查地址和连接'


def close_transport(transport):
    """A close error cannot change the response or replace a request failure."""
    try:
        transport.close()
    except OSError:
        logging.getLogger(__name__).warning('Failed to close Home Assistant transport')


def http_error(status):
    if status in (401, 403):
        return TaskError(f'Home Assistant 拒绝请求（HTTP {status}），请检查该控制器的令牌和权限', 403)
    return TaskError('Home Assistant 返回 HTTP %d' % status, 502)


def _require_frame(channel, data, expected):
    if channel == expected and not data:
        return
    if channel == _CONTROL_CONFLICT and not data:
        conflict = SlotEntityUnavailable if expected == _READY else TaskError
        raise conflict('槽位实体不可用，请检查控制器连接', 409)
    if channel == _HTTP_STATUS and len(data) == 3 and data.isdigit():
        raise http_error(int(data))
    if channel == _ERROR and data == b'invalid-receipt':
        raise TaskError('Home Assistant 回执无效', 502)
    failure = ControllerUnreachable if expected == _READY else TaskError
    raise failure('Home Assistant 连接失败或回执无效', 502)


def home_assistant_registries(origin, token):
    """Return None only if an older worker cannot handle discovery."""
    try:
        binary = bundled_gateway()
        if binary is None or not adb_native._worker.supports_home_assistant_inventory(binary):
            return None
        transport = NativeAdbTerminal._connect(binary, 'home-assistant-inventory', timeout=5,
                                                 home_assistant={'origin': origin, 'token': token})
    except (RuntimeError, OSError):
        raise ControllerUnreachable(_REGISTRY_ERROR, 502) from None

    deadline = time.monotonic() + 13  # The worker's discovery deadline is 12 seconds.

    def remaining():
        seconds = deadline - time.monotonic()
        if seconds <= 0:
            raise TimeoutError()
        return seconds

    try:
        results, raw = [], bytearray()
        while True:
            channel, data = transport._checked_frame(remaining)
            if channel == _ERROR and data == b'registry-denied':
                raise TaskError('Home Assistant 拒绝认证或读取注册表，请检查令牌权限', 502)
            if channel == _EXIT and not data and len(results) == 3 and not raw:
                return results
            if len(results) >= 3:
                raise ValueError()
            if channel == _INVENTORY_DATA and data and len(raw) + len(data) <= _MAX_REGISTRY:
                raw.extend(data)
                continue
            if channel != _READY or data or not raw:
                raise ValueError()
            registry = json.loads(raw)
            if not isinstance(registry, list):
                raise ValueError()
            results.append(registry)
            raw.clear()
    except TaskError:
        raise
    except (OSError, ValueError, RecursionError):
        raise ControllerUnreachable(_REGISTRY_ERROR, 502) from None
    finally:
        close_transport(transport)


class HomeAssistantSession:
    def __init__(self, transport):
        self.transport = transport

    def execute(self):
        try:
            self.transport._sock.sendall(_HEADER.pack(_COMMAND_START, 0))
            # The existing task checks cancellation after recording an ACK
            # when the controller already accepted the issued service call.
            channel, data = self.transport._read_frame(raise_remote_error=False)
        except OSError:
            raise TaskError('Home Assistant 连接失败或回执无效', 502) from None
        _require_frame(channel, data, _EXIT)


@contextmanager
def home_assistant_session(action, check):
    from .ha_slots import POWER_KEY

    try:
        binary = bundled_gateway()
        supported = binary is not None and adb_native._worker.supports_home_assistant(binary)
        if supported and POWER_KEY.fullmatch(action.entity):
            supported = adb_native._worker.supports_home_assistant_timed_power(binary)
    except (RuntimeError, OSError):
        raise ControllerUnreachable('Home Assistant 连接失败或回执无效', 502) from None
    if not supported:
        yield None
        return

    deadline = time.monotonic() + action.timeout

    def check_time():
        check()
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ControllerUnreachable('Home Assistant 连接失败或回执无效', 502)
        return remaining

    check_time()
    target = dict(origin=action.url, token=action.token, key=action.key, action=action.action, entity=action.entity)
    try:
        transport = NativeAdbTerminal._connect(binary, 'home-assistant-control', timeout=5, home_assistant=target)
    except (RuntimeError, OSError):
        raise ControllerUnreachable('Home Assistant 连接失败或回执无效', 502) from None
    try:
        try:
            channel, data = transport._checked_frame(check_time)
            _require_frame(channel, data, _READY)
            transport._sock.settimeout(check_time())
        except OSError:
            raise ControllerUnreachable('Home Assistant 连接失败或回执无效', 502) from None
        yield HomeAssistantSession(transport)
    finally:
        close_transport(transport)
