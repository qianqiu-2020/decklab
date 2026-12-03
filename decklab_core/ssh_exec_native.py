"""Authenticated native SSH exec on one host-key-pinned board connection."""
import json
import re
import select
import socket
import time

from . import adb_native
from .adb_native import NativeAdbTerminal, _READY
from .framed_command import NativeCommandProcess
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
        return NativeCommandProcess(transport, command, input_stream, "SSH")

    def close(self):
        self._transport.close()
