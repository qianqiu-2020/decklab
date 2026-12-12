"""Private process channel for a collector-owned native registry service."""
from contextlib import contextmanager
import json
import os
from pathlib import Path
import queue
import re
import secrets
import stat
import subprocess
import sys
import threading
import time

from .flash_runner import public_plan
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError, TASK_ID


APPLICATION_ID = 0x444C5247
VERSION = 1
GUARDED_VERSION = 2
MAX_REQUEST = 8192
MAX_BOARD_STATE = 72 << 10
MAX_FLASH_OBSERVATION = 128 << 10
MAX_FLASH_PROBE = 1 << 20
# Same request limit as the Go wiring-diagnosis operation.
MAX_WIRING_REQUEST = 16 << 10
MAX_FLASH_PLAN = 3 << 20
MAX_IMAGE_TASK = 9 << 20
MAX_REPLY = (20 << 20) + 1
MAX_PARALLEL_AUDITS = 32
MAX_PARALLEL_SERIAL_AUTHORIZATIONS = 32
# Local contention must not shorten the deadline for a request given to Go.
ADMISSION_TIMEOUT = 2
TIMEOUT = 10
EXIT_TIMEOUT = 3
STARTUP_TIMEOUT = 30
_SLOW = '注册库响应慢，请稍后重试'
# Keep a closed list. In particular, a flash target snapshot can change
# generations, and a serial write authorization belongs to the write path.
_READ_ACTIONS = {
    'board-directory': ('snapshot', 'lookup', 'archive-aliases', 'switch-pending', 'attachment',
                        'probe-settings', 'latest-flash-os', 'serial-rescue-blocked'),
    'board-lease': ('status', 'check', 'serial-access'),
    'terminal-journal': ('capture', 'history', 'login-metadata', 'identified'),
    'board-usage': ('list',), 'board-ssh-login': (None,), 'terminal-audit': ('commands',),
    'artifact': ('read', 'task', 'scan'),
    'flash-observation': ('get', 'recoverable', 'presence', 'download-ports'),
    'image-prepare': ('cache',),
    'query': (None,), 'port-history': (None,), 'wiring-diagnosis': ('classify',),
}
_PERIODIC = {('board-identity', 'touch'), ('board-usage', 'record'), ('board-usage', 'prune')}


# Background writes that can wait for the next scan. Once dispatched, all
# remain ordinary mutations: a timeout makes the outcome unknown and is fatal.
_DEFER_WHILE_SLOW = {
    'flash-observation': ('snapshot',),
    'terminal-journal': ('capture-log',),
    'board-identity': ('attach-connection', 'record-adb-path', 'register-observed-bmc'),
}


def _background_write(operation, params):
    action = params.get('action')
    if operation == 'artifact' and action == 'change':
        change = params.get('change')
        return isinstance(change, dict) and change.get('state') == 'expired'
    if operation == 'board-identity' and action == 'bind':
        info = params.get('info')
        return isinstance(info, dict) and info.get('serial_source') == 'redfish' and params.get('path') == ''
    return action in _DEFER_WHILE_SLOW.get(operation, ())


def _abandonable(operation, action):
    return (action in _READ_ACTIONS.get(operation, ()) or
            isinstance(action, str) and (operation, action) in _PERIODIC)


# One bounded sink per process. A blocked journal must never hold the wire,
# admission or shutdown, even across owner restarts.
_messages = queue.Queue(maxsize=64)
_log_start = threading.Lock()


def _drain_messages():
    while True:
        message = _messages.get()
        try:
            print(message, file=sys.stderr, flush=True)
        except Exception:
            pass
        finally:
            _messages.task_done()


_log_thread = threading.Thread(target=_drain_messages, name='registry-log', daemon=True)


def _journal(message):
    try:
        _messages.put_nowait(message)
    except queue.Full:
        pass


_WORKER_EXIT_REASONS = {65: 'invalid-request-frame', 66: 'reply-failed', 67: 'worker-deadline',
                        68: 'database-connection-lost', 69: 'attachment-guard-lost',
                        70: 'worker-operation-failed'}
_FLASH_DIAGNOSTIC_ACTIONS = {
    'control-download': ('prepare', 'candidate', 'publish', 'stopped'),
    'flash-observation': ('snapshot', 'get', 'recoverable', 'presence', 'download-ports'),
    'image-prepare': ('cache',),
}

_ERRORS = {400: 'invalid task registry request', 403: 'task access denied', 404: 'task not found',
           409: 'task request conflict', 413: 'task query response too large'}
_INPUT_ERRORS = {'invalid task query', 'invalid task actor', 'invalid flash request ID', 'invalid flash event cursor', 'invalid task pagination',
                 'invalid task target serial', 'invalid flash target filter', 'invalid task connection', 'invalid file transfer task', 'invalid file transfer task transition',
                 'select a task ID or request ID, not both', 'invalid fleet allocation'}
_BOARD_DENIALS = frozenset((
    'execution lease is stale', 'execution lease requires recovery', 'board execution is owned by another client',
    'current execution lease is required', 'board operation or recovery hold is active', 'board task is still active',
    'previous board still has an execution lease',
    'board execution lease no longer matches the accepted task', 'board task no longer owns both resources',
    'board or USB endpoint is reserved by another task', 'pending UART is reserved for slot identification',
    'station USB enumeration is in use by another identification or flash task',
))
_BOARD_IDENTITY_ERRORS = frozenset((
    'connection already belongs to another board; prepare a board switch first',
    '标签已被其他设备使用', '冲突记录已变化，请重新识别并确认',
    '档案不存在，无法核实冲突归属', '候选档案或 EEPROM 正式身份不满足自动迁移条件',
    '开发板刷机维护占用尚未释放，不能修改身份', 'invalid board identity document',
    'invalid board attachment path', 'invalid connection identity', '无效的日志别名', '无效的日志别名请求',
    'board identity is missing or conflicts with another attachment',
    'invalid slot pair request',
    'controlled download task or USB attachment changed',
    'download target identity does not match the original board',
    'controlled download USB endpoint is reserved',
))
# The Go worker replies with this 500 when the port-history bookkeeping of a
# bind fails. The bind is rolled back and the worker keeps serving.
PORT_HISTORY_UPDATE_FAILED = 'port history update failed'
_ARTIFACT_ERRORS = {
    400: ('invalid artifact registry request', 'invalid artifact filename', 'invalid artifact task',
          'download artifact requires a task'),
    404: ('artifact not found',),
    409: ('artifact changed before metadata was committed', 'invalid artifact transition',
          'artifact is owned by an active task', 'artifact ID already reserved'),
    413: ('invalid artifact direction or size', 'artifact quota exceeded'),
    503: ('insufficient free space for artifact',),
}
_FLASH_OBSERVATION_ERRORS = {
    400: ('invalid USB flash target request',),
    404: ('USB flash target not found',),
    409: ('USB flash connection changed; detect the device again',
          'multiple flashing devices occupy the same physical selector'),
    413: ('USB flash target response too large',),
    502: ('flashing discovery returned an invalid device list',
          'flashing discovery returned an invalid USB selector',
          'invalid flashing discovery attachment plan',
          'flashing discovery attachment plan conflicts with stored identity'),
    503: ('USB flash target read timed out',),
}
_FLASH_PROBE_ERRORS = {
    400: ('invalid USB capability probe request', 'invalid USB capability record', 'invalid custom Fastboot sequence'),
    403: ('only a human operator can confirm flash recovery', 'unidentified USB targets require the web owner',
          'custom Fastboot requires the web owner'),
    404: ('flash board is not registered',),
    409: ('flash USB target generation or identity changed',
          'conflicting USB board identity; resolve the duplicate before probing',
          'task has no native USB capability probe', 'task has no USB capability probe recovery',
          'Fastboot download file changed or is occupied',
          'confirm that the original flashing process has stopped and provide a reason'),
    423: ('board or flash endpoint is reserved by another operation', *_BOARD_DENIALS),
}
_FLASH_PREPARE_ERRORS = {
    400: ('invalid USB storage inventory request', 'invalid ordinary flash request', 'invalid URL flash request or receipt'),
    403: ('USB storage inventory requires the web owner', 'ordinary flash requires the web owner',
          'ordinary flash requires a maintainer grant', 'ordinary flash requires an authorized actor',
          'URL flash requires the web owner'),
    409: ('USB storage inventory task or attachment changed',
          'USB storage inventory requires a verified K3 flashing profile',
          'flash USB target generation or identity changed',
          'conflicting USB board identity; resolve the duplicate before probing',
          'ordinary flash task, plan or attachment changed', 'ordinary flash source artifacts changed',
          'URL flash task, source or USB attachment changed', 'URL flash requires a verified K1 or K3 loader'),
    413: ('USB storage inventory receipt is too large', 'ordinary flash receipt is too large'),
    423: ('USB storage inventory endpoint is already reserved', 'URL flash USB endpoint is already reserved', 'board operation or recovery hold is active',
          'board task is still active', *_BOARD_DENIALS),
    502: ('flashing discovery returned an invalid USB selector',),
}


def _unavailable():
    return RegistryUnavailable()


def _task_error(reply, status, detail=None):
    """Build a TaskError and keep the blocking task Go named with the 423."""
    error = TaskError(reply.get('detail') if detail is None else detail, status)
    blocking = reply.get('blocking_task_id')
    if isinstance(blocking, str) and TASK_ID.fullmatch(blocking):
        error.blocking_task_id = blocking
    return error


def _reported_conflict(detail):
    """A conflict sentence the registry wrote for the operator.

    Replacing every unlisted conflict with one generic sentence left the
    browser unable to say what changed, so a plain authored message reaches
    the caller. Paths and control characters keep the generic sentence.
    """
    return (isinstance(detail, str) and 3 <= len(detail) <= 200
            and not any(ord(char) < 32 for char in detail)
            and '/' not in detail and '\\' not in detail)


def production_registry_identity(path):
    if os.name == 'nt':
        from .native_registry_windows import registry_identity
        return registry_identity(path)
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode):
        raise OSError('the registry is not a regular file')
    return info.st_dev, info.st_ino


class NativeRegistryOwner:
    """Own the child pipes. The collector retains the outer station lock."""

    def __init__(self, binary, collector_lock, schema, *, original_identity=None, runtime=None):
        if type(schema) is not int or schema not in (16, 17):
            raise ValueError('unsupported native registry schema')
        if runtime not in (None, 'desktop', 'board', 'station', 'production'):
            raise ValueError('unsupported native registry runtime')
        self._station = collector_lock
        self._base = collector_lock.path.parent.resolve()
        self._path = self._base / 'registry.sqlite3'
        self._binary = Path(binary).resolve()
        self._schema = schema
        self._runtime = runtime
        self._runtime_taken = False
        self._guarded = getattr(collector_lock, 'native_attachment', False)
        if runtime == 'production' and not self._guarded:
            raise ValueError('production registry requires a guarded collector lock')
        self._file_identity = None
        self._original_identity = original_identity
        self._proc = None
        self._threads = ()
        self._closed = False
        self._loss = None
        self._sequence = 0
        self._slow_sequence = None
        self._worker_slow = False
        self._retry_at = 0
        self._inventory = threading.local()
        self._timeouts = 0
        self._last_timeout = None
        self._last_reply_at = None
        self._lock = threading.RLock()
        self._serial_authorizations = threading.Condition()
        self._serial_authorization_count = 0
        self._wire = threading.Condition()
        self._requests = queue.SimpleQueue()
        self._pending = {}
        self._parallel_audit = False
        self._parallel_audit_prepare = False
        self._audit_slots = threading.BoundedSemaphore(MAX_PARALLEL_AUDITS)

    def _station_held(self):
        file = self._station.file
        if file is None or file.closed or self._station.path.parent.resolve() != self._base:
            return False
        try:
            if self._guarded:
                return self._guard_adapter().guard_matches(file, self._station.path)
            return os.path.samestat(os.fstat(file.fileno()), self._station.path.stat())
        except (OSError, ValueError):
            return False

    @staticmethod
    def _guard_adapter():
        if sys.platform == 'linux':
            from . import native_registry_linux
            return native_registry_linux
        if os.name == 'nt':
            from . import native_registry_windows
            return native_registry_windows
        raise OSError('native registry parent guard is unavailable on this platform')

    def __enter__(self):
        if self._closed or self._proc is not None or not self._station_held():
            raise _unavailable()
        with _log_start:
            if _log_thread.ident is None:
                _log_thread.start()
        epoch = secrets.token_hex(16)
        handles = {}
        version = GUARDED_VERSION if self._guarded else VERSION
        try:
            production = self._runtime == 'production'
            self._file_identity = production_registry_identity(self._path) if production else self._path.stat()
            if self._original_identity is not None and (
                    self._file_identity != self._original_identity if production else
                    not os.path.samestat(self._file_identity, self._original_identity)):
                raise _unavailable()
            if self._guarded:
                self._proc, handles = self._guard_adapter().start_worker(self._binary, self._base, self._station.file)
            else:
                self._proc = subprocess.Popen([str(self._binary), 'station-registry-service', str(self._base)],
                                              stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                              stderr=subprocess.PIPE, close_fds=True)
        except OSError:
            self._closed = True
            raise _unavailable() from None
        self._threads = tuple(threading.Thread(target=worker, args=(self._proc,), name=name, daemon=True)
                              for worker, name in ((self._write_requests, 'native-registry-writer'),
                                                   (self._read_replies, 'native-registry-reader'),
                                                   (self._drain_stderr, 'native-registry-stderr')))
        try:
            for thread in self._threads:
                thread.start()
            operation = 'prepare' if production else 'attach'
            request = {'version': version, 'operation': operation, 'epoch': epoch,
                       'application_id': APPLICATION_ID, 'schema': self._schema, **handles}
            if self._runtime is not None:
                request['runtime'] = self._runtime
            reply = self._dispatch(request, time.monotonic() + STARTUP_TIMEOUT)
            if production:
                if not self._valid_attachment(reply, version, epoch, 'prepared') or 'recovered' in reply:
                    self._abort('invalid-prepare-reply')
                operation = 'activate'
                reply = self._dispatch({'version': version, 'operation': operation, 'epoch': epoch},
                                       time.monotonic() + STARTUP_TIMEOUT)
            if (not self._valid_attachment(reply, version, epoch, 'ready')
                    or self._runtime is not None and (type(reply.get('recovered')) is not int
                                                      or reply['recovered'] < 0)):
                self._abort('invalid-ready-reply')
            self.ready = reply
            self._parallel_audit = production and self._schema == 17 and reply.get('terminal_audit_parallel') is True
            self._parallel_audit_prepare = self._parallel_audit and reply.get('terminal_audit_prepare_parallel') is True
        except RegistryUnavailable:
            proc = self._proc
            reason = self.loss_reason()
            self.close()
            if not self._loss or self._loss[1] is None:
                reason += f' (worker exit {proc.returncode})'
            detail = f'registry {operation} failed (budget {STARTUP_TIMEOUT}s): {reason}'
            _journal(detail)
            raise RegistryUnavailable(detail) from None
        except BaseException:
            self.close()
            raise
        return self

    def _valid_attachment(self, reply, version, epoch, status):
        return (type(reply.get('version')) is int and reply['version'] == version
                and reply.get('epoch') == epoch and reply.get('status') == status
                and type(reply.get('application_id')) is int and reply['application_id'] == APPLICATION_ID
                and type(reply.get('schema')) is int and reply['schema'] == self._schema
                and all(isinstance(reply.get(field), str) and reply[field]
                        for field in ('sqlite', 'sqlite_source_id'))
                and reply.get('runtime') == self._runtime
                and (not self._guarded or reply.get('guarded') is True)
                and self.available())

    def available(self):
        proc = self._proc
        return (not self._closed and proc is not None and proc.poll() is None
                and self._station_held() and self._same_registry())

    def health(self):
        with self._wire:
            return {'state': 'degraded' if self._worker_slow or self._slow_sequence is not None else 'ok',
                    'timeouts': self._timeouts, 'last_timeout': self._last_timeout,
                    'last_reply_at': self._last_reply_at}

    def _record_timeout(self, operation, action, seconds):
        self._timeouts += 1
        self._last_timeout = {'operation': operation, 'at': time.time(), 'seconds': seconds}
        label = operation
        if action and _abandonable(operation, action):
            self._last_timeout['action'] = action
            label += '/' + action
        if not self._worker_slow or not _abandonable(operation, action):
            _journal(f'注册库响应超时（{label}，期限 {seconds} 秒）')

    def _drain_stderr(self, proc):
        if proc.stderr is None:
            return
        while not proc.stderr.closed:
            try:
                chunk = proc.stderr.read1(4096)
                if not chunk:
                    break
                # Discard untrusted worker text. Only exit codes are diagnostic.
            except Exception:
                time.sleep(.05)

    def loss_reason(self):
        """Return local state, operation labels and the process exit status."""
        with self._wire:
            if self._loss is not None:
                reason, exit_status = self._loss
            else:
                reason = 'worker-exited'
                proc = self._proc
                exit_status = None if proc is None else proc.poll()
                if exit_status is None:
                    return self._attachment_loss() or 'channel-closed'
        if exit_status is not None:
            worker_reason = _WORKER_EXIT_REASONS.get(exit_status)
            detail = f', {worker_reason}' if worker_reason else ''
            reason += f' (worker exit {exit_status}{detail})'
            if exit_status < 0:
                signal = {-9: 'killed', -11: 'segfault', -6: 'abort', -15: 'terminated'}.get(exit_status, '')
                reason += f' 信号 {-exit_status} {signal}'.rstrip()
        return reason

    def _attachment_loss(self):
        if not self._station_held():
            return 'collector-lock-changed'
        if not self._same_registry():
            return 'registry-identity-changed'
        return None

    def __exit__(self, *_):
        self.close()

    @property
    def registry_identity(self):
        return self._file_identity

    @property
    def runtime(self):
        return self._runtime

    @property
    def supports_desktop(self):
        return self._runtime in ('desktop', 'station', 'production')

    @property
    def supports_desktop_clipboard(self):
        return self.supports_desktop and self.ready.get('desktop_clipboard') is True

    @property
    def supports_board(self):
        return self._runtime in ('board', 'station', 'production')

    @property
    def supports_transfer(self):
        return self._runtime in ('station', 'production')

    def claim_task_runtime(self):
        with self._lock:
            if (self._runtime is None or self._runtime_taken or self._closed
                    or self._proc is None or not self._station_held() or not self._same_registry()):
                raise _unavailable()
            self._runtime_taken = True

    @property
    def request_key_path(self):
        return self._base / '.task-request-hmac.key'

    @property
    def transfer_directory(self):
        return self._base / 'transfers'

    def _same_registry(self):
        try:
            if self._runtime == 'production':
                return production_registry_identity(self._path) == self._file_identity
            return os.path.samestat(self._path.stat(), self._file_identity)
        except OSError:
            return False

    @staticmethod
    def _kill(proc):
        try:
            proc.kill()
        except ProcessLookupError:
            pass

    def _stop_writes(self):
        # The caller holds _wire. Only the first closer sends EOF.
        if not self._closed:
            self._closed = True
            self._requests.put(None)
            self._wire.notify_all()

    def close(self):
        with self._lock:
            with self._serial_authorizations:
                self._serial_authorizations.wait_for(lambda: self._serial_authorization_count == 0)
            with self._wire:
                self._stop_writes()
                proc = self._proc
            if proc is None:
                return
            if self._threads[0].ident is None:
                proc.stdin.close()
            try:
                proc.wait(timeout=EXIT_TIMEOUT)
            except subprocess.TimeoutExpired:
                self._kill(proc)
                proc.wait(timeout=EXIT_TIMEOUT)
            for thread in self._threads:
                if thread.ident is not None:
                    thread.join(timeout=EXIT_TIMEOUT)
            proc.stdout.close()
            if proc.stderr is not None:
                proc.stderr.close()
            with self._wire:
                self._proc = None

    def _fail_channel(self, reason):
        with self._wire:
            proc = self._proc if not self._closed else None
            if not self._closed:
                exit_status = None if proc is None else proc.poll()
                if (reason == 'reply-pipe-closed' and self._pending
                        and _WORKER_EXIT_REASONS.get(exit_status) == 'worker-deadline'):
                    operations = sorted({operation for _, _, operation in self._pending.values()})
                    reason += ' (pending: ' + ', '.join(operations) + ')'
                self._loss = (reason, exit_status)
            self._stop_writes()
            for pending, _, _ in self._pending.values():
                pending.put(None)
            self._pending.clear()
        if proc is not None:
            self._kill(proc)

    def _abort(self, reason='invalid-operation-reply'):
        self._fail_channel(reason)
        raise _unavailable()

    def _write_requests(self, proc):
        try:
            while (frame := self._requests.get()) is not None:
                proc.stdin.write(frame)
                proc.stdin.flush()
        except (OSError, ValueError):
            self._fail_channel('request-pipe-write-failed')
        finally:
            try:
                proc.stdin.close()
            except OSError:
                pass

    def _read_replies(self, proc):
        try:
            while True:
                with self._wire:
                    self._wire.wait_for(lambda: self._pending or self._slow_sequence or self._closed)
                    if not self._pending and (self._closed or not self._slow_sequence):
                        return
                    limit = MAX_REQUEST if 0 in self._pending else MAX_REPLY
                raw = proc.stdout.readline(limit + 1)
                if not raw:
                    # EOF on the pipe may precede the kernel publishing the
                    # exit status. Give the worker a bounded chance to report it.
                    try:
                        proc.wait(timeout=.1)
                    except subprocess.TimeoutExpired:
                        pass
                    self._fail_channel('reply-pipe-closed')
                    return
                if len(raw) > limit or not raw.endswith(b'\n'):
                    self._fail_channel('invalid-reply-frame')
                    return
                reply = json.loads(raw)
                sequence = reply.get('sequence', 0) if isinstance(reply, dict) else None
                if type(sequence) is not int:
                    self._fail_channel('invalid-reply-sequence')
                    return
                with self._wire:
                    self._last_reply_at = time.time()
                    entry = self._pending.get(sequence)
                    if entry is None and 1 <= sequence <= self._sequence:
                        # The channel never reuses a sequence. No expiration or replay.
                        if sequence == self._slow_sequence:
                            self._slow_sequence = None
                            self._worker_slow = False
                            _journal('注册库响应已恢复，已丢弃迟到回复')
                        continue
                    if entry is not None:
                        pending, serial_authorization, _ = entry
                        if serial_authorization and not self._valid_serial_authorization_reply(reply):
                            self._fail_channel('invalid-serial-authorization-reply')
                            return
                        del self._pending[sequence]
                        pending.put(reply)
                if entry is None:
                    self._fail_channel('unexpected-reply-sequence')
                    return
        except (ValueError, RecursionError):
            self._fail_channel('invalid-reply-json')
        except OSError:
            self._fail_channel('reply-pipe-read-failed')

    def _dispatch(self, request, deadline):
        safe = _abandonable(request['operation'], request.get('action'))
        attaching = request['operation'] in ('attach', 'prepare', 'activate')
        limit = {'board-state': (512 << 10) + MAX_REQUEST, 'board-identity': MAX_BOARD_STATE,
                 'board-case-library': MAX_BOARD_STATE, 'team-run': MAX_BOARD_STATE,
                 'terminal-journal': 192 << 10, 'terminal-audit': 192 << 10,
                 'terminal-audit-record': 192 << 10,
                 'transfer-state': MAX_BOARD_STATE, 'flash-observation': MAX_FLASH_OBSERVATION,
                 'flash-probe': MAX_FLASH_PROBE, 'flash-prepare': MAX_FLASH_PLAN,
                 'check-control-wiring': MAX_FLASH_PROBE,
                 'control-download': MAX_FLASH_PROBE,
                 'wiring-diagnosis': MAX_WIRING_REQUEST,
                 'image-prepare': MAX_IMAGE_TASK, 'image-download': MAX_IMAGE_TASK,
                 'flash-preview': MAX_FLASH_PLAN, 'device-preferences': MAX_IMAGE_TASK
                 }.get(request['operation'], MAX_REQUEST)
        pending = queue.SimpleQueue()
        with self._wire:
            if self._closed or self._proc is None or time.monotonic() >= deadline:
                raise _unavailable()
            if safe and self._slow_sequence is not None:
                raise RegistryUnavailable(_SLOW)
            sequence = 0 if attaching else self._sequence + 1
            if not attaching:
                request = dict(request, sequence=sequence)
            try:
                frame = json.dumps(request, ensure_ascii=False, allow_nan=False).encode('utf-8') + b'\n'
            except (TypeError, ValueError):
                raise TaskError(_ERRORS[400], 400) from None
            if len(frame) > limit:
                raise TaskError(_ERRORS[400], 400)
            if not attaching:
                self._sequence = sequence
            operation = request['operation']
            action = request.get('action')
            diagnostic = operation
            if action in _FLASH_DIAGNOSTIC_ACTIONS.get(operation, ()):
                diagnostic = f'{operation}/{action}'
            self._pending[sequence] = (pending, self._is_serial_authorization(operation, request), diagnostic)
            # An ordinary call or a bounded window of serial authorizations can
            # be outstanding, alongside the separately bounded audit records.
            self._requests.put(frame)
            self._wire.notify()
        try:
            reply = pending.get(timeout=max(0, deadline - time.monotonic()))
        except queue.Empty:
            with self._wire:
                # The reader may have delivered between get() and acquiring the lock.
                if sequence not in self._pending:
                    reply = pending.get_nowait()
                else:
                    seconds = STARTUP_TIMEOUT if attaching else TIMEOUT
                    self._record_timeout(operation, action, seconds)
                    if not safe:
                        self._abort(f'reply-timeout ({operation})')
                    del self._pending[sequence]
                    self._slow_sequence = sequence
                    raise RegistryUnavailable(_SLOW) from None
        if reply is None:
            raise _unavailable()
        return reply

    def _reply_status(self, reply):
        if (type(reply.get('version')) is not int or reply['version'] != VERSION
                or type(reply.get('status')) is not int):
            self._abort('invalid-reply-envelope')
        if reason := self._attachment_loss():
            self._abort(reason)
        return reply['status']

    def _call_parallel_audit(self, operation, fields):
        if not self._audit_slots.acquire(timeout=ADMISSION_TIMEOUT):
            raise _unavailable()
        try:
            if reason := self._attachment_loss():
                self._abort(reason)
            reply = self._dispatch(dict(fields, version=VERSION, operation=operation),
                                   time.monotonic() + TIMEOUT)
            status = self._reply_status(reply)
            if status in (400, 409, 429, 503):
                raise _unavailable()
            if status != 200:
                self._abort()
            return reply.get('terminal_audit')
        finally:
            self._audit_slots.release()

    @staticmethod
    def _is_serial_authorization(operation, params):
        return operation == 'board-lease' and params.get('action') == 'serial-write-access'

    def _valid_serial_authorization_reply(self, reply):
        return (type(reply.get('version')) is int and reply['version'] == VERSION
                and type(reply.get('status')) is int
                and (reply['status'] != 200 or self._lease_reply(reply, 'serial-write-access')))

    def _admission_timeout(self):
        # Exhaust this listing only. No request reached the worker, and the
        # next listing may enter normally without a global cooldown.
        if hasattr(self._inventory, 'start'):
            self._inventory.start = None
        return _unavailable()

    @contextmanager
    def _admit_call(self, serial_authorization):
        deadline = time.monotonic() + ADMISSION_TIMEOUT
        if not self._lock.acquire(timeout=ADMISSION_TIMEOUT):
            raise self._admission_timeout()
        try:
            # Go still checks each write in request order. Keep ordinary calls
            # and their Python callbacks exclusive across this window.
            limit = MAX_PARALLEL_SERIAL_AUTHORIZATIONS if serial_authorization else 1
            with self._serial_authorizations:
                if not self._serial_authorizations.wait_for(
                        lambda: self._serial_authorization_count < limit,
                        max(0, deadline - time.monotonic())):
                    raise self._admission_timeout()
                if serial_authorization:
                    self._serial_authorization_count += 1
            if not serial_authorization:
                yield
                return
        finally:
            self._lock.release()
        try:
            yield
        finally:
            with self._serial_authorizations:
                self._serial_authorization_count -= 1
                self._serial_authorizations.notify_all()

    @contextmanager
    def inventory_reads(self):
        # Even a slow device listing that outlasts the cooldown gets at most
        # one timeout. Another request can independently confirm recovery.
        self._inventory.start = self._timeouts
        try:
            yield
        finally:
            del self._inventory.start

    def _check_slow(self, safe, background):
        if background and (self._slow_sequence is not None or self._worker_slow):
            raise RegistryUnavailable(_SLOW)
        if safe and (self._slow_sequence is not None or self._worker_slow and time.monotonic() < self._retry_at
                     or getattr(self._inventory, 'start', self._timeouts) != self._timeouts):
            raise RegistryUnavailable(_SLOW)

    def _call(self, operation, params, *, mutates=False, consume=None, before_dispatch=None):
        safe = _abandonable(operation, params.get('action'))
        background = _background_write(operation, params)
        self._check_slow(safe, background)
        serial_authorization = self._is_serial_authorization(operation, params)
        with self._admit_call(serial_authorization):
            self._check_slow(safe, background)
            if self._closed or self._proc is None:
                raise _unavailable()
            if reason := self._attachment_loss():
                self._abort(reason)
            if before_dispatch is not None:
                before_dispatch()
            try:
                reply = self._dispatch(dict(params, version=VERSION, operation=operation), time.monotonic() + TIMEOUT)
                status = self._reply_status(reply)
                if safe and status == 503 and str(reply.get('detail', '')).endswith('timed out'):
                    with self._wire:
                        # Go completed the request. Admit a serialized retry
                        # after a short cooldown instead of once per row.
                        self._retry_at = time.monotonic() + 2
                        self._record_timeout(operation, params.get('action'), 8)
                        self._worker_slow = True
                    if operation not in ('flash-observation', 'image-prepare'):
                        raise RegistryUnavailable(_SLOW)
                elif self._worker_slow and status == 200:
                    with self._wire:
                        self._worker_slow = False
                        _journal('注册库响应已恢复')
                if 'worker_capacity' in params and (
                        status == 429 or (status, reply.get('detail')) == (503, 'collector is stopping')):
                    raise TaskError('too many active tasks' if status == 429 else 'collector is stopping', status)
                if operation == 'artifact' and reply.get('detail') in _ARTIFACT_ERRORS.get(status, ()):
                    raise TaskError(reply['detail'], status)
                if operation == 'transfer-state' and status == 409 and reply.get('detail') == '下载产物缺失或与传输回执不匹配':
                    raise TaskError(reply['detail'], status)
                if operation == 'flash-observation' and reply.get('detail') in _FLASH_OBSERVATION_ERRORS.get(status, ()):
                    raise TaskError(reply['detail'], status)
                if (operation == 'image-prepare' and params.get('action') == 'cache' and status == 503
                        and reply.get('detail') == 'flash cache reference read timed out'):
                    raise TaskError(reply['detail'], status)
                if operation == 'flash-probe' and reply.get('detail') in _FLASH_PROBE_ERRORS.get(status, ()):
                    raise _task_error(reply, status)
                if operation == 'board-switch':
                    detail = reply.get('detail')
                    if status in (400, 409, 423) and isinstance(detail, str) and detail:
                        raise TaskError(detail, status)
                    if status == 503 and detail == 'board replacement registry transaction rolled back':
                        raise TaskError('换板记录未保存，请刷新后重试', 503)
                if operation == 'check-control-wiring' and status in (400, 409, 423):
                    detail = reply.get('detail')
                    if isinstance(detail, str) and detail:
                        raise TaskError(detail, status)
                if (operation == 'board-directory' and params['action'] == 'probe-settings'
                        and status == 503 and reply.get('detail') == '设备探测设置读取失败'):
                    raise RegistryUnavailable(reply['detail'])
                if (operation == 'device-preferences' or
                        operation == 'board-directory' and params['action'] == 'probe-settings'):
                    detail = reply.get('detail')
                    if status in (400, 409, 413, 423, 503) and isinstance(detail, str) and detail:
                        raise TaskError(detail, status)
                if operation == 'flash-prepare' and reply.get('detail') in _FLASH_PREPARE_ERRORS.get(status, ()):
                    raise _task_error(reply, status)
                if operation == 'flash-prepare' and status == 409 and reply.get('detail') in (
                        'flash partition selection is no longer available', 'flash selection already submitted with different input',
                        'flash target layout changed; refresh selection'):
                    raise TaskError(reply['detail'], status)
                if operation == 'terminal-journal' and reply.get('detail') in {
                    400: ('invalid terminal journal request',),
                    404: ('terminal session not found',),
                    409: ('terminal session identity changed',),
                }.get(status, ()):
                    raise TaskError(reply['detail'], status)
                if operation == 'board-case-library' and status in (400, 409, 413):
                    detail = reply.get('detail')
                    if detail in ('无法识别用例字段', '请选择要编辑的 Shell 用例', '用例已更新，请重新打开后编辑',
                                  '用例已更新，重新选择后再运行', '用例库过大',
                                  '用例已更新或移除，请刷新用例库'):
                        raise TaskError(detail, status)
                if ((operation == 'accept-board' and params.get('case_run') is not None)
                        or (operation == 'board-state' and params.get('shell_case'))) and status in (400, 409, 413):
                    detail = reply.get('detail')
                    if detail in ('用例已更新，重新选择后再运行', '已保存的用例内容无效', 'invalid shell case result',
                                  'invalid shell case transition', 'board task result too large'):
                        raise TaskError(detail, status)
                if (operation in ('image-download', 'image-prepare', 'flash-preview', 'flash-eeprom', 'control-download', 'team-run',
                                  'identify-batch')
                        or operation == 'flash-prepare'
                        and params['action'].startswith(('ram-', 'priority-', 'execute-workspace-', 'calibrate-'))):
                    detail = reply.get('detail')
                    if status == 429 or (status == 503 and detail == 'collector is stopping'):
                        raise TaskError(detail, status)
                    if status in (400, 403, 404, 409, 413, 423) and isinstance(detail, str) and detail:
                        raise _task_error(reply, status)
                if status == 423 and operation in ('accept-board', 'board-state', 'board-lease', 'board-identity',
                                                    'accept-desktop', 'desktop-state', 'accept-transfer', 'transfer-state'):
                    detail = reply.get('detail')
                    error = TaskError(detail if isinstance(detail, str) and detail in _BOARD_DENIALS
                                      else 'board execution lease or resource unavailable', 423)
                    blocking = reply.get('blocking_task_id')
                    if (operation in ('accept-board', 'board-identity', 'board-lease')
                            and isinstance(blocking, str) and TASK_ID.fullmatch(blocking)):
                        error.blocking_task_id = blocking
                    if operation == 'board-identity':
                        error.code = 'board-identity-blocked'
                        if detail == 'execution lease requires recovery':
                            error.lease_block = 'lease-recovery'
                        elif detail == 'board execution is owned by another client':
                            error.lease_block = 'input-owned'
                    raise error
                if (operation == 'board-identity' and status == 500
                        and reply.get('detail') == PORT_HISTORY_UPDATE_FAILED):
                    raise TaskError(PORT_HISTORY_UPDATE_FAILED, 500)
                if status in _ERRORS:
                    detail = reply.get('detail')
                    known_input = status == 400 and isinstance(detail, str) and detail in _INPUT_ERRORS
                    known_conflict = status == 409 and (_reported_conflict(detail) or detail in (
                        'task cancelled', 'task request ID was already used with different input',
                        'flash request ID was already used with different input', 'board connection identity changed',
                        'task changed before dispatch', 'serial command input evidence changed',
                        'remote command input evidence changed',
                        'operation changed or its worker has not stopped', 'USB identity reader still requires recovery',
                        'task has no operation cleanup recovery', 'operation recovery resources changed',
                        'task recovery resources changed', 'fleet allocation deadline passed'))
                    known_identity = (operation == 'board-identity' and status in (400, 409)
                                      and isinstance(detail, str) and detail in _BOARD_IDENTITY_ERRORS)
                    missing_alias_board = (operation == 'board-identity' and params.get('action') == 'set-log-alias'
                                           and status == 404 and detail == '找不到该板卡')
                    if not (known_input or known_conflict or known_identity or missing_alias_board):
                        detail = _ERRORS[status]
                    raise TaskError(detail, status)
                if status == 429 and operation in ('accept-desktop', 'accept-board', 'accept-transfer'):
                    raise TaskError('too many active tasks', 429)
                if status == 503 and operation in ('accept-desktop', 'accept-board', 'accept-transfer') and reply.get('detail') in (
                        'collector is stopping', 'task service is stopping'):
                    raise TaskError('collector is stopping', 503)
                if status != 200:
                    if mutates:
                        self._abort(f'operation-rejected ({operation}, HTTP {status})')
                    raise _unavailable()
                if operation in ('accept-desktop', 'accept-board', 'accept-transfer'):
                    task_id = reply.get('task_id')
                    if (not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id)
                            or type(reply.get('replayed')) is not bool):
                        self._abort()
                elif (operation in ('claim', 'cancel', 'desktop-state', 'board-state', 'fence-board-actor',
                                    'recover-operation', 'transfer-state')
                      and type(reply.get('changed')) is not bool):
                    self._abort()
                elif operation == 'actor-stopped' and type(reply.get('stopped')) is not bool:
                    self._abort()
                elif operation == 'desktop-identity-conflict' and type(reply.get('identity_conflict')) is not bool:
                    self._abort()
                elif operation in ('desktop-activity', 'transfer-activity') and reply.get('changed') is not True:
                    self._abort()
                elif operation in ('match-board-request', 'match-transfer-request'):
                    task_id = reply.get('task_id')
                    if task_id is not None and (not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id)):
                        self._abort()
                elif operation == 'board-lease' and not self._lease_reply(reply, params['action']):
                    self._abort()
                elif operation == 'flash-observation' and mutates and not self._flash_snapshot_ack(reply, params):
                    self._abort()
                elif operation == 'flash-probe' and mutates:
                    probe = reply.get('flash_probe')
                    if params.get('action') == 'accept' and 'fastboot_sequence' in params:
                        if (not isinstance(probe, dict) or probe.keys() != {'task_id', 'replayed'}
                                or not isinstance(probe['task_id'], str) or not TASK_ID.fullmatch(probe['task_id'])
                                or type(probe['replayed']) is not bool
                                or not probe['replayed'] and probe['task_id'] != params['task_id']):
                            self._abort()
                    elif not isinstance(probe, dict) or probe.keys() != {'changed'} or probe['changed'] is not True:
                        self._abort()
                elif operation == 'flash-prepare' and not self._flash_prepare_ack(reply, params['action']):
                    self._abort()
                elif operation == 'flash-preview' and not self._flash_preview_ack(reply, params['action']):
                    self._abort()
                elif operation == 'flash-eeprom' and not self._flash_eeprom_ack(reply, params):
                    self._abort()
                elif operation == 'control-download' and not self._control_download_ack(reply, params['action']):
                    self._abort()
                elif operation == 'identify-batch' and not self._identify_batch_ack(reply, params['action']):
                    self._abort()
                return reply if consume is None else consume(reply)
            except TaskError as error:
                if isinstance(error, RegistryUnavailable) and mutates:
                    raise RegistryOutcomeUnknown(params.get('task_id'), operation, params.get('request_id')) from None
                raise

    def image_download(self, action, **fields):
        self._require_board_runtime()
        mutates = action in ('accept', 'bind', 'transition')
        result = self._call('image-download', dict(fields, action=action), mutates=mutates).get('image_download')
        if not isinstance(result, dict):
            result = {}
        task_id = result.get('task_id')
        valid_id = isinstance(task_id, str) and TASK_ID.fullmatch(task_id) is not None
        if action == 'accept' and valid_id:
            return result
        if action == 'request' and (not result or valid_id):
            return result
        if action == 'bind' and (valid_id or result == {'changed': False}):
            return result
        if action == 'transition' and type(result.get('changed')) is bool:
            return result
        if action == 'matches' and isinstance(result.get('matches'), list):
            return result
        if action == 'library' and isinstance(result.get('tasks'), list):
            return result
        if mutates:
            raise RegistryOutcomeUnknown(fields.get('task_id'), 'image-download', fields.get('request_id'))
        raise RegistryUnavailable()

    def query(self, **params):
        if params.get('task_id') == '' and params.get('request_id') is None:
            params['task_id'] = None
        one = params.get('request_id') is not None or bool(params.get('task_id'))
        reply = self._call('query', params)
        field = 'task' if one else 'tasks'
        tasks = [reply.get(field)] if one else reply.get(field)
        if not isinstance(tasks, list) or not all(isinstance(task, dict) for task in tasks):
            raise _unavailable()
        for task in tasks:
            if 'flash' in task:
                flash = task['flash']
                if not isinstance(flash, dict):
                    raise _unavailable()
                if task.get('request_id') is not None:
                    flash['request_id'] = task['request_id']
                task['flash'] = public_plan(flash)
        result = {field: tasks[0] if one else tasks}
        if params.get('flash_events_after') is not None:
            events = reply.get('flash_events')
            if not self._flash_events_ack(events):
                raise _unavailable()
            result['flash_events'] = events
        return result

    def transition(self, operation, task_id, actor, *, tracks_outcome=False):
        if (operation not in ('claim', 'cancel') or not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id)
                or not isinstance(actor, str) or type(tracks_outcome) is not bool):
            raise TaskError(_ERRORS[400], 400)
        result = self._call(operation, {'task_id': task_id, 'actor': actor, 'tracks_outcome': tracks_outcome}, mutates=True)
        return result['changed']

    def accept_desktop(self, **request):
        if not self.supports_desktop or not self._runtime_taken:
            raise _unavailable()
        reply = self._call('accept-desktop', request, mutates=True)
        return reply['task_id'], reply['replayed']

    def desktop_state(self, task_id, event, **document):
        if not self.supports_desktop or not self._runtime_taken:
            raise _unavailable()
        return self._call('desktop-state', dict(document, task_id=task_id, event=event), mutates=True)['changed']

    def actor_stopped(self, actor):
        if not self._runtime_taken:
            raise _unavailable()
        return self._call('actor-stopped', {'actor': actor})['stopped']

    def recover_operation(self, **request):
        if not self._runtime_taken:
            raise _unavailable()
        self._call('recover-operation', request, mutates=True)

    def desktop_identity_conflict(self, serial):
        if not self.supports_desktop or not self._runtime_taken:
            raise _unavailable()
        return self._call('desktop-identity-conflict', {'serial': serial})['identity_conflict']

    def record_desktop_activity(self, serial, actor, action, detail):
        if not self.supports_desktop or not self._runtime_taken:
            raise _unavailable()
        self._call('desktop-activity', dict(serial=serial, actor=actor, action=action, detail=detail), mutates=True)

    def _require_board_runtime(self):
        if not self.supports_board or not self._runtime_taken:
            raise _unavailable()

    def board_directory(self, action, **params):
        self._require_board_runtime()
        reply = self._call('board-directory', dict(params, action=action)).get('directory')
        if not isinstance(reply, dict):
            raise _unavailable()
        return reply

    def wiring_diagnosis(self, action, **params):
        """Classify wiring evidence; read-only, never changes the registry."""
        self._require_board_runtime()
        reply = self._call('wiring-diagnosis', dict(params, action=action)).get('diagnosis')
        if not isinstance(reply, dict):
            raise _unavailable()
        return reply

    def port_history(self, port='', serial='', limit=200):
        """Read interface intervals; the Go owner validates the same rules."""
        self._require_board_runtime()
        if bool(port) == bool(serial):
            raise TaskError('接口历史查询需要指定接口或序列号之一', 400)
        if type(limit) is not int or not 1 <= limit <= 500:
            raise TaskError('接口历史查询条数无效', 400)
        reply = self._call('port-history', {'port': port, 'serial': serial, 'limit': limit}).get('port_history')
        if not isinstance(reply, dict) or not isinstance(reply.get('intervals'), list) or len(reply['intervals']) > 500:
            raise _unavailable()
        intervals = []
        for row in reply['intervals']:
            if (not isinstance(row, dict)
                    or not isinstance(row.get('port'), str) or not isinstance(row.get('alias'), str)
                    or not isinstance(row.get('serial'), str) or not isinstance(row.get('connection_id'), str)
                    or not isinstance(row.get('source'), str)
                    or type(row.get('from')) not in (int, float)
                    or row.get('to') is not None and type(row.get('to')) not in (int, float)):
                raise _unavailable()
            intervals.append(row)
        return intervals

    def switch_attachment(self, fields, prepare, installed):
        self._require_board_runtime()

        def commit(reply):
            if reply.get('board_switch') != {'checked': True}:
                raise _unavailable()
            # Hold one admission window while committing the existing hardware
            # settings file and its subsequent private registry change.
            restore = prepare()
            try:
                saved = self._call('board-switch', dict(fields, action='apply'), mutates=True).get('board_switch')
            except RegistryOutcomeUnknown:
                # A committed replacement must never regain its old control slot.
                raise
            except TaskError:
                if restore is not None:
                    try:
                        restore()
                    except (OSError, ValueError) as error:
                        raise TaskError('换板未完成且控制槽位配置未能恢复，请重新核对工位接线', 503) from error
                raise
            if (not isinstance(saved, dict) or saved.get('pending_connection_id') != fields['pending_connection_id']
                    or type(saved.get('switched_at')) not in (float, int)):
                raise RegistryOutcomeUnknown(None, 'board-switch')
            installed(saved)

        return self._call('board-switch', dict(fields, action='check'), consume=commit)

    def commit_control_wiring(self, targets, slots, commit, *, ignore_task_id=''):
        self._require_board_runtime()

        def consume(reply):
            if reply.get('wiring_checked') is not True:
                raise _unavailable()
            return commit()

        # The inherited owner has no other client. Consume the approval
        # before releasing its request lock, so later task/lease admissions
        # see the activated hardware configuration. A running batch passes
        # its own task ID so its own slot and board holds do not block it.
        request = {'targets': targets, 'slots': slots}
        if ignore_task_id:
            request['ignore_task_id'] = ignore_task_id
        return self._call('check-control-wiring', request, consume=consume)

    def board_case_library(self, action, **params):
        self._require_board_runtime()
        mutation = action in ('save', 'delete')

        def consume(reply):
            result = reply.get('board_case_library')
            if action == 'delete':
                deleted = result.get('deleted') if isinstance(result, dict) else None
                if (isinstance(deleted, dict) and type(deleted.get('revision')) is int
                        and deleted == {'id': params['id'], 'revision': params['revision']}):
                    return deleted
                self._abort()
                raise RegistryOutcomeUnknown(None, 'board-case-library')
            if isinstance(result, dict):
                if action == 'list' and isinstance(result.get('cases'), list):
                    return result['cases']
                item = result.get('case')
                if action != 'list' and isinstance(item, dict):
                    case_id, revision = item.get('id'), item.get('revision')
                    selected = params.get('id')
                    if (isinstance(case_id, str) and re.fullmatch(r'shell-[0-9a-f]{24}', case_id)
                            and (selected is None or case_id == selected) and type(revision) is int
                            and revision == (params.get('revision') or 0) + mutation
                            and isinstance(item.get('commands'), list)
                            and (not mutation or all(item.get(field) == params[field]
                                                    for field in ('name', 'script', 'timeout', 'commands')))):
                        return item
            if mutation:
                self._abort()
            raise _unavailable()

        return self._call('board-case-library', dict(params, action=action), mutates=mutation, consume=consume)

    def team_run(self, action, **params):
        self._require_board_runtime()
        def consume(reply):
            result = reply.get('team_run')
            if isinstance(result, dict) and 'task_id' in result:
                task_id = result['task_id']
                if task_id is None and action in ('match', 'claim'):
                    return result
                if isinstance(task_id, str) and TASK_ID.fullmatch(task_id):
                    if (task_id == params.get('task_id') or action == 'match'
                            or action == 'accept' and result.get('replayed') is True):
                        return result
            if action != 'match':
                self._abort()
                raise RegistryOutcomeUnknown(params.get('task_id'), 'team-run')
            raise _unavailable()

        return self._call('team-run', dict(params, action=action), mutates=action != 'match', consume=consume)

    def device_preferences(self, action, **fields):
        self._require_board_runtime()
        reply = self._call('device-preferences', dict(fields, action=action),
                           mutates=action == 'apply').get('device_preferences')
        if action == 'apply':
            if reply != {'saved': True}:
                raise RegistryOutcomeUnknown(None, 'device-preferences')
        elif action == 'check':
            if reply != {'checked': True}:
                raise _unavailable()
        else:
            snapshot = reply.get('snapshot') if isinstance(reply, dict) else None
            if (not isinstance(snapshot, dict) or not isinstance(snapshot.get('configuration'), dict)
                    or not isinstance(snapshot.get('conflicts'), list) or not isinstance(snapshot.get('guard'), str)):
                raise _unavailable()
        return reply

    def station_activity(self):
        self._require_board_runtime()
        result = self._call('station-activity', {}).get('activity')
        fields = {'active_tasks', 'resource_holds', 'board_input_leases'}
        if (not isinstance(result, dict) or not fields <= result.keys() <= fields | {'blocking_task_id'}
                or any(type(result[key]) is not bool for key in fields)):
            raise _unavailable()
        if 'blocking_task_id' in result and (not result['resource_holds']
                or not isinstance(result['blocking_task_id'], str)
                or not TASK_ID.fullmatch(result['blocking_task_id'])):
            raise _unavailable()
        return result

    def board_identity(self, action, *, before_dispatch=None, **params):
        self._require_board_runtime()
        reply = self._call('board-identity', dict(params, action=action), mutates=True,
                           before_dispatch=before_dispatch).get('identity')
        if not isinstance(reply, dict):
            raise RegistryOutcomeUnknown(None, 'board-identity')
        return reply

    def board_usage(self, action, **params):
        self._require_board_runtime()
        mutates = action in ('record', 'prune')
        reply = self._call('board-usage', dict(params, action=action), mutates=mutates).get('board_usage')
        if not mutates and isinstance(reply, dict) and isinstance(reply.get('samples'), list):
            return reply['samples']
        if mutates and isinstance(reply, dict) and reply.get('changed') is True:
            return None
        if mutates:
            raise RegistryOutcomeUnknown(None, 'board-usage')
        raise _unavailable()

    def transfer_artifact(self, action, **params):
        self._require_board_runtime()
        mutates = action in ('reserve', 'change')
        reply = self._call('artifact', dict(params, action=action), mutates=mutates).get('artifact_journal')
        if not isinstance(reply, dict):
            if mutates:
                raise RegistryOutcomeUnknown(None, 'artifact')
            raise _unavailable()
        return reply

    def _require_transfer_runtime(self):
        if not self.supports_transfer or not self._runtime_taken:
            raise _unavailable()

    def accept_transfer(self, **request):
        self._require_transfer_runtime()
        reply = self._call('accept-transfer', request, mutates=True)
        return reply['task_id'], reply['replayed']

    def match_transfer_request(self, actor, request_id, input_digest):
        self._require_transfer_runtime()
        return self._call('match-transfer-request', dict(actor=actor, request_id=request_id,
                                                         input_digest=input_digest)).get('task_id')

    def transfer_state(self, task_id, event, **document):
        self._require_transfer_runtime()
        return self._call('transfer-state', dict(document, task_id=task_id, event=event), mutates=True)['changed']

    def record_transfer_activity(self, serial, actor, action, detail):
        self._require_transfer_runtime()
        self._call('transfer-activity', dict(serial=serial, actor=actor, action=action, detail=detail), mutates=True)

    def board_ssh_login(self, serial):
        self._require_board_runtime()
        login = self._call('board-ssh-login', {'serial': serial}).get('board_ssh_login')
        if login is not None and (not isinstance(login, dict) or set(login) != {'ssh_user', 'ssh_password', 'revision'}
                                  or not all(isinstance(login[field], str) for field in ('ssh_user', 'ssh_password'))
                                  or type(login['revision']) is not int):
            raise _unavailable()
        return login

    def terminal_journal(self, action, *, mutates=False, **fields):
        self._require_board_runtime()
        return self._call('terminal-journal', dict(fields, action=action), mutates=mutates).get('terminal')

    def terminal_audit(self, action, **fields):
        self._require_board_runtime()
        fields = dict(fields, action=action)
        if self._parallel_audit and action == 'record' and fields.get('sid') == 'serial' and fields.get('audit_key'):
            try:
                reply = self._call_parallel_audit('terminal-audit-record', fields)
            except RegistryUnavailable:
                raise RegistryOutcomeUnknown(None, 'terminal-audit') from None
        elif self._parallel_audit_prepare and action == 'prepare':
            reply = self._call_parallel_audit('terminal-audit-prepare', fields)
        else:
            reply = self._call('terminal-audit', fields,
                               mutates=action in ('prepare', 'record')).get('terminal_audit')
        if not isinstance(reply, dict):
            if action == 'record':
                raise RegistryOutcomeUnknown(None, 'terminal-audit')
            raise _unavailable()
        return reply

    def flash_observation(self, action, **params):
        self._require_board_runtime()
        mutates = action == 'snapshot'
        reply = self._call('flash-observation', dict(params, action=action), mutates=mutates).get('flash_observation')
        if mutates:
            return reply['seen']
        if isinstance(reply, dict):
            if action == 'download-ports' and reply.keys() == {'download_ports'}:
                from .flash_discovery import _valid_usb_port
                ports = reply['download_ports']
                if isinstance(ports, list) and len(ports) <= 2 and all(map(_valid_usb_port, ports)):
                    return ports
            if action == 'get' and reply.keys() == {'target'} and self._flash_row(reply['target']):
                return reply['target']
            if (action in ('recoverable', 'presence') and reply.keys() == {'targets'}
                    and isinstance(reply['targets'], list) and all(map(self._flash_row, reply['targets']))):
                return reply['targets']
        raise _unavailable()

    def flash_probe(self, action, **params):
        self._require_board_runtime()
        mutates = action not in ('holds', 'sequence-match')
        reply = self._call('flash-probe', dict(params, action=action), mutates=mutates).get('flash_probe')
        if action == 'accept' and 'fastboot_sequence' in params:
            return reply
        if action == 'sequence-match':
            if isinstance(reply, dict) and not reply:
                return None
            task_id = reply.get('task_id') if isinstance(reply, dict) else None
            if isinstance(task_id, str) and TASK_ID.fullmatch(task_id):
                return task_id
            raise _unavailable()
        if action != 'holds':
            return
        holds = reply.get('holds') if isinstance(reply, dict) else None
        if not isinstance(holds, list) or any(
                not isinstance(row, dict) or row.keys() != {'resource', 'task_id', 'state', 'updated'}
                or row['resource'] != 'flash-target:' + params['target_id']
                or not isinstance(row['task_id'], str) or not TASK_ID.fullmatch(row['task_id'])
                or row['state'] not in ('active', 'recovery') or type(row['updated']) not in (int, float)
                for row in holds):
            raise _unavailable()
        return holds

    def flash_probe_checkpoint(self):
        if not self.available():
            raise _unavailable()

    def flash_prepare(self, action, **params):
        self._require_board_runtime()
        return self._call('flash-prepare', dict(params, action=action),
                          mutates=action not in ('match', 'events', 'execute-match', 'execute-plan', 'execute-claims',
                                                 'execute-selection-check', 'execute-selection-load', 'execute-workspace-checkpoint',
                                                 'ram-match', 'ram-check', 'stream-match', 'stream-check',
                                                 'priority-match', 'calibrate-match', 'calibrate-check'))['flash_prepare']

    def flash_preview(self, action, **params):
        self._require_board_runtime()
        return self._call('flash-preview', dict(params, action=action),
                          mutates=action in ('accept', 'issue', 'event', 'details', 'handoff',
                                             'loader-observation', 'finish', 'recover'))['flash_preview']

    def flash_eeprom(self, action, **params):
        self._require_board_runtime()
        return self._call('flash-eeprom', dict(params, action=action),
                          mutates=action not in ('match', 'check', 'checkpoint'))['flash_eeprom']

    def control_download(self, action, **params):
        self._require_board_runtime()
        return self._call('control-download', dict(params, action=action), mutates=True)['control_download']

    def identify_batch(self, action, **params):
        """One step of a batch identification; the Go owner keeps its state.

        Only ``match`` reads. Every other action changes the batch task, so a
        lost answer is an unknown outcome, never a silent retry.
        """
        self._require_board_runtime()
        return self._call('identify-batch', dict(params, action=action),
                          mutates=action != 'match')['identify_batch']

    @staticmethod
    def _identify_batch_ack(reply, action):
        result = reply.get('identify_batch')
        if not isinstance(result, dict):
            return False
        task_id = result.get('task_id')
        if action == 'match':
            return set(result) <= {'task_id'} and (task_id is None or isinstance(task_id, str)
                                                   and TASK_ID.fullmatch(task_id) is not None)
        if action == 'accept':
            return (set(result) == {'task_id', 'replayed'} and isinstance(task_id, str)
                    and TASK_ID.fullmatch(task_id) is not None and type(result['replayed']) is bool)
        if action == 'prepare-slot':
            receipt = result.get('receipt')
            return (type(result.get('proceed')) is bool and set(result) <= {'proceed', 'receipt'}
                    and (receipt is None or isinstance(receipt, dict)) and (result['proceed'] or receipt is not None))
        if action == 'slot-diagnosis':
            return set(result) == {'changed'} and result['changed'] is True
        if action in ('finish-slot', 'bind-slot', 'slot-binding'):
            return set(result) == {'receipt'} and isinstance(result['receipt'], dict)
        if action == 'commit':
            conflicts = result.get('identity_conflicts', [])
            return (set(result) <= {'identity_conflicts'} and isinstance(conflicts, list)
                    and all(isinstance(serial, str) for serial in conflicts))
        return set(result) == {'changed'} and result['changed'] is True

    @staticmethod
    def _control_download_ack(reply, action):
        result = reply.get('control_download')
        if not isinstance(result, dict):
            return False
        if action == 'candidate':
            target = result.get('target')
            return ('target' in result and (target is None or NativeRegistryOwner._flash_row(target))
                    and type(result.get('require_uart')) is bool)
        if action == 'publish':
            target = result.get('flash_target')
            return (isinstance(target, dict) and set(target) == {'serial', 'target_id', 'target_generation'}
                    and isinstance(target['serial'], str) and bool(target['serial'])
                    and all(isinstance(target[key], str) and TASK_ID.fullmatch(target[key])
                            for key in ('target_id', 'target_generation')))
        return result.get('changed') is True

    @staticmethod
    def _flash_eeprom_ack(reply, params):
        action = params['action']
        result = reply.get('flash_eeprom')
        if not isinstance(result, dict) or 'task_id' not in result:
            return False
        task_id = result['task_id']
        valid_id = isinstance(task_id, str) and bool(TASK_ID.fullmatch(task_id))
        if action in ('match', 'accept'):
            return (set(result) == {'task_id', 'replayed'} and type(result['replayed']) is bool
                    and (valid_id or (action == 'match' and task_id is None and not result['replayed'])))
        if task_id is not None or result.get('changed') is not True:
            return False
        if action == 'issue' and params.get('eeprom_operation') == 'eeprom-save':
            generation, digest = result.get('generation'), result.get('expected_digest')
            return (set(result) == {'task_id', 'changed', 'generation', 'expected_digest', 'field', 'value'}
                    and isinstance(generation, str) and bool(TASK_ID.fullmatch(generation))
                    and isinstance(digest, str) and bool(re.fullmatch(r'[0-9a-f]{64}', digest))
                    and result['field'] in ('serial', 'mac') and isinstance(result['value'], str))
        if action == 'handoff':
            generation = result.get('generation')
            return (set(result) == {'task_id', 'changed', 'generation'}
                    and isinstance(generation, str) and bool(TASK_ID.fullmatch(generation)))
        if action == 'recover':
            return set(result) <= {'task_id', 'changed', 'workspace'} and isinstance(result.get('workspace', ''), str)
        return set(result) == {'task_id', 'changed'}

    @staticmethod
    def _flash_preview_ack(reply, action):
        preview = reply.get('flash_preview')
        if not isinstance(preview, dict):
            return False
        task_id = preview.get('task_id')
        valid_id = isinstance(task_id, str) and bool(TASK_ID.fullmatch(task_id))
        if action == 'match':
            return preview.keys() == {'task_id'} and (task_id is None or valid_id)
        if action == 'accept':
            return preview.keys() == {'task_id', 'replayed'} and valid_id and type(preview['replayed']) is bool
        if action == 'claims':
            claims = preview.get('claims')
            return (task_id is None and isinstance(claims, list)
                    and all(isinstance(value, str) and TASK_ID.fullmatch(value) for value in claims))
        if action == 'handoff':
            generation = preview.get('generation')
            return (preview.keys() == {'task_id', 'changed', 'generation'} and task_id is None
                    and preview['changed'] is True and isinstance(generation, str) and bool(TASK_ID.fullmatch(generation)))
        return task_id is None and preview.get('changed') is True

    @staticmethod
    def _flash_events_ack(page):
        return (isinstance(page, dict) and set(page) == {'events', 'next_cursor', 'has_more', 'gap'}
                and isinstance(page['events'], list) and len(page['events']) <= 100
                and all(isinstance(event, dict) for event in page['events'])
                and type(page['next_cursor']) is int and type(page['has_more']) is bool
                and type(page['gap']) is bool)

    @staticmethod
    def _flash_prepare_ack(reply, action):
        prepared = reply.get('flash_prepare')
        if not isinstance(prepared, dict):
            return False
        task_id = prepared.get('task_id')
        valid_id = isinstance(task_id, str) and bool(TASK_ID.fullmatch(task_id))
        if action in ('match', 'execute-match', 'ram-match', 'stream-match', 'priority-match', 'calibrate-match'):
            return prepared.keys() == {'task_id'} and (task_id is None or valid_id)
        if action in ('accept', 'execute-accept', 'execute-accept-workspace', 'ram-accept', 'stream-accept',
                      'priority-accept', 'calibrate-accept'):
            return prepared.keys() == {'task_id', 'replayed'} and valid_id and type(prepared['replayed']) is bool
        if action == 'execute-plan':
            plan = prepared.get('plan')
            return (prepared.keys() == {'task_id', 'plan'} and task_id is None and isinstance(plan, dict)
                    and isinstance(plan.get('plan_id'), str) and bool(TASK_ID.fullmatch(plan['plan_id']))
                    and isinstance(plan.get('digest'), str) and bool(re.fullmatch(r'[0-9a-f]{64}', plan['digest'])))
        if action == 'execute-claims':
            claims = prepared.get('claims')
            return (prepared.keys() == {'task_id', 'claims'} and task_id is None and isinstance(claims, list)
                    and all(isinstance(value, str) and TASK_ID.fullmatch(value) for value in claims))
        if task_id is not None:
            return False
        if action == 'events':
            return NativeRegistryOwner._flash_events_ack(prepared.get('events'))
        if prepared.get('changed') is not True:
            return False
        if action == 'priority-issue':
            generation = prepared.get('generation')
            return (set(prepared) == {'task_id', 'changed', 'generation', 'expected', 'value'}
                    and isinstance(generation, str) and bool(TASK_ID.fullmatch(generation))
                    and prepared['expected'] in ('-', 'SSD', 'UFS', 'MMC', 'USB')
                    and prepared['value'] in ('SSD', 'UFS', 'MMC', 'USB'))
        if action == 'execute-begin-selection':
            return type(prepared.get('deadline')) in (int, float) and prepared['deadline'] > 0
        if action == 'execute-selection-load':
            plan = prepared.get('plan')
            return (isinstance(plan, dict) and isinstance(plan.get('plan_id'), str)
                    and TASK_ID.fullmatch(plan['plan_id']) is not None
                    and isinstance(plan.get('digest'), str) and re.fullmatch(r'[0-9a-f]{64}', plan['digest']) is not None)
        if action in ('handoff', 'ram-handoff', 'execute-workspace-handoff', 'calibrate-handoff'):
            generation = prepared.get('generation')
            return isinstance(generation, str) and bool(TASK_ID.fullmatch(generation))
        if action in ('recover', 'ram-recover', 'calibrate-recover'):
            return isinstance(prepared.get('workspace', ''), str)
        return True

    @staticmethod
    def _flash_snapshot_ack(reply, params):
        observation = reply.get('flash_observation')
        if not isinstance(observation, dict) or observation.keys() != {'seen'}:
            return False
        seen = observation['seen']
        return (isinstance(seen, list) and len(seen) == len(params['observed'])
                and all(isinstance(value, str) and TASK_ID.fullmatch(value) for value in seen)
                and len(set(seen)) == len(seen))

    @staticmethod
    def _flash_row(row):
        return (isinstance(row, dict) and row.keys() == {'id', 'generation', 'serial', 'document', 'seen', 'present'}
                and all(isinstance(row[key], str) and TASK_ID.fullmatch(row[key]) for key in ('id', 'generation'))
                and (row['serial'] is None or isinstance(row['serial'], str))
                and isinstance(row['document'], dict) and type(row['seen']) in (int, float)
                and type(row['present']) is bool)

    def accept_board(self, **request):
        self._require_board_runtime()
        reply = self._call('accept-board', request, mutates=True)
        return reply['task_id'], reply['replayed']

    def match_board_request(self, actor, request_id, input_digest, *, kind=None):
        self._require_board_runtime()
        request = dict(actor=actor, request_id=request_id, input_digest=input_digest)
        if kind is not None:
            request['kind'] = kind
        return self._call('match-board-request', request).get('task_id')

    def titanx_evidence(self, action, **document):
        self._require_board_runtime()
        reply = self._call('titanx-evidence', dict(document, action=action)).get('titanx_evidence')
        if not isinstance(reply, dict):
            raise RegistryUnavailable()
        return reply

    def board_state(self, task_id, event, **document):
        self._require_board_runtime()
        return self._call('board-state', dict(document, task_id=task_id, event=event), mutates=True)['changed']

    @staticmethod
    def _lease_reply(reply, action):
        owner = reply.get('input_owner')
        if owner is not None:
            if (not isinstance(owner, dict) or set(owner) != {'id', 'serial', 'actor', 'client_id', 'generation',
                    'state', 'expires', 'scope', 'execution_scope'}):
                return False
        proof = reply.get('execution_lease')
        if action in ('claim', 'renew'):
            return isinstance(proof, dict) and set(proof) == {'id', 'generation', 'token'} and owner is not None
        if action == 'recover':
            return 'input_owner' in reply and owner is None and proof is None
        return proof is None

    def board_lease(self, action, **document):
        self._require_board_runtime()
        result = self._call('board-lease', dict(document, action=action),
                            mutates=action in ('claim', 'renew', 'release', 'recover'))
        return {key: result[key] for key in ('input_owner', 'execution_lease', 'center_hold') if key in result}

    def fence_board_actor(self, actor):
        self._require_board_runtime()
        return self._call('fence-board-actor', {'actor': actor}, mutates=True)['changed']
