"""Versioned JSON-RPC connection to administrator-installed board drivers."""
from dataclasses import dataclass
import json
import os
import queue
import re
import stat
import threading
import time

from .profiles import _unique_object
from .serial_relay import _port_key, bus_lock, reserved_ports
from .tasks import TaskCancelled, TaskError
from .transactions import TransactionError


PROTOCOL = 1
MAX_MANIFEST = 16 * 1024
MAX_FRAME = 8 * 1024
MAX_PROGRESS = 16
NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,79}')
RECEIPT = re.compile(r'[A-Za-z0-9][A-Za-z0-9_.-]{0,63}')
_unverified_cleanup = set()


def _absolute_path(value):
    return isinstance(value, str) and len(value) <= 4096 and '\x00' not in value and os.path.isabs(value)


def _actions(value, allowed):
    return (isinstance(value, list) and bool(value)
            and all(isinstance(action, str) and action in allowed for action in value)
            and len(set(value)) == len(value))


@dataclass(frozen=True)
class ExternalDriver:
    id: str
    argv: tuple
    actions: tuple

    @classmethod
    def load(cls, path, allowed_actions):
        if not _absolute_path(path):
            raise ValueError('external driver requires an absolute manifest path')
        try:
            fd = os.open(path, os.O_RDONLY | getattr(os, 'O_NONBLOCK', 0))
            with os.fdopen(fd, 'rb') as source:
                if not stat.S_ISREG(os.fstat(source.fileno()).st_mode):
                    raise ValueError()
                raw = source.read(MAX_MANIFEST + 1)
            if len(raw) > MAX_MANIFEST:
                raise ValueError()
            value = json.loads(raw.decode('utf-8-sig'), object_pairs_hook=_unique_object)
        except (OSError, ValueError, RecursionError):
            raise ValueError('external driver manifest could not be read or is invalid') from None
        if (not isinstance(value, dict) or set(value) != {'protocol', 'id', 'argv', 'actions', 'platforms'}
                or type(value['protocol']) is not int or value['protocol'] != PROTOCOL):
            raise ValueError('external driver manifest has an unsupported protocol or fields')
        name, argv, actions, platforms = value['id'], value['argv'], value['actions'], value['platforms']
        host = 'windows' if os.name == 'nt' else 'linux'
        if (not isinstance(name, str) or not NAME.fullmatch(name)
                or not isinstance(argv, list) or not 1 <= len(argv) <= 64 or not _absolute_path(argv[0])
                or any(not isinstance(arg, str) or len(arg) > 4096 or '\x00' in arg for arg in argv)
                or not _actions(actions, allowed_actions)
                or not _actions(platforms, ('linux', 'windows')) or host not in platforms):
            raise ValueError('external driver manifest has invalid command, actions or platform')
        return cls(name, tuple(argv), tuple(actions))


@dataclass(frozen=True)
class ExternalAction:
    driver: ExternalDriver
    controller: str
    slot: int
    port: str
    action: str
    timeout: int
    allow_agent: bool
    provider: str = 'external'
    exclusive_serial: bool = False

    def bind(self, device):
        return BoundExternal(self, device)


def external_actions(value):
    from .board_control import CONTROL_ACTIONS
    allowed = {'provider', 'manifest', 'controller', 'slot', 'port', 'actions', 'timeout', 'allow_agent'}
    if set(value) - allowed:
        raise ValueError('unknown external board control configuration field')
    driver = ExternalDriver.load(value.get('manifest'), CONTROL_ACTIONS + ('wake',))
    controller, slot, port = value.get('controller'), value.get('slot'), value.get('port', '')
    actions, timeout, agent = value.get('actions'), value.get('timeout', 30), value.get('allow_agent', False)
    if (not isinstance(controller, str) or not NAME.fullmatch(controller)
            or type(slot) is not int or not 0 <= slot <= 65536
            or port != '' and (not isinstance(port, str) or len(port) > 512 or any(ord(c) < 32 for c in port)
                               or not (port.startswith('/') or re.fullmatch(r'COM[1-9]\d*', port, re.I)))
            or not _actions(actions, driver.actions)
            or type(timeout) is not int or not 1 <= timeout <= 3600 or type(agent) is not bool):
        raise ValueError('external board control requires a fixed controller, slot and allowed actions')
    return {action: ExternalAction(driver, controller, slot, port, action, timeout, agent) for action in actions}


def _controller_key(route):
    return _port_key(route.port) if route.port else ('external', route.driver.id, route.controller)


def validate_external_routes(routes, relay_routes):
    seen = set()
    relay_ports = reserved_ports(relay_routes)
    for route in routes.values():
        key = _controller_key(route)
        if key in relay_ports:
            raise ValueError('external control port is already configured for a serial relay')
        binding = (key, route.slot)
        if binding in seen:
            raise ValueError('external controller slot is already bound to another board')
        seen.add(binding)


class DriverConnection:
    def __init__(self, process, check):
        self.process, self.check = process, check
        self.worker = None

    def call(self, request_id, method, params, progress=None):
        document = {'jsonrpc': '2.0', 'id': request_id, 'method': method, 'params': params}
        request = json.dumps(document, separators=(',', ':')).encode() + b'\n'
        if len(request) > MAX_FRAME:
            raise ValueError('driver request exceeds frame limit')
        received = queue.Queue()

        def exchange():
            try:
                if self.process.stdin.write(request) != len(request):
                    raise ValueError('incomplete driver request')
                self.process.stdin.flush()
                for index in range(MAX_PROGRESS + 1):
                    line = self.process.stdout.readline(MAX_FRAME + 1)
                    if not line.endswith(b'\n') or len(line) > MAX_FRAME:
                        raise ValueError('invalid driver frame length')
                    frame = json.loads(line.decode('utf-8'), object_pairs_hook=_unique_object)
                    if not isinstance(frame, dict) or frame.get('jsonrpc') != '2.0':
                        raise ValueError('invalid driver frame')
                    if index == MAX_PROGRESS and 'id' not in frame:
                        raise ValueError('driver exceeded progress frame limit')
                    received.put(frame)
                    if 'id' in frame or progress is None:
                        return
            except (OSError, ValueError, RecursionError):
                pass
            received.put(None)

        self.worker = threading.Thread(target=exchange, daemon=True, name='board-control-driver')
        self.worker.start()
        last_done, last_total = -1, None
        while True:
            try:
                frame = received.get(timeout=min(.05, self.check()))
            except queue.Empty:
                continue
            if frame is None:
                raise ValueError('driver did not return a complete response')
            if set(frame) == {'jsonrpc', 'id', 'result'} and frame['id'] == request_id:
                return frame['result']
            if not callable(progress) or set(frame) != {'jsonrpc', 'method', 'params'} or frame['method'] != 'control.progress':
                raise ValueError('unexpected driver response')
            info = frame['params']
            if not isinstance(info, dict) or set(info) != {'id', 'done', 'total'} or info['id'] != request_id:
                raise ValueError('invalid driver progress')
            done, total = info['done'], info['total']
            if (type(done) is not int or type(total) is not int or not 0 <= done <= total <= 65536
                    or total == 0 or done <= last_done or last_total not in (None, total)):
                raise ValueError('invalid driver progress counts')
            last_done, last_total = done, total
            progress(done, total)

    def close(self):
        # The child must be stopped before joining a blocked pipe reader/writer.
        try:
            self.process.close()
        finally:
            if self.worker is not None:
                self.worker.join(timeout=1)
                if self.worker.is_alive():
                    raise OSError('driver pipe did not close')
            self.process.stdin.close()
            self.process.stdout.close()


@dataclass(frozen=True)
class BoundExternal:
    route: ExternalAction
    device: object

    def run(self, check, cleanup_failed=None, outcome=None, *, progress=None):
        from .adb_native import supports_external_board_driver
        from .hardware import helper_process
        from .native_binary import bundled_gateway

        route, manager = self.route, self.device.manager
        started = time.monotonic()
        deadline = started + route.timeout

        def check_time():
            check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TaskError('external control driver timed out', 504)
            return remaining

        key = _controller_key(route)
        lock = bus_lock(key)
        while not lock.acquire(timeout=min(.05, check_time())):
            pass
        issued = False
        try:
            if key in _unverified_cleanup:
                raise TaskError('previous external driver cleanup is unverified; inspect the original task', 423)
            if route.port:
                validate_external_routes(manager.hardware.external_routes, manager.hardware.relay_routes)
                if key != _controller_key(route):
                    raise TaskError('external control port changed; no request sent', 409)
                with manager.lock:
                    if any(device.dev and _port_key(device.dev) == key and (device.present or device.fd is not None)
                           for device in manager.devices.values()):
                        raise TaskError('external control port is in use by terminal capture', 423)
            check_time()
            try:
                binary = bundled_gateway()
            except RuntimeError:
                raise OSError('installed board driver transport is unavailable') from None
            argv = route.driver.argv
            if binary is not None and supports_external_board_driver(binary):
                argv = (str(binary), 'station-board-driver', *argv)
            check_time()
            connection = DriverConnection(helper_process(argv, rpc=True), check_time)
            try:
                description = connection.call('describe', 'driver.describe', {'protocol': PROTOCOL})
                if (not isinstance(description, dict) or set(description) != {'protocol', 'id', 'actions'}
                        or type(description['protocol']) is not int or description['protocol'] != PROTOCOL
                        or description['id'] != route.driver.id
                        or not _actions(description['actions'], route.driver.actions)
                        or set(description['actions']) != set(route.driver.actions)):
                    raise ValueError('driver capabilities do not match the installed manifest')
                check_time()
                if route.port and key != _controller_key(route):
                    raise TaskError('external control port changed; no request sent', 409)
                if outcome:
                    outcome('issued')
                issued = True
                result = connection.call('execute', 'control.execute', {'protocol': PROTOCOL,
                    'serial': self.device.serial, 'controller': route.controller,
                    'slot': route.slot, 'port': route.port, 'action': route.action}, progress or (lambda done, total: None))
                if (not isinstance(result, dict) or set(result) - {'outcome', 'receipt_id'}
                        or result.get('outcome') != 'acknowledged'):
                    raise ValueError('invalid control acknowledgement')
                receipt = result.get('receipt_id')
                if 'receipt_id' in result and (not isinstance(receipt, str) or not RECEIPT.fullmatch(receipt)):
                    raise ValueError('invalid controller receipt ID')
            finally:
                try:
                    connection.close()
                except OSError:
                    _unverified_cleanup.add(key)
                    if cleanup_failed:
                        cleanup_failed()
                    raise
            if outcome:
                outcome('acknowledged')
            summary = {'provider': route.provider, 'driver': route.driver.id, 'slot': route.slot,
                       'control_result': 'acknowledged', 'duration_ms': round((time.monotonic() - started) * 1000)}
            if receipt:
                summary['driver_receipt_id'] = receipt
            return summary
        except (OSError, ValueError, TaskError, TaskCancelled, TransactionError) as error:
            if issued:
                if outcome:
                    outcome('unknown')
                message = 'external control outcome unknown; inspect the original task before another action'
                if isinstance(error, TaskCancelled) or isinstance(error, TransactionError) and error.code == 'cancelled':
                    raise TaskCancelled(message) from None
                raise TaskError(message, error.status if isinstance(error, TaskError) else 502) from None
            if isinstance(error, (TaskError, TaskCancelled, TransactionError)):
                raise
            raise TaskError('external control driver preflight failed; no control request sent', 502) from None
        finally:
            lock.release()
