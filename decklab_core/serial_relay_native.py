"""Private client for the native, one-shot Modbus RTU relay."""
from contextlib import contextmanager
import math
import os
import socket
import stat
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _COMMAND_START, _COM_UNSUPPORTED, _ERROR, _EXIT, _HEADER, _READY
from .native_binary import bundled_gateway
from .tasks import TaskError


_TIMEOUT = 18


class RelaySession:
    def __init__(self, transport, check_time):
        self.transport = transport
        self.check_time = check_time
        self.finished = False

    def _receive(self):
        channel, data = self.transport._checked_frame(self.check_time)
        self.finished = channel in (_COM_UNSUPPORTED, _TIMEOUT, _ERROR, _EXIT)
        if channel == _TIMEOUT:
            raise TaskError('serial relay timed out', 504)
        return channel, data

    def ready(self):
        channel, data = self._receive()
        if channel == _COM_UNSUPPORTED and not data:
            return False
        if channel != _READY or data:
            raise ConnectionError('serial relay preparation not confirmed')
        return True

    def exchange(self):
        self.transport._sock.sendall(_HEADER.pack(_COMMAND_START, 0))
        channel, data = self._receive()
        if channel != _EXIT or data:
            raise ConnectionError('serial relay echo not confirmed')

    def close(self):
        try:
            if self.finished:
                return True
            sock = self.transport._sock
            deadline = time.monotonic() + 1
            # Half-close notifies Go to cancel while keeping its final
            # receipt readable. Its socket closes after releasing the port.
            try:
                sock.shutdown(socket.SHUT_WR)
            except OSError:
                pass
            while (remaining := deadline - time.monotonic()) > 0:
                sock.settimeout(remaining)
                if not sock.recv(4096):
                    return True
        except OSError:
            pass
        finally:
            self.transport.close()
        return False


@contextmanager
def relay_session(action, key, check_time, cleanup_failed):
    try:
        binary = bundled_gateway()
    except RuntimeError:
        raise OSError('serial relay worker unavailable') from None
    if binary is None or not adb_native._worker.supports_relay(binary):
        yield None
        return
    identity = (0, 0, 0)
    if os.name != 'nt':
        info = os.stat(action.port)
        if not stat.S_ISCHR(info.st_mode) or key != ('tty', info.st_rdev):
            raise OSError('serial relay port changed')
        identity = (info.st_dev, info.st_ino, info.st_rdev)
    settings = action.settings
    uart = {'path': action.port, 'identity': identity, 'baud': settings.baud, 'data_bits': settings.data_bits,
            'parity': settings.parity, 'stop_bits': settings.stop_bits, 'flow_control': settings.flow_control}
    remaining = check_time()
    transport = NativeAdbTerminal._connect(
        binary, 'serial-relay', timeout=min(5, remaining),
        relay={'uart': uart, 'unit': action.unit, 'slot': action.slot, 'energized': action.energized,
               'timeout_ms': math.ceil(remaining * 1000)})
    session = RelaySession(transport, check_time)
    try:
        if session.ready():
            yield session
            return
    finally:
        if not session.close() and cleanup_failed is not None:
            cleanup_failed()
    yield None
