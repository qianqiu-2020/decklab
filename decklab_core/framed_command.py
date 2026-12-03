"""Bounded subprocess-style pipes for authenticated native shell commands."""
from collections import deque
import subprocess
import threading

from .adb_native import (
    _CLOSE_STDIN, _COMMAND_START, _COMMAND_STARTED, _ERROR, _EXIT, _HEADER, _INPUT, _OUTPUT,
)


class _CommandOutput:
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


class _CommandInput:
    def __init__(self, process):
        self._process = process
        self._closed = False

    def write(self, data):
        if self._closed:
            raise OSError('命令输入已关闭')
        for offset in range(0, len(data), 65536):
            self._process._write(_INPUT, data[offset:offset + 65536])
        return len(data)

    def flush(self):
        pass

    def close(self):
        if not self._closed:
            self._closed = True
            # A read-only shell can exit before it needs the input EOF.
            if self._process.remote_exited:
                return
            try:
                self._process._write(_CLOSE_STDIN)
            except OSError:
                if not self._process.remote_exited:
                    raise

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.close()


class NativeCommandProcess:
    """One exec attempt. A lost dispatch or exit never generates another command."""

    def __init__(self, transport, command, source, name):
        self._transport, self._source, self._name = transport, source, name
        self._done = threading.Event()
        self._cancelled = threading.Event()
        self.stdin, self.stdout, self.stderr = _CommandInput(self), _CommandOutput(), _CommandOutput()
        self.input_failed = False
        self.remote_exited = False
        self.returncode = 255
        try:
            self._write(_COMMAND_START, command.encode())
            transport._sock.settimeout(None)
        except OSError:
            # A partial local write cannot prove the remote command was skipped.
            self.stderr.feed(f'{name} transport disconnected during command dispatch\n'.encode())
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
                    self.stderr.feed(f'无法读取 {self._name} 命令输入文件\n'.encode())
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
                    self.remote_exited, self.returncode = True, data[0]
                    break
                if not started or channel not in _OUTPUT:
                    raise ConnectionError(f'本机 {self._name} 组件返回了无效的命令通道')
                (self.stdout if channel == _OUTPUT[0] else self.stderr).feed(data)
        except OSError:
            if not self._cancelled.is_set():
                self.stderr.feed(f'{self._name} transport disconnected while awaiting command result\n'.encode())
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
            raise subprocess.TimeoutExpired(f'native {self._name} command', timeout)
        return self.returncode

    def kill(self):
        self._cancelled.set()
        self._interrupt()
        self.stdout.finish()
        self.stderr.finish()
