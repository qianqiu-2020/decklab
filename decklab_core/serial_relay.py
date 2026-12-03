"""Modbus RTU relay on a dedicated, station-configured control port."""
from contextlib import contextmanager
from dataclasses import dataclass
import os
import re
import select
import stat
import struct
import threading
import time
from weakref import WeakValueDictionary

from .profiles import SerialSettings
from .serial_relay_native import relay_session
from .tasks import TaskCancelled, TaskError
from .transactions import TransactionError

_locks = WeakValueDictionary()
_lock_guard = threading.Lock()


def _port_key(port):
    if re.fullmatch(r'COM[1-9]\d*', port, re.I):
        return port.upper()
    try:
        info = os.stat(port)
        if stat.S_ISCHR(info.st_mode):
            return ('tty', info.st_rdev)
    except OSError:
        pass
    return os.path.realpath(port)


def reserved_ports(routes):
    return {_port_key(route.port) for route in routes.values() if route.port}


def is_reserved(port, reserved):
    return bool(reserved) and _port_key(port) in reserved


def bus_lock(key):
    with _lock_guard:
        return _locks.setdefault(key, threading.Lock())


def validate_routes(routes):
    seen, framing = set(), {}
    for route in routes.values():
        key = _port_key(route.port)
        address = (key, route.unit, route.slot)
        if address in seen:
            raise ValueError('serial relay slot is already bound to another board')
        if framing.setdefault(key, route.settings) != route.settings:
            raise ValueError('slots on a shared serial relay require the same serial framing')
        seen.add(address)


def coil_frame(unit, slot, energized):
    data = struct.pack('>BBHH', unit, 5, slot - 1, 0xff00 if energized else 0)
    crc = 0xffff
    for byte in data:
        crc ^= byte
        for _ in range(8):
            crc = (crc >> 1) ^ (0xa001 if crc & 1 else 0)
    return data + crc.to_bytes(2, 'little')


@contextmanager
def _port_io(port, settings, timeout, key):
    if os.name == 'nt':
        import serial
        with serial.Serial(port, timeout=.1, write_timeout=timeout, **settings.pyserial_options()) as com:
            com.reset_input_buffer()
            yield com.write, com.read
        return

    from .transport import open_serial, write_all
    info = os.stat(port)
    identity = (info.st_dev, info.st_ino, info.st_rdev)
    if not stat.S_ISCHR(info.st_mode) or key != ('tty', info.st_rdev):
        raise OSError('relay port changed')
    reader = open_serial(port, flush=True, identity=identity, settings=settings)
    try:
        writer = os.open(port, os.O_WRONLY | os.O_NONBLOCK | os.O_NOCTTY)
        try:
            info = os.fstat(writer)
            if identity != (info.st_dev, info.st_ino, info.st_rdev):
                raise OSError('relay port changed')

            def write(data):
                write_all(writer, data, timeout=timeout)
                return len(data)

            def read(count):
                if not select.select([reader], [], [], .1)[0]:
                    return b''
                chunk = os.read(reader, count)
                if not chunk:
                    raise OSError('relay disconnected')
                return chunk

            yield write, read
        finally:
            os.close(writer)
    finally:
        os.close(reader)


@dataclass(frozen=True)
class RelayAction:
    port: str
    unit: int
    slot: int
    settings: SerialSettings
    energized: bool
    timeout: int
    allow_agent: bool
    provider: str = 'serial-relay'
    exclusive_serial: bool = False

    def bind(self, device):
        return BoundRelay(self, device)


@dataclass(frozen=True)
class BoundRelay:
    action: RelayAction
    device: object

    def run(self, check, cleanup_failed=None, outcome=None):
        action, manager = self.action, self.device.manager
        started = time.monotonic()
        deadline = started + action.timeout

        def check_time():
            check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TaskError('serial relay timed out', 504)
            return remaining

        key = _port_key(action.port)
        lock = bus_lock(key)
        while not lock.acquire(timeout=min(.1, check_time())):
            pass
        issued = False

        def issue():
            nonlocal issued
            check_time()
            if outcome:
                outcome('issued')
            issued = True

        try:
            # Resolve all aliases again after hotplug or a wait for another slot.
            validate_routes(manager.hardware.relay_routes)
            if key != _port_key(action.port):
                raise TaskError('serial relay moved while waiting for its turn', 409)
            with manager.lock:
                if any(d.dev and _port_key(d.dev) == key and (d.present or d.fd is not None)
                       for d in manager.devices.values()):
                    raise TaskError('serial relay port is in use by terminal capture', 423)
            with relay_session(action, key, check_time, cleanup_failed) as native:
                if native is not None:
                    issue()
                    native.exchange()
                else:
                    frame = coil_frame(action.unit, action.slot, action.energized)
                    with _port_io(action.port, action.settings, check_time(), key) as (write, read):
                        # Leave the RTU inter-frame gap when claiming an idle shared bus.
                        time.sleep(max(.00175, 3.5 * 12 / action.settings.baud))
                        issue()
                        if write(frame) != len(frame):
                            raise OSError('incomplete relay request')
                        reply = bytearray()
                        while len(reply) < len(frame):
                            check_time()
                            reply.extend(read(len(frame) - len(reply)))
                            if not frame.startswith(reply):
                                raise OSError('unexpected relay reply')
            if outcome:
                outcome('acknowledged')
            return {'provider': action.provider, 'unit': action.unit, 'slot': action.slot,
                    'control_result': 'acknowledged', 'duration_ms': round((time.monotonic() - started) * 1000)}
        except (TaskCancelled, TransactionError, TaskError, ValueError, OSError) as error:
            if issued and outcome:
                outcome('unknown')
            if isinstance(error, (TaskCancelled, TransactionError)):
                raise
            if issued:
                raise TaskError('serial relay write outcome unknown; inspect the original task before another action',
                                error.status if isinstance(error, TaskError) else 502) from None
            if isinstance(error, TaskError):
                raise
            raise TaskError('serial relay port or slot unavailable; no command sent', 502) from None
        finally:
            lock.release()


def relay_actions(value):
    from .board_control import CONTROL_ACTIONS
    if set(value) - {'provider', 'port', 'unit', 'slot', 'serial', 'actions', 'timeout', 'allow_agent'}:
        raise ValueError('unknown serial relay configuration field')
    port, unit, slot = value.get('port'), value.get('unit', 1), value.get('slot')
    actions, framing = value.get('actions'), value.get('serial', {})
    timeout, agent = value.get('timeout', 5), value.get('allow_agent', False)
    if (not isinstance(port, str) or not port or len(port) > 512 or any(ord(c) < 32 for c in port)
            or not (port.startswith('/') or re.fullmatch(r'COM[1-9]\d*', port, re.I))
            or type(unit) is not int or not 1 <= unit <= 247 or type(slot) is not int or not 1 <= slot <= 65536
            or not isinstance(actions, dict) or not actions or set(actions) - set(CONTROL_ACTIONS)
            or any(type(state) is not bool for state in actions.values())
            or not isinstance(framing, dict) or set(framing) - {'baud', 'parity', 'stop_bits'}
            or type(timeout) is not int or not 1 <= timeout <= 120 or type(agent) is not bool):
        raise ValueError('serial relay requires a dedicated port, unit, slot and explicit coil states')
    settings = SerialSettings(**{'baud': 9600, **framing})
    return {name: RelayAction(port, unit, slot, settings, state, timeout, agent) for name, state in actions.items()}
