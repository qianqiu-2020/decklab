"""Private loopback client for the compiled SpacemiT BMC provider."""
from contextlib import contextmanager
import json
import math

from . import adb_native
from .adb_native import (NativeAdbTerminal, _BMC_OBSERVATION, _COMMAND_START, _CONTROL_CONFLICT,
                         _EXIT, _HEADER, _READY)
from .native_binary import bundled_gateway
from .tasks import TaskError


class BmcSession:
    def __init__(self, transport, check_time):
        self.transport = transport
        self.check_time = check_time

    def execute(self):
        self.transport._sock.sendall(_HEADER.pack(_COMMAND_START, 0))
        channel, data = self.transport._checked_frame(self.check_time)
        self.check_time()
        if channel != _EXIT or data:
            raise ConnectionError('BMC action receipt unavailable')


def observe_bmc(target, credentials, check_time):
    binary = bundled_gateway()
    if binary is None or not adb_native._worker.supports_bmc_observation(binary):
        raise TaskError('BMC observation requires a supported station component', 503)
    remaining = check_time()
    parameters = dict(origin=target.origin, board=target.board, module_index=target.module_index,
                      usb_port=target.usb_port, ca_file=target.ca_file,
                      timeout_ms=math.ceil(remaining * 1000), **credentials)
    if target.expected_serial:
        parameters['expected_serial'] = target.expected_serial
    transport = NativeAdbTerminal._connect(binary, 'bmc-observe', timeout=remaining, bmc=parameters)
    try:
        channel, data = transport._checked_frame(check_time)
        check_time()
        if channel != _BMC_OBSERVATION:
            raise ConnectionError('BMC observation receipt unavailable')
        status = json.loads(data)
        if not isinstance(status, dict):
            raise ValueError('invalid BMC observation receipt')
        serial_verified = status.pop('serial_verified', False)
        if (set(status) != {'reachable', 'identity_verified', 'availability'}
                or type(status['reachable']) is not bool or type(status['identity_verified']) is not bool
                or type(serial_verified) is not bool
                or serial_verified != bool(target.expected_serial and status['identity_verified'])
                or status['availability'] not in ('unknown', 'online', 'offline')
                or (not status['reachable'] and status['identity_verified'])
                or (not status['identity_verified'] and status['availability'] != 'unknown')):
            raise ValueError('invalid BMC observation receipt')
        return status
    finally:
        transport.close()


@contextmanager
def bmc_session(action, credentials, check_time):
    binary = bundled_gateway()
    if binary is None or not adb_native._worker.supports_bmc(binary):
        yield None
        return
    remaining = check_time()
    parameters = dict(origin=action.origin, board=action.board, module_index=action.module_index,
                      usb_port=action.usb_port, ca_file=action.ca_file, action=action.action,
                      timeout_ms=math.ceil(remaining * 1000), **credentials)
    transport = NativeAdbTerminal._connect(binary, 'bmc-control', timeout=min(5, remaining), bmc=parameters)
    try:
        channel, data = transport._checked_frame(check_time)
        check_time()
        if channel == _CONTROL_CONFLICT and not data:
            raise TaskError('BMC board mapping changed; no control request sent', 409)
        if channel != _READY or data:
            raise ConnectionError('BMC preflight not confirmed')
        yield BmcSession(transport, check_time)
    finally:
        transport.close()
