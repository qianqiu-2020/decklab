"""Authenticated loopback client for the compiled Redfish provider."""
from contextlib import contextmanager
import json
import select
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_START, _EXIT, _HEADER, _READY
from .native_binary import bundled_gateway
from .tasks import TaskError


_CONFLICT = 17
_CONFLICTS = {
    b'Redfish system identity changed',
    b'Redfish system or chassis mapping changed',
    b'Redfish chassis identity changed',
    b'Redfish system does not advertise the requested reset type',
}


class RedfishSession:
    def __init__(self, transport, check, deadline):
        self.transport = transport
        self.check = check
        self.deadline = deadline

    def _read(self, size):
        sock = self.transport._sock
        result = bytearray()
        while len(result) < size:
            self.check()
            remaining = self.deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError()
            if select.select([sock], [], [], min(.1, remaining))[0]:
                chunk = sock.recv(size - len(result))
                if not chunk:
                    raise ConnectionError()
                result.extend(chunk)
        return bytes(result)

    def _receive(self):
        channel, data = self.transport._read_frame(raise_remote_error=False, read=self._read)
        self.check()
        if channel == _CONFLICT and data in _CONFLICTS:
            raise TaskError(data.decode('ascii'), 409)
        return channel, data

    def inspect(self, target):
        channel, data = self._receive()
        if channel != _READY:
            raise ConnectionError()
        info = json.loads(data)
        system_uuid, actions, state = info['system_uuid'], info['actions'], info['power_state']
        if (not isinstance(system_uuid, str) or not isinstance(actions, list)
                or any(name not in target.actions for name in actions) or not isinstance(state, str)):
            raise ValueError('invalid Redfish worker response')
        return {'provider': 'redfish', 'reachable': True, 'system_uuid': system_uuid,
                'resource_id': 'redfish:' + system_uuid if system_uuid else target.resource_id,
                'power_state': state, 'actions': actions, 'checked_at': time.time()}

    def power(self):
        self.transport._sock.sendall(_HEADER.pack(_COMMAND_START, 0))
        channel, data = self._receive()
        if channel != _EXIT or len(data) != 1 or data[0] not in (200, 202, 204):
            raise ConnectionError()
        return data[0]


@contextmanager
def redfish_session(target, check, action=''):
    check()
    binary = bundled_gateway()
    if binary is None or not adb_native._worker.supports_redfish(binary):
        yield None
        return
    from .board_control import _credentials
    credentials = _credentials(target.credentials_file)
    if ':' in credentials['username']:
        raise ValueError('invalid Redfish username')
    deadline = time.monotonic() + target.timeout
    parameters = dict(
        origin=target.origin, system_id=target.system_id, system_uuid=target.system_uuid,
        chassis_id=target.chassis_id, chassis_uuid=target.chassis_uuid, serial_number=target.serial_number,
        ca_file=target.ca_file, actions=target.actions, timeout=target.timeout, action=action, **credentials,
    )
    transport = NativeAdbTerminal._connect(binary, 'redfish-control', timeout=min(5, target.timeout),
                                          redfish=parameters)
    try:
        yield RedfishSession(transport, check, deadline)
    finally:
        transport.close()
