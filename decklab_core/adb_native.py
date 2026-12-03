"""Collector client for the station-wide Go terminal and lease service."""
import atexit
import json
import re
import select
import socket
import struct
import subprocess
import threading

from .adb_protocol import read_exact


_HEADER = struct.Struct('<BI')
_INPUT = 0
_OUTPUT = (1, 2)
_EXIT = 3
_RESIZE = 5
_READY = 6
_ERROR = 7
_USB_ENDPOINTS = 8
_POLICY_DECISION = 9
_MAX_FRAME = 1024 * 1024


class StationAdbWorker:
    def __init__(self):
        self._lock = threading.Lock()
        self._process = self._bootstrap = None
        self._binary = None

    def _stop(self):
        process, self._process, self._bootstrap = self._process, None, None
        self._binary = None
        if process is None:
            return
        process.stdin.close()
        try:
            process.wait(timeout=2)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait()
        finally:
            process.stdout.close()

    def close(self):
        with self._lock:
            self._stop()

    def bootstrap(self, binary):
        with self._lock:
            if self._binary == binary and self._process is not None and self._process.poll() is None:
                return self._bootstrap
            self._stop()
            process = self._process = subprocess.Popen(
                [str(binary), 'station-adb-terminal'], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL, creationflags=getattr(subprocess, 'CREATE_NO_WINDOW', 0),
            )
            # The key is shared only through the inherited process pipe.
            timer = threading.Timer(5, process.kill)
            timer.daemon = True
            timer.start()
            try:
                info = json.loads(process.stdout.readline(256))
                port, key = info['port'], info['key']
                if (info['version'] != 1 or type(port) is not int or not 1 <= port <= 65535
                        or not re.fullmatch('[0-9a-f]{64}', key)):
                    raise ValueError
                if process.poll() is not None:
                    raise ValueError
                self._bootstrap = port, key
                self._binary = binary
                return self._bootstrap
            except (ValueError, TypeError, KeyError, OSError) as error:
                self._stop()
                raise ConnectionError('本机 ADB 终端组件无法启动') from error
            finally:
                timer.cancel()


_worker = StationAdbWorker()
atexit.register(_worker.close)


class NativeAdbTerminal:
    def __init__(self, sock):
        self._sock = sock

    @classmethod
    def _request(cls, binary, operation, *, timeout=11, **parameters):
        port, key = _worker.bootstrap(binary)
        request = json.dumps({'key': key, 'operation': operation, **parameters})
        sock = socket.create_connection(('127.0.0.1', port), timeout=timeout)
        terminal = cls(sock)
        try:
            sock.sendall(request.encode() + b'\n')
            channel, data = terminal._read_frame()
            sock.settimeout(5)
            return terminal, channel, data
        except BaseException:
            terminal.close()
            raise

    @classmethod
    def open(cls, binary, *, endpoint, serial, boot_id, identity_script, cols, rows):
        terminal, channel, data = cls._request(binary, 'open-terminal', transport_id=endpoint, serial=serial,
                                               boot_id=boot_id, identity_script=identity_script, cols=cols, rows=rows)
        if channel != _READY or data:
            terminal.close()
            raise ConnectionError('本机 ADB 终端组件未确认连接')
        return terminal

    @classmethod
    def usb_endpoints(cls, binary):
        terminal, channel, data = cls._request(binary, 'list-usb')
        terminal.close()
        if channel != _USB_ENDPOINTS:
            raise ConnectionError('本机 ADB 终端组件未返回设备列表')
        try:
            endpoints = json.loads(data)
            if not isinstance(endpoints, list) or any(
                    not isinstance(endpoint, str) or not re.fullmatch('[1-9][0-9]{0,19}', endpoint)
                    for endpoint in endpoints):
                raise ValueError
        except (ValueError, TypeError) as error:
            raise ConnectionError('本机 ADB 终端组件返回了无效设备列表') from error
        return [('USB', endpoint) for endpoint in endpoints]

    def _read_frame(self):
        channel, length = _HEADER.unpack(read_exact(self._sock, _HEADER.size))
        if length > _MAX_FRAME:
            raise ConnectionError('本机 ADB 终端数据长度无效')
        data = read_exact(self._sock, length)
        if channel == _ERROR:
            raise ConnectionError(data.decode(errors='replace'))
        return channel, data

    def receive(self):
        if not select.select([self._sock], [], [], 0.25)[0]:
            return None
        channel, data = self._read_frame()
        if channel == _EXIT:
            return b''
        if channel in _OUTPUT:
            return data or None
        raise ConnectionError('本机 ADB 终端通道无效')

    def send(self, data):
        for start in range(0, len(data), _MAX_FRAME):
            part = data[start:start + _MAX_FRAME]
            self._sock.sendall(_HEADER.pack(_INPUT, len(part)) + part)

    def resize(self, cols, rows):
        data = ('%dx%d,0x0\0' % (rows, cols)).encode()
        self._sock.sendall(_HEADER.pack(_RESIZE, len(data)) + data)

    def interrupt(self):
        self._sock.shutdown(socket.SHUT_RDWR)

    def close(self):
        self._sock.close()


class StationPolicyClient:
    def __init__(self):
        self._lock = threading.Lock()
        self._connection = self._identity = None

    def _close(self):
        if self._connection is not None:
            self._connection.close()
            self._connection = self._identity = None

    def close(self):
        with self._lock:
            self._close()

    def evaluate(self, binary, operation, payload):
        message = json.dumps({'operation': operation, 'payload': payload}, ensure_ascii=False).encode() + b'\n'
        with self._lock:
            identity = _worker.bootstrap(binary)
            try:
                if self._identity != identity:
                    self._close()
                    connection, channel, data = NativeAdbTerminal._request(binary, 'station-policy', timeout=2)
                    self._connection = connection
                    if channel != _READY or data:
                        raise ConnectionError('工位组件未确认任务或占用决策通道')
                    connection._sock.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
                    connection._sock.settimeout(2)
                    self._identity = identity
                self._connection._sock.sendall(message)
                channel, data = self._connection._read_frame()
                if channel != _POLICY_DECISION:
                    raise ConnectionError('工位组件未返回任务或占用决策')
                result = json.loads(data)
                if not isinstance(result, dict):
                    raise ConnectionError('工位组件返回了无效的任务或占用决策')
                return result
            except (OSError, ValueError):
                self._close()
                raise


_policy = StationPolicyClient()
atexit.register(_policy.close)


def decide_board_lease(binary, payload):
    return _policy.evaluate(binary, 'board-lease', payload)


def decide_task_policy(binary, payload):
    return _policy.evaluate(binary, 'task-policy', payload)
