"""Authenticated native SSH exec on one host-key-pinned board connection."""
from collections import deque
import json
import re
import select
import socket
import subprocess
import threading
import time

from . import adb_native
from .adb_native import (
    NativeAdbTerminal, _CLOSE_STDIN, _COMMAND_START, _COMMAND_STARTED,
    _ERROR, _EXIT, _HEADER, _INPUT, _OUTPUT, _READY,
)
from .native_binary import bundled_gateway
from .ssh_native import _SSH_AUTH_DENIED


class NativeSshCommandChannel:
    """The control socket holds one verified SSH connection until closed."""

    @staticmethod
    def gateway():
        binary = bundled_gateway()
        return binary if binary is not None and adb_native._worker.supports_ssh_command(binary) else None

    @classmethod
    def prepare(cls, binary, address, port, user, password, keys, check):
        control_port, key = adb_native._worker.bootstrap(binary)
        check()
        transport = NativeAdbTerminal(socket.create_connection(('127.0.0.1', control_port), timeout=5))
        try:
            request = {'operation': 'prepare-ssh-command', 'key': key, 'ssh_host_keys': keys,
                       'ssh': {'address': address, 'port': port, 'user': user, 'password': password}}
            transport._sock.sendall(json.dumps(request).encode() + b'\n')
            deadline = time.monotonic() + 16
            while not select.select([transport._sock], [], [], .05)[0]:
                check()
                if time.monotonic() >= deadline:
                    raise TimeoutError('SSH 连接准备超时')
            channel, data = transport._read_frame()
            check()
            if channel == _READY and re.fullmatch(b'[a-f0-9]{64}', data):
                return cls(binary, transport, data.decode('ascii'))
            if channel != _SSH_AUTH_DENIED or data:
                raise ConnectionError('本机 SSH 组件未确认命令通道')
        except BaseException:
            transport.close()
            raise
        transport.close()
        return None

    def __init__(self, binary, transport, token):
        self._binary, self._transport, self._token = binary, transport, token

    def spawn(self, command, input_stream):
        transport, channel, data = NativeAdbTerminal._request(
            self._binary, 'start-ssh-command', ssh_connection=self._token, timeout=6)
        if channel != _READY or data:
            transport.close()
            raise ConnectionError('本机 SSH 组件未准备命令通道')
        return NativeSshCommandProcess(transport, command, input_stream)

    def close(self):
        self._transport.close()


class _SshOutput:
    """Bounded frame buffer with the read1 interface used by transfer readers."""

    def __init__(self):
        self._cv = threading.Condition()
        self._chunks = deque()
        self._complete = False

    def feed(self, data):
        if not data:
            return
        with self._cv:
            self._cv.wait_for(lambda: len(self._chunks) < 8 or self._complete)
            if not self._complete:
                self._chunks.append(data)
                self._cv.notify_all()

    def read1(self, size):
        with self._cv:
            self._cv.wait_for(lambda: self._chunks or self._complete)
            if not self._chunks:
                return b''
            data = self._chunks.popleft()
            if len(data) > size:
                self._chunks.appendleft(data[size:])
            self._cv.notify_all()
            return data[:size]

    def finish(self):
        with self._cv:
            self._complete = True
            self._cv.notify_all()

    def close(self):
        with self._cv:
            self._chunks.clear()
            self._complete = True
            self._cv.notify_all()

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()


class _SshInput:
    def __init__(self, process):
        self._process = process
        self._closed = False

    def write(self, data):
        if self._closed:
            raise OSError('SSH 命令输入已关闭')
        for offset in range(0, len(data), 65536):
            self._process._write(_INPUT, data[offset:offset + 65536])
        return len(data)

    def flush(self):
        pass

    def close(self):
        if not self._closed:
            self._closed = True
            self._process._write(_CLOSE_STDIN)

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()


class NativeSshCommandProcess:
    """One exec attempt. A lost dispatch or exit never generates another command."""

    def __init__(self, transport, command, source):
        self._transport, self._source = transport, source
        self._done = threading.Event()
        self._cancelled = threading.Event()
        self.stdin, self.stdout, self.stderr = _SshInput(self), _SshOutput(), _SshOutput()
        self.input_failed = False
        self.returncode = 255
        try:
            self._write(_COMMAND_START, command.encode())
            transport._sock.settimeout(None)
        except OSError:
            # The collector recorded issuance before we sent the first byte.
            # A partial local write cannot prove the remote command was skipped.
            self.stderr.feed(b'SSH transport disconnected during command dispatch\n')
            self._finish()
        else:
            threading.Thread(target=self._receive, daemon=True).start()

    def _write(self, channel, data=b''):
        self._transport._sock.sendall(_HEADER.pack(channel, len(data)) + data)

    def _send_input(self):
        if self._source != subprocess.DEVNULL:
            while not self._cancelled.is_set():
                try:
                    chunk = self._source.read(65536)
                except (OSError, ValueError):
                    self.input_failed = True
                    self.stderr.feed('无法读取 SSH 命令输入文件\n'.encode())
                    self.kill()
                    return
                if not chunk:
                    break
                try:
                    self.stdin.write(chunk)
                except OSError:
                    return
        try:
            self.stdin.close()
        except OSError:
            pass

    def _receive(self):
        sender = None
        started = False
        try:
            while True:
                channel, data = self._transport._read_frame(raise_remote_error=False)
                if channel == _ERROR:
                    self.stderr.feed(data + b'\n')
                    break
                if not started and channel == _COMMAND_STARTED and not data:
                    started = True
                    if self._source != subprocess.PIPE:
                        sender = threading.Thread(target=self._send_input, daemon=True)
                        sender.start()
                    continue
                if started and channel == _EXIT and len(data) == 1:
                    self.returncode = data[0]
                    break
                if not started or channel not in _OUTPUT:
                    raise ConnectionError('本机 SSH 组件返回了无效的命令通道')
                (self.stdout if channel == _OUTPUT[0] else self.stderr).feed(data)
        except OSError:
            if not self._cancelled.is_set():
                self.stderr.feed(b'SSH transport disconnected while awaiting command result\n')
        finally:
            self._interrupt()
            if sender is not None:
                sender.join(1)
            self._finish()

    def _finish(self):
        try:
            self._transport.close()
        finally:
            self.stdout.finish()
            self.stderr.finish()
            self._done.set()

    def _interrupt(self):
        try:
            self._transport.interrupt()
        except OSError:
            pass

    def poll(self):
        return self.returncode if self._done.is_set() else None

    def wait(self, timeout=None):
        if not self._done.wait(timeout):
            raise subprocess.TimeoutExpired('native SSH command', timeout)
        return self.returncode

    def kill(self):
        self._cancelled.set()
        self._interrupt()
        self.stdout.finish()
        self.stderr.finish()
