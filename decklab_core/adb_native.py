"""Collector client for the station-wide Go transport and policy service."""
import atexit
import errno
import json
import os
import re
import select
import socket
import struct
import subprocess
import threading
import time
from contextlib import suppress

from .adb_protocol import read_exact
from .transactions import TransactionError


_HEADER = struct.Struct('<BI')
_INPUT = 0
_OUTPUT = (1, 2)
_EXIT = 3
_CLOSE_STDIN = 4
_RESIZE = 5
_READY = 6
_ERROR = 7
_USB_ENDPOINTS = 8
_POLICY_DECISION = 9
_UART_HEALTH = 10
_COM_WRITTEN = 11
_COM_UNSUPPORTED = 12
_COMMAND_START = 13
_COMMAND_STARTED = 14
_COMMAND_UNSUPPORTED = 15
_CONTROL_CONFLICT = 17
_COM_CHALLENGE = 20
_COM_ANSWER = 21
_COM_RESULT = 22
_BMC_OBSERVATION = 23
_COM_CHALLENGE_FIELDS = struct.Struct("<16sII")
_COM_RECEIPT = struct.Struct("<16sIB")
_MAX_FRAME = 1024 * 1024


class StationAdbWorker:
    def __init__(self):
        self._lock = threading.Lock()
        self._process = self._bootstrap = None
        self._binary = None
        self._com_supported = False
        self._com_guarded_write = False
        self._ssh_supported = False
        self._adb_command_supported = False
        self._adb_transfer_supported = False
        self._ssh_command_supported = False
        self._redfish_supported = False
        self._redfish_processor_pin = False
        self._bmc_supported = False
        self._bmc_observe_supported = False
        self._home_assistant_supported = False
        self._home_assistant_inventory_supported = False
        self._home_assistant_timed_power_supported = False
        self._flash_snapshot_supported = False
        self._task_issue_supported = False
        self._task_recovery_supported = False
        self._maintenance_gate_supported = False
        self._external_board_driver_supported = False
        self._relay_supported = False
        self._terminal_control_supported = False

    def _stop(self):
        process, self._process, self._bootstrap = self._process, None, None
        self._binary = None
        self._com_supported = False
        self._com_guarded_write = False
        self._ssh_supported = False
        self._adb_command_supported = False
        self._adb_transfer_supported = False
        self._ssh_command_supported = False
        self._redfish_supported = False
        self._redfish_processor_pin = False
        self._bmc_supported = False
        self._bmc_observe_supported = False
        self._home_assistant_supported = False
        self._home_assistant_inventory_supported = False
        self._home_assistant_timed_power_supported = False
        self._flash_snapshot_supported = False
        self._task_issue_supported = False
        self._task_recovery_supported = False
        self._maintenance_gate_supported = False
        self._external_board_driver_supported = False
        self._relay_supported = False
        self._terminal_control_supported = False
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
                info = json.loads(process.stdout.readline(512))
                port, key = info['port'], info['key']
                maintenance_gate = info.get('maintenance_gate', False)
                if (info['version'] != 1 or type(port) is not int or not 1 <= port <= 65535
                        or not re.fullmatch('[0-9a-f]{64}', key) or type(maintenance_gate) is not bool):
                    raise ValueError
                if process.poll() is not None:
                    raise ValueError
                self._bootstrap = port, key
                self._com_supported = info.get('com_capture') is True
                self._com_guarded_write = info.get('com_guarded_write') is True
                self._ssh_supported = info.get('ssh_terminal') is True
                self._adb_command_supported = info.get('adb_command') is True
                self._adb_transfer_supported = info.get('adb_transfer') is True
                self._ssh_command_supported = info.get('ssh_command') is True
                self._redfish_supported = info.get('redfish_control') is True
                self._redfish_processor_pin = info.get('redfish_processor_pin') is True
                self._bmc_supported = info.get('bmc_control') is True
                self._bmc_observe_supported = info.get('bmc_observe') is True
                self._home_assistant_supported = info.get('home_assistant_control') is True
                self._home_assistant_inventory_supported = info.get('ha') in (1, 2)
                self._home_assistant_timed_power_supported = info.get('ha') == 2
                self._flash_snapshot_supported = info.get('flash_snapshot') is True
                self._task_issue_supported = info.get('task_issue') is True
                self._task_recovery_supported = info.get('task_recovery') is True
                self._maintenance_gate_supported = maintenance_gate
                self._external_board_driver_supported = info.get('external_board_driver') is True
                self._relay_supported = info.get('serial_relay') is True
                self._terminal_control_supported = info.get('terminal_control') is True
                self._binary = binary
                return self._bootstrap
            except (ValueError, TypeError, KeyError, OSError) as error:
                self._stop()
                raise ConnectionError('本机 ADB 终端组件无法启动') from error
            finally:
                timer.cancel()

    def supports_com(self, binary):
        self.bootstrap(binary)
        return self._com_supported

    def com_bootstrap(self, binary):
        endpoint = self.bootstrap(binary)
        with self._lock:
            if self._bootstrap != endpoint:
                raise ConnectionError('Windows COM 采集组件已变化')
            return endpoint, self._com_guarded_write

    def supports_ssh(self, binary):
        self.bootstrap(binary)
        return self._ssh_supported

    def supports_adb_command(self, binary):
        self.bootstrap(binary)
        return self._adb_command_supported

    def supports_adb_transfer(self, binary):
        self.bootstrap(binary)
        return self._adb_transfer_supported

    def supports_ssh_command(self, binary):
        self.bootstrap(binary)
        return self._ssh_command_supported

    def supports_terminal_control(self, binary):
        self.bootstrap(binary)
        return self._terminal_control_supported


    def supports_relay(self, binary):
        self.bootstrap(binary)
        return self._relay_supported

    def supports_flash_snapshot(self, binary):
        self.bootstrap(binary)
        return self._flash_snapshot_supported

    def supports_task_issue(self, binary):
        self.bootstrap(binary)
        return self._task_issue_supported

    def supports_task_recovery(self, binary):
        self.bootstrap(binary)
        return self._task_recovery_supported

    def supports_maintenance_gate(self, binary):
        self.bootstrap(binary)
        return self._maintenance_gate_supported

    def supports_external_board_driver(self, binary):
        self.bootstrap(binary)
        return self._external_board_driver_supported

    def supports_home_assistant(self, binary):
        self.bootstrap(binary)
        return self._home_assistant_supported

    def supports_home_assistant_inventory(self, binary):
        self.bootstrap(binary)
        return self._home_assistant_inventory_supported

    def supports_home_assistant_timed_power(self, binary):
        self.bootstrap(binary)
        return self._home_assistant_timed_power_supported

    def supports_bmc(self, binary):
        self.bootstrap(binary)
        return self._bmc_supported

    def supports_bmc_observation(self, binary):
        self.bootstrap(binary)
        return self._bmc_observe_supported

    def supports_redfish(self, binary, *, processor_pin=False):
        self.bootstrap(binary)
        return self._redfish_supported and (not processor_pin or self._redfish_processor_pin)


_worker = StationAdbWorker()
atexit.register(_worker.close)


class NativeAdbTerminal:
    def __init__(self, sock):
        self._sock = sock

    @classmethod
    def _connect(cls, binary, operation, *, timeout, com_endpoint=None, **parameters):
        guarded_com = False
        if operation == 'open-com':
            com_endpoint, guarded_com = _worker.com_bootstrap(binary)
        port, key = com_endpoint if com_endpoint is not None else _worker.bootstrap(binary)
        request = json.dumps({'key': key, 'operation': operation, **parameters})
        sock = socket.create_connection(('127.0.0.1', port), timeout=timeout)
        terminal = cls(sock)
        terminal.com_endpoint = (port, key) if operation == 'open-com' else None
        terminal.com_guarded_write = guarded_com
        try:
            sock.sendall(request.encode() + b'\n')
            return terminal
        except BaseException:
            terminal.close()
            raise

    @classmethod
    def _request(cls, binary, operation, *, timeout=11, **parameters):
        terminal = cls._connect(binary, operation, timeout=timeout, **parameters)
        try:
            channel, data = terminal._read_frame()
            terminal._sock.settimeout(5)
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

    def _read_frame(self, *, raise_remote_error=True, read=None):
        if read is None:
            def read(size):
                return read_exact(self._sock, size)
        channel, length = _HEADER.unpack(read(_HEADER.size))
        if length > _MAX_FRAME:
            raise ConnectionError('本机 ADB 终端数据长度无效')
        data = read(length)
        if channel == _ERROR and raise_remote_error:
            raise ConnectionError(data.decode(errors='replace'))
        return channel, data

    def _checked_frame(self, check_time):
        def read(size):
            result = bytearray()
            while len(result) < size:
                remaining = check_time()
                if select.select([self._sock], [], [], min(.1, remaining))[0]:
                    chunk = self._sock.recv(size - len(result))
                    if not chunk:
                        raise ConnectionError()
                    result.extend(chunk)
            return bytes(result)

        return self._read_frame(raise_remote_error=False, read=read)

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


class NativeAdbCommand:
    """An authenticated, selected ADB transport awaiting one guarded shell."""

    @classmethod
    def supported_by(cls, binary):
        return _worker.supports_adb_command(binary)

    @classmethod
    def prepare(cls, binary, endpoint):
        transport, channel, data = NativeAdbTerminal._request(binary, 'run-command', transport_id=endpoint)
        if channel == _COMMAND_UNSUPPORTED and not data:
            transport.close()
            return None
        if channel != _READY or data:
            transport.close()
            raise ConnectionError('本机 ADB 组件未确认命令通道')
        return cls(transport)

    def __init__(self, transport):
        self._transport = transport
        self._done = threading.Event()
        self._start_error = None
        self.input_failed = False
        self.returncode = 1

    def _write_frame(self, channel, data=b''):
        self._transport._sock.sendall(_HEADER.pack(channel, len(data)) + data)

    def start(self, command, input_stream):
        self._input_stream = input_stream
        try:
            self._write_frame(_COMMAND_START, command.encode())
            # A valid shell can remain silent for the entire job timeout.
            self._transport._sock.settimeout(None)
        except OSError as error:
            # A partial dispatch is already uncertain. Do not make a second
            # attempt or raise into the collector's pre-issuance error path.
            self._start_error = error
        return self

    def _input_chunks(self):
        if self._input_stream != subprocess.DEVNULL:
            while chunk := self._input_stream.read(65536):
                yield chunk

    def _send_input(self, stderr):
        try:
            for chunk in self._input_chunks():
                try:
                    self._write_frame(_INPUT, chunk)
                except OSError:
                    # The shell can finish without consuming all of stdin.
                    # Preserve any exit receipt still waiting to be read.
                    return
        except (OSError, ValueError):
            self.input_failed = True
            stderr('无法读取 ADB 命令输入文件\n'.encode())
            self.kill()
            return
        try:
            self._write_frame(_CLOSE_STDIN)
        except OSError:
            pass

    def receive(self, stdout, stderr):
        sender = None
        try:
            if self._start_error is not None:
                raise self._start_error
            channel, data = self._transport._read_frame(raise_remote_error=False)
            if channel == _ERROR:
                stderr(data + b'\n')
                return
            if channel != _COMMAND_STARTED or data:
                raise ConnectionError('本机 ADB 组件未确认命令已下发')
            sender = threading.Thread(target=self._send_input, args=(stderr,), daemon=True)
            sender.start()
            while True:
                channel, data = self._transport._read_frame(raise_remote_error=False)
                if channel == _ERROR:
                    stderr(data + b'\n')
                    break
                if channel == _EXIT and len(data) == 1:
                    self.returncode = data[0]
                    break
                if channel not in _OUTPUT:
                    raise ConnectionError('本机 ADB 组件返回了无效命令通道')
                (stdout if channel == _OUTPUT[0] else stderr)(data)
        except OSError as error:
            stderr(('ADB transport disconnected: ' + str(error) + '\n').encode())
        finally:
            self.kill()
            if sender:
                sender.join(1)
            self.close()
            self._done.set()

    def close(self):
        self._transport.close()

    def poll(self):
        return self.returncode if self._done.is_set() else None

    def kill(self):
        try:
            self._transport.interrupt()
        except OSError:
            pass

    def wait(self):
        self._done.wait()
        return self.returncode


class NativeUartCapture:
    def __init__(self, transport):
        self._transport = transport
        self._released = False
        self._aligned = True
        self._stop_requested = False
        self._stop_lock = threading.Lock()

    @classmethod
    def open(cls, binary, *, path, identity, settings):
        parameters = {'path': path, 'identity': identity, 'baud': settings.baud,
                      'data_bits': settings.data_bits, 'parity': settings.parity,
                      'stop_bits': settings.stop_bits, 'flow_control': settings.flow_control}
        transport, channel, data = NativeAdbTerminal._request(binary, 'open-uart', timeout=2, uart=parameters)
        if channel != _READY or data:
            transport.close()
            raise ConnectionError('本机串口组件未确认已打开连接')
        transport._sock.settimeout(2)
        return cls(transport)

    def receive(self):
        try:
            if not select.select([self._transport._sock], [], [], 0.5)[0]:
                return None, False
            channel, data = self._transport._read_frame(raise_remote_error=False)
        except (OSError, ValueError):
            self._aligned = False
            raise
        if channel == _ERROR:
            raise ConnectionError(data.decode(errors='replace'))
        if channel == _EXIT and not data:
            self._released = True
            raise OSError(errno.EIO, '串口 EOF')
        if channel == _UART_HEALTH and not data:
            return None, True
        if channel == _OUTPUT[0] and data:
            return data, True
        self._aligned = False
        raise ConnectionError('本机串口组件返回了无效的采集数据')

    def close(self):
        """Drain received bytes and require proof that the reader released the tty."""
        chunks = []
        try:
            if self._aligned and not self._released:
                sock = self._transport._sock
                self.request_stop()
                deadline = time.monotonic() + 3
                while not self._released:
                    left = deadline - time.monotonic()
                    if left <= 0:
                        break
                    sock.settimeout(left)
                    channel, data = self._transport._read_frame(raise_remote_error=False)
                    if channel == _EXIT and not data:
                        self._released = True
                    elif channel == _OUTPUT[0] and data:
                        chunks.append(data)
                    elif channel != _ERROR and not (channel == _UART_HEALTH and not data):
                        break
        except OSError:
            pass
        finally:
            self._transport.close()
        return self._released, chunks

    def request_stop(self):
        with self._stop_lock:
            if not self._stop_requested:
                self._stop_requested = True
                self._transport._sock.shutdown(socket.SHUT_WR)


class GuardedCOMWriteError(OSError):
    def __init__(self, code, written_bytes, message, operation_id=None):
        super().__init__(message)
        self.code = code
        self.written_bytes = written_bytes
        self.operation_id = operation_id.hex() if operation_id is not None else None


def guarded_com_write_enabled():
    return os.environ.get('DECKLAB_NATIVE_COM_GUARDED_WRITE') == '1'


class NativeComCapture(NativeUartCapture):
    def __init__(self, transport, binary, session):
        super().__init__(transport)
        self._binary = binary
        self._session = session
        self.guarded_write_supported = getattr(transport, 'com_guarded_write', False) is True
        self._com_endpoint = getattr(transport, 'com_endpoint', None)

    @classmethod
    def open(cls, binary, *, port, settings, verify, passive_modem=False):
        try:
            if not _worker.supports_com(binary):
                return None
        except OSError:
            # No COM request has been made by this collector yet.
            return None
        parameters = {'path': port, 'baud': settings.baud, 'data_bits': settings.data_bits,
                      'parity': settings.parity, 'stop_bits': settings.stop_bits, 'flow_control': settings.flow_control}
        if passive_modem:
            parameters['passive_modem'] = True
        transport, channel, data = NativeAdbTerminal._request(binary, 'open-com', timeout=5, uart=parameters)
        try:
            if channel == _COM_UNSUPPORTED and not data and verify():
                transport.close()
                return None
            if channel != _READY or data:
                raise ConnectionError('本机组件未确认 Windows COM 句柄')
            if not verify():
                raise ConnectionError('串口已重新枚举')
            transport._sock.sendall(_HEADER.pack(_READY, 0))
            channel, data = transport._read_frame()
            if channel == _COM_UNSUPPORTED and not data and verify():
                transport.close()
                return None
            if channel != _READY or not re.fullmatch(b'[0-9a-f]{64}', data):
                raise ConnectionError('本机组件未确认 Windows COM 配置')
        except BaseException:
            transport.close()
            raise
        transport._sock.settimeout(2)
        return cls(transport, binary, data.decode('ascii'))

    def write(self, data):
        if not data:
            return 0
        if len(data) > _MAX_FRAME:
            raise OSError('Windows COM 写入数据过大')
        transport, channel, reply = NativeAdbTerminal._request(self._binary, 'write-com', timeout=5,
                                                              com_session=self._session)
        try:
            if channel != _READY or reply:
                raise ConnectionError('本机组件未确认 Windows COM 写入请求')
            transport._sock.settimeout(6)
            try:
                transport._sock.sendall(_HEADER.pack(_INPUT, len(data)) + data)
                channel, reply = transport._read_frame()
                if channel != _COM_WRITTEN or len(reply) != 4:
                    raise ConnectionError('Windows COM 写入回执无效')
                return struct.unpack('<I', reply)[0]
            except OSError as error:
                raise OSError('Windows COM 未确认写入结果，可能已发送部分内容') from error
        finally:
            transport.close()

    def write_guarded(self, data, lease):
        if not data or len(data) > _MAX_FRAME:
            raise GuardedCOMWriteError('com-write-not-started', 0, 'Windows COM 写入数据长度无效')
        if not self.guarded_write_supported or self._com_endpoint is None:
            raise GuardedCOMWriteError('com-write-not-started', 0, 'Windows COM 写入授权通道不可用')

        def check_attachment():
            lease.check_local()
            if lease.device.fd is not self:
                raise TransactionError('stale', '串口已重新枚举')

        check_attachment()
        try:
            # Reuse the endpoint and key that opened the current COM handle.
            # Reconnecting to a restarted worker would use a different handle.
            transport = NativeAdbTerminal._connect(
                self._binary, 'write-com-guarded', timeout=max(.001, lease.deadline - time.monotonic()),
                com_endpoint=self._com_endpoint, com_session=self._session)
        except OSError as error:
            raise GuardedCOMWriteError('com-write-not-started', 0, 'Windows COM 未确认开始写入') from error
        try:
            def interrupt():
                # The separate write socket keeps its read half for the receipt.
                # This callback may run while the submitter waits for registry I/O.
                with suppress(OSError):
                    transport._sock.shutdown(socket.SHUT_WR)

            with lease.interrupt_on_cancel(interrupt):
                check_attachment()
                try:
                    channel, operation_id = transport._read_frame()
                    if channel != _READY or len(operation_id) != 16:
                        raise ConnectionError('Windows COM 开始回执无效')
                except OSError as error:
                    raise GuardedCOMWriteError('com-write-not-started', 0, 'Windows COM 未确认开始写入') from error
                check_attachment()
                transport._sock.settimeout(max(.001, lease.deadline + 1 - time.monotonic()))
                accepted = ordinal = 0
                approved = payload_sent = False
                try:
                    transport._sock.sendall(_HEADER.pack(_INPUT, len(data)) + data)
                    payload_sent = True
                except OSError:
                    interrupt()
                try:
                    while True:
                        channel, reply = transport._read_frame(raise_remote_error=False)
                        if channel == _COM_RESULT:
                            break
                        if channel != _COM_CHALLENGE or len(reply) != _COM_CHALLENGE_FIELDS.size:
                            raise ConnectionError('Windows COM 写入授权请求无效')
                        _, attempt, prefix = _COM_CHALLENGE_FIELDS.unpack(reply)
                        if (attempt != ordinal + 1 or not accepted <= prefix < len(data)
                                or prefix > accepted and not approved):
                            raise ConnectionError('Windows COM 写入授权顺序无效')
                        ordinal, accepted = attempt, prefix
                        approved = False
                        if not payload_sent:
                            continue
                        try:
                            check_attachment()
                            lease.check(recheck_registry=True)
                            check_attachment()
                            transport._sock.sendall(_HEADER.pack(_COM_ANSWER, len(reply) + 1) + reply + b'\x01')
                            approved = True
                        except TransactionError:
                            interrupt()
                        except OSError:
                            # An authorization frame may have reached the driver.
                            approved = True
                            interrupt()
                    if len(reply) != _COM_RECEIPT.size:
                        raise ConnectionError('Windows COM 写入回执无效')
                    received_id, written, status = _COM_RECEIPT.unpack(reply)
                    if (received_id != operation_id or not accepted <= written <= len(data)
                            or written > accepted and not approved or not 0 <= status <= 4
                            or status == 0 and (not approved or written != len(data))
                            or status in (1, 2, 3) and written == len(data)):
                        raise ConnectionError('Windows COM 写入回执与请求不一致')
                except OSError as error:
                    raise GuardedCOMWriteError('com-write-unknown', accepted,
                                               'Windows COM 写入结果未确认，请查看原会话输出',
                                               operation_id) from error
                if status == 0:
                    return written
                codes = ('', 'com-write-denied', 'com-write-cancelled', 'com-write-failed', 'com-write-unknown')
                messages = ('', 'Windows COM 写入未获授权', 'Windows COM 写入已取消', 'Windows COM 写入失败',
                            'Windows COM 写入结果未确认，请查看原会话输出')
                raise GuardedCOMWriteError(codes[status], written, messages[status], operation_id)
        finally:
            transport.close()

    def cancel_read(self):
        self.request_stop()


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


def decide_board_maintenance(binary, payload):
    if not _worker.supports_maintenance_gate(binary):
        return None
    return _policy.evaluate(binary, 'board-maintenance', payload)


def decide_terminal_control(payload):
    from .native_binary import bundled_gateway
    binary = bundled_gateway()
    if binary is None or not _worker.supports_terminal_control(binary):
        return None
    return _policy.evaluate(binary, 'terminal-control', payload).get('code', 'denied')


def decide_task_policy(binary, payload):
    if payload.get('event') == 'issue' and not _worker.supports_task_issue(binary):
        return None
    if payload.get('event') == 'recover-holds' and not _worker.supports_task_recovery(binary):
        return None
    return _policy.evaluate(binary, 'task-policy', payload)


def decide_flash_snapshot(binary, payload):
    return _policy.evaluate(binary, 'flash-snapshot', payload)


def supports_external_board_driver(binary):
    return _worker.supports_external_board_driver(binary)
