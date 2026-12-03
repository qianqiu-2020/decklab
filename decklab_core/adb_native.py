"""Collector client for the station-wide Go USB terminal service."""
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
_MAX_FRAME = 1024 * 1024


class StationAdbWorker:
    def __init__(self):
        self._lock = threading.Lock()
        self._process = self._bootstrap = None

    def _stop(self):
        process, self._process, self._bootstrap = self._process, None, None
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
            if self._process is not None and self._process.poll() is None:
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
    def _request(cls, binary, operation, **parameters):
        port, key = _worker.bootstrap(binary)
        request = json.dumps({'key': key, 'operation': operation, **parameters})
        sock = socket.create_connection(('127.0.0.1', port), timeout=11)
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
