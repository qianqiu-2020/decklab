"""Authenticated loopback client for the compiled Redfish provider."""
from contextlib import contextmanager
import json
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_START, _CONTROL_CONFLICT, _EXIT, _HEADER, _READY
from .native_binary import bundled_gateway
from .tasks import TaskError


_CONFLICTS = {
    b'Redfish system identity changed',
    b'Redfish system or chassis mapping changed',
    b'Redfish chassis identity changed',
    b'Redfish processor identity changed or unavailable',
    b'Redfish processor is absent; asset identity could not be verified',
    b'Redfish system does not advertise the requested reset type',
}


class RedfishSession:
    def __init__(self, transport, check, deadline):
        self.transport = transport
        self.check = check
        self.deadline = deadline

    def _check_time(self):
        self.check()
        remaining = self.deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError()
        return remaining

    def _receive(self):
        channel, data = self.transport._checked_frame(self._check_time)
        self.check()
        if channel == _CONTROL_CONFLICT:
            if data in _CONFLICTS:
                raise TaskError(data.decode('ascii'), 409)
            if data == b'Redfish TLS certificate could not be verified':
                raise TaskError(data.decode('ascii'), 502)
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
                'resource_id': target.reported_resource_id(system_uuid),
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
    if binary is None or not adb_native._worker.supports_redfish(binary, processor_pin=bool(target.processor_id)):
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
    if target.processor_id:
        parameters.update(processor_id=target.processor_id, processor_serial_number=target.processor_serial_number)
    transport = NativeAdbTerminal._connect(binary, 'redfish-control', timeout=min(5, target.timeout),
                                          redfish=parameters)
    try:
        yield RedfishSession(transport, check, deadline)
    finally:
        transport.close()
