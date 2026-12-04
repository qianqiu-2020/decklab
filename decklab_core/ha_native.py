"""Private client for the compiled Home Assistant state and service transport."""
from contextlib import contextmanager
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_START, _CONTROL_CONFLICT, _ERROR, _EXIT, _HEADER, _READY
from .native_binary import bundled_gateway
from .tasks import TaskError


_HTTP_STATUS = 19


def http_error(status):
    if status in (401, 403):
        return TaskError(f'Home Assistant 拒绝请求（HTTP {status}），请检查该控制器的令牌和权限', 403)
    return TaskError('Home Assistant 返回 HTTP %d' % status, 502)


def _require_frame(channel, data, expected):
    if channel == expected and not data:
        return
    if channel == _CONTROL_CONFLICT and not data:
        raise TaskError('槽位实体不可用，请检查控制器连接', 409)
    if channel == _HTTP_STATUS and len(data) == 3 and data.isdigit():
        raise http_error(int(data))
    if channel == _ERROR and data == b'invalid-receipt':
        raise TaskError('Home Assistant 回执无效', 502)
    raise TaskError('Home Assistant 连接失败或回执无效', 502)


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
    try:
        binary = bundled_gateway()
        supported = binary is not None and adb_native._worker.supports_home_assistant(binary)
    except (RuntimeError, OSError):
        raise TaskError('Home Assistant 连接失败或回执无效', 502) from None
    if not supported:
        yield None
        return

    deadline = time.monotonic() + action.timeout

    def check_time():
        check()
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TaskError('Home Assistant 连接失败或回执无效', 502)
        return remaining

    check_time()
    target = dict(origin=action.url, token=action.token, key=action.key, action=action.action, entity=action.entity)
    try:
        transport = NativeAdbTerminal._connect(binary, 'home-assistant-control', timeout=5, home_assistant=target)
    except OSError:
        raise TaskError('Home Assistant 连接失败或回执无效', 502) from None
    try:
        try:
            channel, data = transport._checked_frame(check_time)
        except OSError:
            raise TaskError('Home Assistant 连接失败或回执无效', 502) from None
        _require_frame(channel, data, _READY)
        transport._sock.settimeout(check_time())
        yield HomeAssistantSession(transport)
    finally:
        transport.close()
