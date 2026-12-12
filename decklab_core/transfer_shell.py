"""Run bounded file-protocol requests over the station's verified ADB or SSH link."""
from contextlib import contextmanager, nullcontext
from io import BytesIO
import os
from queue import Empty, Full, Queue
import re
import secrets
import subprocess
import threading
import time
from types import SimpleNamespace

from . import platform_tools
from .adb_tasks import AdbCommand, SshCommand, remote_command
from .adb_transfer_native import NativeAdbFileChannel
from .board_cases import find_transport
from .file_transfer import TransferError
from .ssh_command import serial_ssh_identity
from .ssh_exec_native import NativeSshCommandChannel
from .tasks import TaskError


MAX_OUTPUT = 64 * 1024  # At most one base64 block and its protocol fields.
STREAM_BLOCK = 256 * 1024
STREAM_BUFFER_BLOCKS = 4
STREAM_WAIT = .05


def _write_script(stream, data):
    try:
        with stream:
            stream.write(data)
    except OSError:
        # A rejected remote identity can close stdin without reading the script.
        # The remote exit frame below remains authoritative.
        pass


def _read_output(stream, captured, done, overflow):
    try:
        with stream:
            while chunk := stream.read1(8192):
                if captured is None:
                    continue
                if len(captured) + len(chunk) > MAX_OUTPUT:
                    overflow.set()
                    return
                captured.extend(chunk)
    except (OSError, ValueError):
        return
    finally:
        done.set()


def _run_script(operation, channel, command, timeout, check):
    marker = 'DECKLAB-TRANSFER-' + secrets.token_hex(12)
    wrapper = remote_command('/bin/sh -s', operation.serial, operation.boot_id, marker, stdin=True)
    script = command.encode('utf-8') + b'\n'
    # The remote command line only contains the identity guard and shell entry.
    # Keep path names and encoded file contents on the private stdin stream.
    windows_ssh = (isinstance(operation, SshCommand) and os.name == 'nt'
                   and not isinstance(channel, NativeSshCommandChannel))
    writer = None
    try:
        process = operation.spawn(channel, wrapper, BytesIO(script) if windows_ssh else subprocess.PIPE)
        if not windows_ssh:
            writer = threading.Thread(target=_write_script, args=(process.stdin, script), daemon=True)
            writer.start()
    except (OSError, EOFError):
        raise TransferError(f'控制机无法打开 {operation.transport} 文件通道', 502) from None

    output, done, overflow = bytearray(), threading.Event(), threading.Event()
    reader = threading.Thread(target=_read_output, args=(process.stdout, output, done, overflow), daemon=True)
    stderr_reader = threading.Thread(target=_read_output,
                                     args=(process.stderr, None, threading.Event(), overflow),
                                     daemon=True)
    reader.start()
    stderr_reader.start()
    try:
        deadline = time.monotonic() + timeout
        while not done.is_set() or process.poll() is None:
            check()
            if overflow.is_set():
                raise TransferError(f'{operation.transport} 文件通道返回的数据过长', 502)
            if time.monotonic() >= deadline:
                raise TransferError(f'{operation.transport} 文件通道没有及时回执', 504)
            if done.is_set():
                time.sleep(.010)
            else:
                done.wait(.025)
        check()
        if overflow.is_set():
            raise TransferError(f'{operation.transport} 文件通道返回的数据过长', 502)
        frame = re.search(rb'\x1e' + marker.encode() + rb':(rejected|[0-9]{1,3})\r?\n\Z', output)
        if frame and frame[1] == b'rejected':
            raise TaskError('板卡或启动编号已变化，未执行文件操作', 409)
        if process.returncode != 0 or not frame or frame[1] != b'0':
            raise TransferError(f'{operation.transport} 文件通道未确认本次操作', 502)
        return output[:frame.start()].decode('utf-8', 'replace')
    finally:
        if process.poll() is None or windows_ssh:
            try:
                process.kill()
            except OSError:
                pass
        if not windows_ssh:
            try:
                process.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
        for thread in (writer, reader, stderr_reader):
            if thread is not None:
                thread.join(timeout=1)


class BinaryTransfer:
    """Pass raw file bytes through one shell with bounded, cancellable pipes."""

    def __init__(self, process, transport, marker, timeout, check):
        self.process, self.transport, self.marker = process, transport, marker
        self.timeout, self.check = timeout, check
        self.input = Queue(STREAM_BUFFER_BLOCKS)
        self.output = Queue(STREAM_BUFFER_BLOCKS)
        self.stopped = threading.Event()
        self.reader_done = threading.Event()
        self.writer_done = threading.Event()
        self.stderr_done = threading.Event()
        self.read_failed = False
        self.write_failed = False
        self.input_closed = False
        self.pending = b''
        self.stderr_tail = b''
        self.workers = [threading.Thread(target=action, daemon=True)
                        for action in (self._read_output, self._write_input, self._read_stderr)]
        for worker in self.workers:
            worker.start()

    def _read_output(self):
        try:
            with self.process.stdout as stream:
                while not self.stopped.is_set() and (data := stream.read1(STREAM_BLOCK)):
                    while not self.stopped.is_set():
                        try:
                            self.output.put(data, timeout=STREAM_WAIT)
                            break
                        except Full:
                            continue
        except (EOFError, OSError, ValueError):
            self.read_failed = True
        finally:
            self.reader_done.set()

    def _write_input(self):
        stream = self.process.stdin
        try:
            while not self.stopped.is_set():
                try:
                    data = self.input.get(timeout=STREAM_WAIT)
                except Empty:
                    continue
                if data is None:
                    break
                stream.write(data)
                stream.flush()
        except (EOFError, OSError, ValueError):
            self.write_failed = True
        finally:
            try:
                stream.close()
            except (EOFError, OSError, ValueError):
                self.write_failed = True
            self.writer_done.set()

    def _read_stderr(self):
        try:
            with self.process.stderr as stream:
                while not self.stopped.is_set() and (data := stream.read1(8192)):
                    self.stderr_tail = (self.stderr_tail + data)[-1024:]
        except (EOFError, OSError, ValueError):
            # The caller still requires a complete, nonce-bound receipt.
            pass
        finally:
            self.stderr_done.set()

    def _check(self, deadline):
        self.check()
        if self.stopped.is_set():
            raise TransferError(f'{self.transport} 文件通道已关闭', 502)
        if time.monotonic() >= deadline:
            raise TransferError(f'{self.transport} 文件通道传输超时', 504)

    def _put(self, data):
        deadline = time.monotonic() + self.timeout
        while not self.writer_done.is_set():
            self._check(deadline)
            try:
                self.input.put(data, timeout=STREAM_WAIT)
                return
            except Full:
                continue
        if data is not None:
            raise TransferError(f'{self.transport} 文件通道提前关闭写入', 502)

    def write(self, data):
        if self.input_closed:
            raise TransferError(f'{self.transport} 文件通道写入已结束', 502)
        for offset in range(0, len(data), STREAM_BLOCK):
            self._put(bytes(memoryview(data)[offset:offset + STREAM_BLOCK]))

    def close_input(self):
        if not self.input_closed:
            self._put(None)
            self.input_closed = True

    def read(self, size):
        if size <= 0:
            return b''
        deadline = time.monotonic() + self.timeout
        self._check(deadline)
        while not self.pending:
            try:
                self.pending = self.output.get_nowait()
            except Empty:
                if self.reader_done.is_set():
                    # Account for the final buffer arriving after get_nowait().
                    try:
                        self.pending = self.output.get_nowait()
                    except Empty:
                        if self.read_failed:
                            raise TransferError(f'{self.transport} 文件通道读取失败', 502)
                        return b''
                    break
                self._check(deadline)
                try:
                    self.pending = self.output.get(timeout=STREAM_WAIT)
                except Empty:
                    continue
        data, self.pending = self.pending[:size], self.pending[size:]
        return data

    def readline(self, limit):
        line = bytearray()
        while len(line) < limit:
            part = self.read(min(limit - len(line), 8192))
            if not part:
                break
            head, separator, tail = part.partition(b'\n')
            line.extend(head)
            if separator:
                self.pending = tail + self.pending
                return bytes(line) + separator
        raise TransferError(f'{self.transport} 文件通道未返回完整的文件头', 502)

    def finish(self):
        self.close_input()
        if self.read(1):
            raise TransferError(f'{self.transport} 文件通道返回多余的数据', 502)
        deadline = time.monotonic() + self.timeout
        while not self.stderr_done.is_set() or not self.writer_done.is_set() or self.process.poll() is None:
            self._check(deadline)
            time.sleep(STREAM_WAIT)
        self._check(deadline)
        frame = re.search(rb'\x1e' + self.marker.encode() + rb':(rejected|[0-9]{1,3})\r?\n\Z',
                          self.stderr_tail)
        if frame and frame[1] == b'rejected':
            raise TaskError('板卡或启动编号已变化，未执行文件操作', 409)
        if self.write_failed or self.process.returncode != 0 or not frame or frame[1] != b'0':
            raise TransferError(f'{self.transport} 文件通道未确认本次操作', 502)

    def close(self):
        if self.stopped.is_set():
            return
        self.stopped.set()
        try:
            # Close Paramiko channels even after receipt to release flow control.
            if not isinstance(self.process, subprocess.Popen) or self.process.poll() is None:
                self.process.kill()
        except OSError:
            pass
        if isinstance(self.process, subprocess.Popen):
            try:
                self.process.wait(timeout=2)
            except subprocess.TimeoutExpired:
                pass
        for worker in self.workers:
            worker.join(timeout=1)


@contextmanager
def transfer_shell(manager, device, actor, client_id, channel, check):
    """Bind the work to the current board, boot, and selected noninteractive link."""
    if channel not in ('adb', 'ssh'):
        raise TaskError('文件通道必须是 ADB 或 SSH')
    serial, connection, stop = device.serial, device.connection_id, device.stop
    if not serial or (getattr(manager, 'board_registry', None) or manager.store).has_conflict(serial):
        raise TaskError(f'{channel.upper()} 文件传输需要已识别且身份无冲突的板卡', 409)
    check()
    executable = platform_tools.adb_executable()
    registered = manager.hardware.board_tests.get(serial)
    command_class = AdbCommand if channel == 'adb' else SshCommand
    try:
        if not executable:
            raise ConnectionError('控制机缺少 adb')
        port, endpoint, facts = find_transport(executable, serial, registered, manager=manager, allow_relocation=True)
    except (OSError, subprocess.TimeoutExpired):
        if channel == 'adb':
            raise TaskError('原 USB 调试连接不可用，未执行文件操作', 409) from None
        # When ADB is absent, the collector can learn the SSH host key from UART.
        # This is an identity probe only. The requested file bytes still go by SSH.
        port, endpoint = None, None
        facts = serial_ssh_identity(device, actor, client_id, connection)
    operation = command_class(manager, device, executable, port, facts, registered,
                              '', 0, actor, None, None, None)

    def guard(callback):
        callback()
        if device.serial != serial or device.connection_id != connection or device.stop is not stop:
            raise TaskError('原板卡连接已变化，未执行文件操作', 409)
        operation.check_board()

    guard(check)
    ssh_scope = (operation.channel(endpoint, SimpleNamespace(check=lambda: guard(check)))
                 if channel == 'ssh' else nullcontext())
    adb_close_unconfirmed = False
    with ssh_scope as ssh_channel:
        @contextmanager
        def file_step(check):
            nonlocal adb_close_unconfirmed
            guard(check)
            if channel == 'ssh':
                yield ssh_channel
                return
            if adb_close_unconfirmed:
                raise TransferError('ADB 文件通道未确认关闭，无法继续本次文件操作', 502)
            try:
                native = (NativeAdbFileChannel.prepare(endpoint)
                          if os.environ.get('DECKLAB_NATIVE_ADB_COMMAND') != '0' else None)
            except (OSError, RuntimeError):
                raise TransferError('控制机无法准备 ADB 文件通道', 502) from None
            try:
                guard(check)
                yield native if native is not None else operation.cli_arguments(endpoint)
            finally:
                if native is not None and not native.close():
                    adb_close_unconfirmed = True

        def run(command, timeout, *, check=check):
            with file_step(check) as transport:
                return _run_script(operation, transport, command, timeout, lambda: guard(check))

        @contextmanager
        def open_stream(command, timeout=45, *, check=check):
            with file_step(check) as transport:
                marker = 'DECKLAB-TRANSFER-' + secrets.token_hex(12)
                wrapper = remote_command(command, operation.serial, operation.boot_id, marker, stdin=True,
                                         receipt_stderr=True)
                try:
                    process = operation.spawn(transport, wrapper, subprocess.PIPE)
                except (OSError, EOFError):
                    raise TransferError(f'控制机无法打开 {operation.transport} 文件通道', 502) from None
                pipe = BinaryTransfer(process, operation.transport, marker, timeout, lambda: guard(check))
                try:
                    yield pipe
                finally:
                    pipe.close()

        run.open_stream = open_stream
        yield run
