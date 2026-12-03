"""Native SSH transport for the station's existing shared terminal sessions."""
from .adb_native import NativeAdbTerminal, _HEADER, _READY, _worker
from .native_binary import bundled_gateway
from .session_base import SessionBase


SSH_PORT = 22
_SSH_AUTH_DENIED = 16


def gateway():
    binary = bundled_gateway()
    try:
        return binary if binary is not None and _worker.supports_ssh(binary) else None
    except OSError as error:
        raise ConnectionError('本机 SSH 终端组件无法启动') from error


class NativeSshTerminal(NativeAdbTerminal):
    @classmethod
    def authenticate(cls, binary, address, user, password):
        terminal, channel, data = cls._request(binary, 'open-ssh', timeout=17, ssh={
            'address': address, 'port': SSH_PORT, 'user': user, 'password': password,
            'cols': 120, 'rows': 32,
        })
        if channel == _READY and not data:
            return terminal
        terminal.close()
        if channel == _SSH_AUTH_DENIED and not data:
            return None
        raise ConnectionError('本机 SSH 组件未确认认证结果')

    def open_shell(self):
        self._sock.sendall(_HEADER.pack(_READY, 0))
        channel, data = self._read_frame()
        if channel != _READY or data:
            raise ConnectionError('本机 SSH 组件未确认终端已启动')


class NativeSshSession(SessionBase):
    """SessionBase owns input authority, transcript and archive lifecycle."""

    def __init__(self, sid, ip, label, logdir, *, user, password, transport):
        super().__init__(sid, ip, label, logdir, user, password)
        self._transport = transport

    def _open_transport(self):
        self._transport.open_shell()
        return self._transport

    def _receive(self, fd):
        try:
            return fd.receive()
        except ConnectionError as error:
            if self._stop.is_set():
                return b''
            raise ConnectionError('本机 SSH 终端连接中断') from error

    def _send(self, fd, data):
        fd.send(data)

    def _resize(self, fd):
        fd.resize(self.cols, self.rows)

    def _interrupt_transport(self):
        fd = self.fd
        if fd is not None:
            try:
                fd.interrupt()
            except OSError:
                if self.fd is fd:
                    raise

    def _dispose_transport(self, fd):
        self._transport.close()
