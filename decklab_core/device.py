"""One board connection: console stream, probe transactions and SSH sessions."""
from dataclasses import asdict, replace
from collections import deque
from contextlib import nullcontext
import hashlib
import json
import os
import re
import secrets
import shlex
import sqlite3
import threading
import time
import sys

from .config import ANSI, BY_PATH, HOST_PATTERNS, LOG_ROOT, SCROLLBACK, SSH_IDLE, SSH_LIMIT
from .transport import write_serial
from .console_protocol import ConsoleProtocol
from .terminal_state import SerialTerminalState
from .terminal_backend import control_session
from .console_visibility import ConsoleVisibility
from .serial_health import SerialHealth
from .serial_log import SerialLog
from .protocol import PROBE_CMD, RE_LOGIN, RE_PROMPT, SSH_CMD, parse_probe, ssh_enable_state, stock_os_id
if sys.platform == 'win32':
    from serial import SerialException
    from .sessions_windows import SshSession, check_password_login
else:
    from .sessions import SshSession, check_password_login
from .storage import IdentityConfirmationRequired, IdentityError, IdentityMismatch, Store
from .identity import eeprom_serial, hardware_serial, usable_serial
from .boot_marker import attempt_receipt, init_command, marker_serial
from .log_archive import boot_epochs
from .command_archive import CommandArchive, reusable_command
from .archive import log_kind
from .archive_io import open_archive
from .file_transfer import SerialFileTransfer
from .profiles import ProfileBook, SerialSettings, validate_probe_settings
from .esphome_detection import HELP_LINE, usb_identity
from .models import Board, SessionRegistry
from .transactions import SerialTransactions, TransactionError
from .session_base import SSHAuthenticationError, SSHTargetUnidentified, valid_ssh_user, valid_ssh_password
from .native_terminal_journal import terminal_journal
from .tasks import RegistryUnavailable
from . import ssh_native
from .adb_native import NativeComCapture


def _start_background(target, *args):
    """Resource exhaustion must not escape into the sole UART reader."""
    try:
        threading.Thread(target=target, args=args, daemon=True).start()
    except (RuntimeError, OSError):
        return False
    return True


class Device:
    """One physical connection, optionally bound to a persistent board serial."""
    def __init__(self, key, dev, manager=None, record=None, board=None, *, attachment_label=None):
        self.manager = manager
        self.console = ConsoleProtocol(self)
        self.log = SerialLog(self.stable_dir, opener=lambda: self.open_log())
        self.board = board if board is not None else Board(record) if record else None
        self._sessions = self.board.sessions if self.board else SessionRegistry()
        record = self.record
        self.connection_id = secrets.token_hex(12)
        self.adb_wiring = {}
        self.by_path = key                    # physical attachment, not board identity
        store = getattr(manager, 'store', None)
        registry = store if isinstance(store, Store) else getattr(manager, 'board_registry', None)
        if attachment_label is None:
            lookup = getattr(registry, 'attachment_label', None)
            attachment_label = lookup(key) if key and callable(lookup) else ''
        self.attachment_label = attachment_label
        self.temporary_id = hashlib.sha256(key.encode()).hexdigest()[:16] if key else self.connection_id[:16]
        self.dev = dev                    # 当前 /dev/ttyUSBx(会变)
        self.hostname = record['info'].get('hostname', '') if record else ''
        self.cv = threading.Condition()
        self.buf = bytearray()
        self.base = 0
        self.fd = None
        self.serial_settings = None
        self.bytes = 0
        self.last_rx = 0.0
        self.last_health_check = 0.0   # host-side UART check; does not probe the board
        self.started = time.time()
        self.capture_lock = threading.Lock()
        self.capture_events = deque(maxlen=16)
        self.pending_capture_events = deque(maxlen=16)
        self.capture_retry_at = 0
        self.probed = 0                   # 主动探测次数
        self.last_probe = 0.0
        self.fail_count = 0               # 连续打开失败次数(用于退避)
        self.fail_logged = 0.0
        self.last_rescue = 0.0            # 上次尝试自愈的时间
        self.rescue_note = ''             # 自愈结果(页面显示用)
        self.identity_error = ''
        self.identity_association = None
        self.identity_candidate_serial = ''
        self.reported_serial = ''         # unbound probe result, never a persistence key
        self.auto_identify = False
        self.auto_identify_started = False
        self.auto_identify_until = 0.0
        self._identify_retry_at = 0.0
        self._identify_tail = ''
        self._reader = object()
        self._reply_retry_at = 0.0
        self._reply_lock = threading.Lock()
        self._replies = deque(maxlen=32)
        self._reply_running = False
        self._controller_running = False
        self.probing = False
        self.operation_lock = threading.Lock()  # 整个控制台事务互斥,包含手动输入/探测/自愈
        self.transactions = SerialTransactions(self, self.operation_lock)
        self.file_transfer = SerialFileTransfer(self)
        self.write_lock = threading.Lock()      # fd 退役与写入串行,绝不占用输出 cv
        self.boot_index_lock = threading.Lock()
        self.boot_index_cache = {}
        self.command_archive = CommandArchive()
        self.stop = threading.Event()
        self.capture_paused = threading.Event()
        self.rescue_paused = False
        self.thread = None
        self.identity = None
        self.present = False
        self.console_tail = ''
        self.controller_role = None
        self._controller_candidate = None
        self._controller_probe_after = 0.0
        self._controller_probe_until = 0.0
        self._controller_probed = False
        self._controller_input_attempted = False
        self.terminal = SerialTerminalState(self)
        self.visibility = ConsoleVisibility(self)
        self.newline = None            # 收到新提示符后才确认本连接的 CR/LF 策略
        self.probe_info = dict(record['info']) if record else {}
        # preload 可能在没有日志时早退;所有状态必须先初始化。
        self.dead = False
        self.history_loaded = record is None
        self.input_lines = {}
        self.input_sensitive = set()
        self.health = SerialHealth(self)

    @property
    def log_lock(self):
        return self.log.log_lock

    @property
    def logf(self):
        return self.log.logf

    @logf.setter
    def logf(self, value):
        self.log.logf = value

    @property
    def logpath(self):
        return self.log.logpath

    @logpath.setter
    def logpath(self, value):
        self.log.logpath = value

    @property
    def log_error(self):
        return self.log.log_error

    @log_error.setter
    def log_error(self, value):
        self.log.log_error = value

    @property
    def record(self):
        return self.board.record if self.board else None

    @record.setter
    def record(self, record):
        if record is None:
            if self.board:
                self.board.detach(self)
            self.board = None
            self._sessions = SessionRegistry()
        elif self.board:
            self.board.update(record)
        else:
            self.bind_board(Board(record))

    def bind_board(self, board):
        if self.board is not None and self.board.serial != board.serial:
            raise IdentityError('Detach the current board before binding a different serial')
        self._sessions.transfer_to(board.sessions)
        self.board = board
        self._sessions = board.sessions

    @property
    def sessions_lock(self):
        return self._sessions.lock

    @sessions_lock.setter
    def sessions_lock(self, lock):
        self._sessions.lock = lock

    @property
    def ssh_sessions(self):
        return self._sessions.sessions

    @ssh_sessions.setter
    def ssh_sessions(self, sessions):
        self._sessions.sessions = sessions

    @property
    def ssh_pending(self):
        return self._sessions.pending

    @ssh_pending.setter
    def ssh_pending(self, pending):
        self._sessions.pending = pending

    @property
    def local_profile(self):
        """Reader framing and line endings never depend on probe preferences."""
        book = getattr(self.manager, 'profiles', None)
        if not isinstance(book, ProfileBook):
            book = ProfileBook.from_env()
        return book.resolve(self.serial, self.by_path)

    def prepare_reader(self):
        """Called under write_lock. A reopened descriptor may reuse its number."""
        profile = self.local_profile
        self._reader = object()
        with self._reply_lock:
            self._replies.clear()
        with self.cv:
            self.console_tail = self._identify_tail = ''
            self.auto_identify_started = False
            self.terminal.reset_input()
            self.newline = profile.line_ending
        return profile.serial

    @property
    def _probe_catalogue(self):
        return getattr(self.manager, 'board_registry', None) or getattr(self.manager, 'store', None)

    @property
    def profile(self):
        profile = self.local_profile
        get_settings = getattr(self._probe_catalogue, 'get_probe_settings', None)
        try:
            settings = get_settings(self.by_path) if callable(get_settings) else None
            if settings is None:
                return profile
            if not isinstance(settings, dict) or set(settings) != {'mode', 'command'}:
                raise ValueError()
            settings = validate_probe_settings(settings)
        except RegistryUnavailable:
            raise
        except (ValueError, sqlite3.Error):
            raise RegistryUnavailable('设备探测设置读取失败') from None
        return replace(profile, probe=settings['mode'], probe_command=settings['command'],
                       auto_configure_ssh=profile.auto_configure_ssh and settings['mode'] == 'linux')

    def probe_settings(self, include_default=False):
        profile = self.profile
        result = {'mode': profile.probe, 'command': profile.probe_command}
        if include_default:
            result['default_command'] = PROBE_CMD
            family = self.login_os_family()
            profile = self.login_profile(family, profile)
            result['login_os_family'] = family
            result['console_login_override'] = (profile.console_login_override
                or (profile.console_user, profile.console_password) != ('root', 'bianbu'))
        return result

    def login_os_family(self):
        """Use boot evidence only when it is at least as recent as the last system write."""
        catalogue = getattr(self.manager, 'board_registry', None) or getattr(self.manager, 'store', None)
        load = getattr(catalogue, 'latest_flash_os', None)
        serial = self.serial
        learned, written = load(serial) if serial and callable(load) else ('', 0)
        info = self.probe_info
        profiles = getattr(self.manager, 'profiles', None)
        configured = profiles.login_defaults if isinstance(profiles, ProfileBook) else {}
        with self.cv:
            banner, observed = self.terminal.os_banner
        if banner and observed >= written:
            return banner if banner in configured else stock_os_id(banner)
        timestamp = info.get('ts')
        if info.get('os_id') and isinstance(timestamp, (float, int)) and timestamp >= written:
            os_id = info['os_id']
            return os_id if os_id in configured else stock_os_id(os_id)
        return stock_os_id(learned)

    def login_profile(self, family=None, profile=None):
        profile = profile or self.profile
        book = getattr(self.manager, 'profiles', None)
        if isinstance(book, ProfileBook):
            return book.login_profile(profile, self.login_os_family() if family is None else family)
        return profile

    def console_login(self, family=None):
        family = self.login_os_family() if family is None else family
        profile = self.login_profile(family)
        if (not profile.console_login_override and (profile.console_user, profile.console_password) == ('root', 'bianbu')
                and family == 'debian'):
            return 'root', 'debian'
        return profile.console_user, profile.console_password

    @staticmethod
    def _stock_ssh(profile):
        return not profile.ssh_login_override and (profile.ssh_user, profile.ssh_password) == ('root', 'bianbu')

    def _needs_ssh_credentials(self, family, profile):
        if not self._stock_ssh(profile):
            return False
        if family == 'buildroot':
            info = self.probe_info
            timestamp = info.get('ts')
            return not (stock_os_id(info.get('os_id')) == family and info.get('sshd') == 'active'
                        and isinstance(timestamp, (int, float)) and timestamp >= self.started)
        return family == 'debian'

    def preload(self):
        """启动时把最近一份串口日志的尾部装回内存缓冲。

        历史只供页面回看;带时间戳和结束标记的旧日志不能代表现场登录状态。
        识别时先从新收到的 console_tail 确认,必要时请求板子重画提示符。
        """
        try:
            d = self.stable_dir()
            files = sorted(f for f in os.listdir(d)
                           if f.startswith('serial-') and f.endswith('.log') and log_kind(f) == 'serial')
            files.sort(key=lambda name: os.path.getmtime(os.path.join(d, name)))
            if not files:
                return
            with open(os.path.join(d, files[-1]), 'rb') as f:
                f.seek(0, os.SEEK_END)
                f.seek(max(0, f.tell() - SCROLLBACK // 4))
                tail = f.read()
            # Archived lines are written as text with LF-only separators.  The
            # live serial terminal deliberately keeps raw line endings, so
            # normalize only this historical snapshot before mixing it into
            # the same byte buffer; otherwise xterm renders every line after
            # the first one with an increasing horizontal offset.
            tail = tail.replace(b'\r\n', b'\n').replace(b'\r', b'\n').replace(b'\n', b'\r\n')
            self.buf += ('\r\n--- 以下为历史串口日志(%s) ---\r\n' % files[-1]).encode()
            self.buf += tail
            self.buf += '\r\n--- 历史结束 ---\r\n'.encode()
            self.terminal.screen.feed(bytes(self.buf), self.base + len(self.buf), live=False)
            # 历史装饰文字不能参与提示符判断;只用新收到的 console_tail 确认现场。
        except OSError:
            pass

    @property
    def serial(self):
        return self.board.serial if self.board else ''

    @property
    def key(self):
        return self.record['label'] if self.record else 'unprovisioned-' + self.temporary_id

    @property
    def label(self):
        if self.controller_role:
            numbers = getattr(getattr(self.manager, 'control_slots', None), 'serial_controller_numbers', {})
            number = numbers.get(self.controller_role.get('controller_identity'))
            if number is not None:
                return f'ESPHome #{number}'
            return self.attachment_label or 'ESPHome · ' + os.path.basename(self.dev)
        return self.key if self.serial else self.attachment_label or self.key

    def stable_dir(self):
        if self.serial:
            directory = self.board.archive_path
        else:
            directory = os.path.join('_unprovisioned', self.temporary_id, self.connection_id)
        path = os.path.join(LOG_ROOT, directory)
        os.makedirs(path, exist_ok=True)
        return path

    def stop_capture(self):
        self.stop.set()
        self.transactions.interrupt_guarded_write()

    def detach_identity(self, connection_id=None, line_ending=None):
        """Start a new logical connection on the same UART before a physical board swap."""
        self.visibility.finish(self.visibility.token, discard=True)
        self.record = None
        self.newline = self.local_profile.line_ending if line_ending is None else line_ending
        self.connection_id = connection_id or secrets.token_hex(12)
        self.transactions.interrupt_guarded_write()
        self.adb_wiring = {}
        self.flash_connected = False
        self.flash_mode = ''
        self.flash_last_seen = 0
        self.flash_wiring = {}
        self.controller_role = None
        self._controller_candidate = None
        self._controller_probe_until = 0.0
        self.log.clear_preview()
        self.terminal.screen.close()
        self.terminal = SerialTerminalState(self)
        self.hostname = ''
        self.probe_info = {}
        self.reported_serial = ''
        self.identity_association = None
        self.identity_candidate_serial = ''
        self.identity_error = '已进入换板识别模式；新板出现登录提示后自动识别一次'
        self.auto_identify_started = False
        self._identify_retry_at = 0.0
        self._identify_tail = ''
        self.started = time.time()
        with self.capture_lock:
            self.capture_events.clear()
        self.bytes = 0
        self.last_rx = 0.0
        self.last_health_check = 0.0
        self.health.reset()
        self.console_tail = ''
        self.history_loaded = True
        self.logpath = None
        with self.cv:
            self.base += len(self.buf)
            self.buf.clear()
            self.cv.notify_all()

    def archive_connections(self):
        """List separate captures on this attachment, without inferring board identity."""
        if self.serial:
            return []
        root = os.path.join(os.path.realpath(LOG_ROOT), '_unprovisioned', self.temporary_id)
        if os.path.realpath(root) != root or not os.path.isdir(root):
            return []
        connections = []
        for entry in os.scandir(root):
            if not re.fullmatch(r'[0-9a-f]{24}', entry.name) or not entry.is_dir(follow_symlinks=False):
                continue
            try:
                files = self.log_files(directory=entry.path)
                if not files:
                    continue
                first = min(files, key=lambda item: (item['date'], item['mtime'], item['name']))
                with open_archive(os.path.join(entry.path, first['name'])) as source:
                    stamp = source.read(21).decode('ascii', 'replace')
            except OSError:
                continue  # One unavailable old capture must not hide the live connection.
            started = stamp[:19] if re.fullmatch(r'\d{4}-\d\d-\d\d \d\d:\d\d:\d\d  ', stamp) else ''
            connections.append({'id': entry.name, 'started': started,
                'last_seen': max(item['mtime'] for item in files),
                'size': sum(item['size'] for item in files), 'current': entry.name == self.connection_id})
        if not any(item['current'] for item in connections):
            connections.append({'id': self.connection_id,
                'started': time.strftime('%Y-%m-%d %H:%M:%S', time.localtime(self.started)),
                'last_seen': self.started, 'size': 0, 'current': True})
        return sorted(connections, key=lambda item: (item['started'], item['last_seen'], item['id']), reverse=True)

    def log_files(self, directory=None):
        root = directory if directory is not None else self.stable_dir()
        files = []
        for name in os.listdir(root):
            path = os.path.join(root, name)
            if not name.endswith('.log') or not os.path.isfile(path) or os.path.islink(path):
                continue
            stamp = re.search(r'(\d{8})\.log$', name)
            date = stamp.group(1) if stamp else ''
            stat_result = os.stat(path)
            files.append({'name': name, 'size': stat_result.st_size,
                          'mtime': stat_result.st_mtime,
                          'date': ('%s-%s-%s' % (date[:4], date[4:6], date[6:]) if date else ''),
                          'kind': log_kind(name)})
        # Filename prefixes mix serial/SSH logs, so lexicographic order is not time order.
        files.sort(key=lambda item: (item['date'], item['mtime'], item['name']), reverse=True)
        return files

    def boot_epochs(self, files=None, directory=None):
        with self.boot_index_lock:
            root = directory if directory is not None else self.stable_dir()
            selected = files if files is not None else self.log_files(directory=root)
            result = boot_epochs(root, selected, cache=self.boot_index_cache)
            names = {entry['name'] for entry in selected if entry.get('kind') == 'serial'}
            for name in set(self.boot_index_cache) - names:
                del self.boot_index_cache[name]
            return result

    def _output_tail(self, sid):
        if sid == 'serial':
            return self.console_tail
        session = self.get_session(sid)
        if not session:
            return ''
        with session.cv:
            return bytes(session.buf[-2048:]).decode('utf-8', 'replace')

    def prepare_input_audit(self):
        if self.serial and self.manager:
            journal = terminal_journal(self.manager)
            if journal is None:
                raise RegistryUnavailable()
            return journal.prepare_session_input(self.serial)
        return None

    def record_input(self, sid, actor, text, *, audit=None):
        """Audit submitted input and collect reusable command lines without passwords."""
        if not text or (audit is None and (not self.serial or not self.manager)):
            return
        commands = []
        key = (sid, actor)
        tail = ANSI.sub('', self._output_tail(sid))
        if re.search(r'(?:password|passphrase|密码)[^\n\r:：]{0,80}[:：]\s*$', tail, re.I):
            self.input_sensitive.add(key)
        line = self.input_lines.get(key, '')
        # Remove cursor/function-key CSI sequences.  Their editing semantics are
        # ambiguous, so they must never become fake reusable commands.
        text = re.sub(r'\x1b\[[0-9;?]*[ -/]*[@-~]', '', text)
        for char in text:
            if char in '\r\n':
                command = line.strip()
                contains_secret = re.search(
                    r'(?i)(?:password|passwd|passphrase|token|secret|api[_-]?key)\s*=', line)
                if (reusable_command(command) and not line.startswith(' ') and not contains_secret
                        and key not in self.input_sensitive):
                    commands.append(command)
                line = ''
                self.input_sensitive.discard(key)
            elif char in ('\x08', '\x7f'):
                line = line[:-1]
            elif char == '\x03':
                line = ''
                self.input_sensitive.discard(key)
            elif char == '\t' or ord(char) >= 32:
                if len(line) < 2048:
                    line += char
        self.input_lines[key] = line
        if audit is None:
            journal = terminal_journal(self.manager)
            if journal is None:
                raise RegistryUnavailable()
            journal.record_session_input(self.serial, sid, actor, commands)
        else:
            audit(sid, actor, commands)

    def open_log(self):
        self.log.open()

    def append(self, data, received=True):
        b = data if isinstance(data, bytes) else data.encode('utf-8', 'replace')
        replies = ()
        with self.log_lock:
            connection, received_before = self.connection_id, self.bytes
            had_log_error = bool(self.log.log_error)
            if received:
                self.visibility.interrupt_for_system_output(b)
            internal = self.visibility.active
            text = self.log.consume(b, received, internal=internal)
            # Local status belongs only in archives, never in the UART bytes.
            if received:
                with self.cv:
                    terminal = self.terminal
                    self.terminal.observe(b)
                    self.buf += b
                    if len(self.buf) > SCROLLBACK:
                        drop = len(self.buf) - SCROLLBACK
                        del self.buf[:drop]
                        self.base += drop
                    self.terminal.prune(self.base)
                    self.bytes += len(b)
                    self.last_rx = time.time()
                    self.console_tail = (self.console_tail + text)[-4096:]
                    self.observe_controller()
                    self.sniff(self.console_tail)
                    links = getattr(self.manager, 'console_links', None)
                    if links is not None:
                        links.observe(self, self.console_tail)
                    self._maybe_auto_identify(text)
                    end_off = self.base + len(self.buf)
                    presentation = self.visibility.file_transfer_presentation(b, internal)
                    replies = terminal.screen.feed(presentation, end_off, raw_length=len(b))
                    if internal and terminal.screen.error:
                        self.log.display(text)
                        self.visibility.finish(self.visibility.token)
                    if (self.visibility.active and self.visibility.kind == 'terminal-setup'
                            and not terminal.input_pending and terminal.prompt()):
                        self.visibility.finish(self.visibility.token)
                    self.cv.notify_all()
            failed = bool(self.log.log_error)
        if had_log_error != failed:
            self.capture_event('serial-archive-write-failed' if failed else 'serial-archive-write-resumed',
                               connection=connection, received=received_before)
        if replies and self._probe_catalogue is not None:
            # Terminal replies also require registry authorization. Keep them
            # ordered and bounded without parking either platform's reader.
            with self._reply_lock:
                if time.monotonic() < self._reply_retry_at:
                    return
                self._replies.extend((reply, connection, self._reader) for reply in replies)
                if not self._reply_running:
                    self._reply_running = True
                    if not _start_background(self._send_replies):
                        self._discard_replies()
        else:
            for reply in replies:
                self._protocol_reply(reply, connection)

    def _discard_replies(self):
        # Caller holds _reply_lock. A failed write must never be replayed.
        self._replies.clear()
        self._reply_running = False
        self._reply_retry_at = time.monotonic() + 1

    def _send_replies(self):
        try:
            while True:
                with self._reply_lock:
                    if not self._replies:
                        self._reply_running = False
                        return
                    reply, connection, reader = self._replies.popleft()
                _ = self.profile  # Automatic input requires readable preferences.
                if reader is self._reader and connection == self.connection_id:
                    self._protocol_reply(reply, connection, reader)
        except Exception:
            with self._reply_lock:
                self._discard_replies()

    def capture_event(self, name, *, connection=None, received=None):
        store = getattr(self.manager, 'store', None)
        native = getattr(self.manager, 'terminal_registry', None)
        with self.capture_lock:
            if connection is not None and connection != self.connection_id:
                return
            item = {'event': name, 'at': time.time(), 'connection_id': self.connection_id,
                    'received': self.bytes if received is None else received}
            self.capture_events.append(item)
            if self.serial and isinstance(store, Store):
                self.pending_capture_events.append((self.serial, item))
            elif self.serial and native is not None:
                native.queue_capture_event(self.serial, item)

    def flush_capture_events(self):
        store = getattr(self.manager, 'store', None)
        if not (self.pending_capture_events and isinstance(store, Store)
                and time.monotonic() >= self.capture_retry_at and store.lock.acquire(blocking=False)):
            return
        try:
            with self.capture_lock:
                while self.pending_capture_events:
                    serial, event = self.pending_capture_events[0]
                    try:
                        store.event(serial, 'collector', event['event'], json.dumps(event))
                    except sqlite3.Error:
                        # The registry can be on the same full disk as the log.
                        # Keep the boundary in memory until the next transition.
                        self.capture_retry_at = time.monotonic() + 15
                        break
                    self.pending_capture_events.popleft()
        finally:
            store.lock.release()

    def _protocol_reply(self, text, connection=None, reader=None):
        from .board_maintenance import maintenance_for
        maintenance = maintenance_for(self.manager)
        try:
            # Fixed terminal replies can accompany an active console operation,
            # but are still writes: board execution ownership and flash holds
            # must fence the collector's automatic input as well.
            with maintenance.operation(self.serial, allow_parallel=True) if maintenance else nullcontext():
                return self._protocol_reply_locked(text, connection, reader)
        except (TransactionError, RegistryUnavailable):
            return False

    def _protocol_reply_locked(self, text, connection=None, reader=None):
        # System replies use the same write lock and pinned connection, but do
        # not claim user input, change termios or become command-history entries.
        with self.write_lock:
            if getattr(getattr(self.manager, 'tasks', None), 'registry_owner', None) is not None:
                self.transactions.check_owner('service', include_uart=False)
            if (self.stop.is_set() or self.capture_paused.is_set() or not self.present or self.fd is None
                    or reader is not None and reader is not self._reader
                    or connection is not None and connection != self.connection_id):
                return False
            if sys.platform == 'win32':
                try:
                    encoded = text.encode('utf-8')
                    return self.fd.write(encoded) == len(encoded)
                except (OSError, SerialException):
                    return False
            return write_serial(os.path.join(BY_PATH, self.by_path), text,
                                identity=self.identity, cancel=self.stop)[0]

    def close_log(self):
        self.visibility.finish(self.visibility.token)
        self.log.close()

    def _write(self, text, *, guarded_com=False, controller_probe=False):
        with self.cv:
            if not controller_probe:
                self._controller_input_attempted = True
                self.terminal.input_pending = True
        with self.write_lock:
            lease = self.transactions.current
            if lease:
                # COM writes directly through the original handle. POSIX
                # checks durable authorization again after opening its fd.
                lease.check(recheck_registry=sys.platform == 'win32')
            if self.stop.is_set() or not self.present or self.fd is None:
                return False, '设备未打开或已重新枚举'
            if sys.platform == 'win32':
                encoded = text.encode('utf-8', 'replace')
                if (guarded_com and lease is not None and isinstance(self.fd, NativeComCapture)
                        and self.fd.guarded_write_supported):
                    # A typed failure escapes the context so a cancellation
                    # recheck cannot hide an uncertain or partial receipt.
                    self.fd.write_guarded(encoded, lease)
                    return True, ''
                try:
                    if self.fd.write(encoded) != len(encoded):
                        return False, 'COM 写入不完整'
                    return True, ''
                except (OSError, SerialException) as error:
                    return False, str(error)
            return write_serial(os.path.join(BY_PATH, self.by_path), text,
                                identity=self.identity, cancel=lease or self.stop)

    def set_controller_candidate(self, usb_serial):
        self._controller_candidate = None if self.serial or self.auto_identify else usb_serial
        if self._controller_candidate is not None and not self._controller_probed:
            identity = usb_identity(self._controller_candidate)
            numbers = getattr(getattr(self.manager, 'control_slots', None), 'serial_controller_numbers', {})
            if identity in numbers:
                self._recognize_controller(identity)
                return
            self._controller_probe_until = time.monotonic() + 3

    def _recognize_controller(self, identity):
        self.controller_role = {'provider': 'esphome-board', 'slots': [0, 1, 2, 3], 'power_slots': [0],
                                'controller_identity': identity}
        self._controller_probe_until = 0.0

    def observe_controller(self):
        if (self._controller_candidate is not None and not self.controller_role and not self.serial
                and HELP_LINE.search(self.console_tail)):
            self._recognize_controller(usb_identity(self._controller_candidate))

    def probe_controller(self):
        now = time.monotonic()
        if (not self._controller_probe_after <= now < self._controller_probe_until
                or self._controller_candidate is None or self.controller_role or self._controller_input_attempted
                or self.serial or self.auto_identify or self.serial_settings != SerialSettings()):
            return
        if self._probe_catalogue is None:
            return self._probe_controller(self.connection_id, self._reader)
        if not self._controller_running:
            self._controller_running = True
            if not _start_background(self._probe_controller, self.connection_id, self._reader):
                self._controller_running = False
                self._controller_probe_after = now + 1

    def _probe_controller(self, connection, reader):
        try:
            try:
                if self.profile.probe == 'manual':
                    self._controller_probe_until = 0.0
                    return
            except RegistryUnavailable:
                self._controller_probe_after = time.monotonic() + 1
                return
            with self.transactions.begin('controller-identify', 2, expected_connection=connection) as lease:
                if (reader is not self._reader or self.serial or self.auto_identify or self._controller_input_attempted
                        or self._controller_candidate is None or self.controller_role
                        or time.monotonic() >= self._controller_probe_until
                        or self.terminal.input_pending or self.capture_paused.is_set()):
                    return
                text = ANSI.sub('', self.console_tail)
                if re.search(RE_PROMPT, text, re.M) or re.search(RE_LOGIN, text, re.I):
                    self._controller_probe_until = 0.0
                    return
                retry_if_silent = not self._controller_probed
                self._controller_probe_until = 0.0
                self._controller_probed = True
                lease.input_written, _ = self._write('help\n', controller_probe=True)
                if retry_if_silent and lease.input_written:
                    now = time.monotonic()
                    self._controller_probe_after = now + 2
                    self._controller_probe_until = now + 5
        except (TransactionError, RegistryUnavailable):
            # Never supersede a user or operation holding this UART.
            pass
        finally:
            self._controller_running = False

    def send(self, text, *, after_write=None, guarded_com=False):
        # probing 布尔值的检查/赋值并不原子;所有写入口共用事务锁才不会串话。
        if self.file_transfer.active:
            return False, '串口文件传输中，请完成或取消后再输入'
        try:
            with self.transactions.begin('input', 5) as lease:
                with self.cv:
                    self.terminal.input_pending = True
                    self.terminal.authority = (lease.actor, lease.client_id)
                    self.terminal.screen.control(lease.actor, lease.client_id, takeover=True)
                result = self._write(text, guarded_com=True) if guarded_com else self._write(text)
                lease.input_written = result[0]
                if lease.input_written and after_write is not None:
                    after_write()
                return result
        except TransactionError as error:
            return False, str(error)

    def sniff(self, text):
        """被动嗅探 hostname —— 不改动板子,只读它自己吐出来的内容。"""
        for line in text.split('\n'):
            s = ANSI.sub('', line.rstrip('\r').split('\r')[-1]).strip()
            if not s:
                continue
            for i, pat in enumerate(HOST_PATTERNS):
                if i == 4:
                    continue
                m = pat.match(s)
                if m:
                    h = m.group(1)
                    if h and h != self.hostname and not h.startswith('localhost'):
                        self.hostname = h
                        return

    def _maybe_auto_identify(self, text):
        """Only inspect local state on the capture thread."""
        if (not self.auto_identify or self.auto_identify_started or self.serial or self.controller_role
                or not self.manager or not self.present or self.fd is None or self.stop.is_set()):
            return
        now = time.monotonic()
        if now >= self.auto_identify_until:
            self.auto_identify = False
            return
        if now < self._identify_retry_at:
            return
        # Keep split prompts, but never retry from a prompt preceding a failure.
        self._identify_tail = (self._identify_tail + text)[-4096:]
        clean = ANSI.sub('', self._identify_tail)
        if not (re.search(RE_PROMPT, clean, re.M) or re.search(RE_LOGIN, clean, re.I)):
            return
        self._identify_tail = ''
        self.auto_identify_started = True
        if not _start_background(self._identify_once, self.connection_id, self.auto_identify_until, self._reader):
            self.auto_identify_started = False
            self._identify_retry_at = now + 1

    def _identify_once(self, connection, deadline, reader):
        manager = self.manager

        def current():
            return (reader is self._reader and self.connection_id == connection and self.auto_identify_until == deadline
                    and manager.devices.get(self.by_path) is self
                    and manager.armed_paths.get(self.by_path) == deadline)

        def check(stage):
            if stage not in ('acquiring-console', 'checking-shell', 'sending-probe'):
                return
            if (not current() or not self.auto_identify or time.monotonic() >= deadline or self.serial
                    or self.controller_role or self.stop.is_set() or not self.present or self.fd is None
                    or self.capture_paused.is_set()):
                raise TransactionError('stale', '自动识别连接或时限已变化')
            lease = self.transactions.current
            if lease is not None:
                lease.deadline = min(lease.deadline, deadline)

        retry = False
        try:
            try:
                profile = self.profile
            except (ValueError, sqlite3.Error):
                # A subsequent prompt can retry a failed settings read. Never
                # replay a probe whose input may already have been sent.
                retry = True
                return
            if profile.probe == 'manual':
                return
            check('acquiring-console')
            result = self.run_probe(on_stage=check, _auto_profile=profile)
            if current() and not result.get('ok') and not self.stop.is_set():
                self.identity_error = '自动识别失败：' + str(result.get('error') or '未知错误')
        except (RegistryUnavailable, TransactionError):
            pass
        finally:
            with manager.lock:
                if current():
                    if retry and time.monotonic() < deadline:
                        self._identify_retry_at = time.monotonic() + 1
                        self.auto_identify_started = False
                    else:
                        self.auto_identify = False
                        manager.armed_paths.pop(self.by_path, None)

    def read(self, off, wait=15.0, *, window=None):
        if not self.history_loaded:
            with self.log_lock:
                if not self.history_loaded:
                    self.preload()
                    self.history_loaded = True
        if off <= 0:
            wait = 0        # 首次加载/切换设备:立刻返回已有内容。
                            # 否则会白等一次长轮询(最多 15s),表现为"切设备很慢"。
        deadline = time.monotonic() + wait
        with self.cv:
            while (self.fd is not None and off >= self.base + len(self.buf)
                   and (remaining := deadline - time.monotonic()) > 0):
                self.cv.wait(min(1.0, remaining))
            if window is not None:
                data, offsets = window.capture(self.buf, self.base, off)
                return offsets, data, self.fd is not None
            start = max(off - self.base, 0) if off > self.base else 0
            return self.base + len(self.buf), bytes(self.buf[start:]), self.fd is not None

    # ---- 在串口上跑命令(识别 / 开 SSH) ----
    # 注意:串口是独占的,这些操作会往板子控制台打字,和"读"共用同一条链路,
    # 但不会和采集线程抢读(写是独立通路)。同一时刻只允许一个这样的操作。

    def now_off(self):
        with self.cv:
            return self.base + len(self.buf)

    def _since(self, base):
        """取缓冲里绝对偏移 base 之后的内容(缓冲会裁剪,所以要按绝对偏移换算)。"""
        with self.cv:
            i = max(base - self.base, 0)
            return bytes(self.buf[i:]).decode('utf-8', 'replace')

    def _say(self, msg):
        self.append('\r\n*** %s ***\r\n' % msg, received=False)

    def _wait(self, base, pattern, timeout=20.0):
        return self.console.wait(base, pattern, timeout)

    def ensure_shell(self, base):
        return self.console.ensure_shell(base)

    def _run_cmd(self, cmd, timeout=30.0, expected_connection=None, *, on_stage=None):
        return self.console.run_command(cmd, timeout, expected_connection=expected_connection,
                                        on_stage=on_stage)

    def _run_cmd_locked(self, cmd, timeout, ensure_shell=True, *, on_stage=None):
        return self.console.run_locked(cmd, timeout, ensure_shell, on_stage=on_stage)

    def run_probe(self, init_boot_marker=False, association=None, actor='web', *, on_stage=None,
                  identify_task=None, marker_attempt=None, _auto_profile=None):
        """Read identity metadata; create a /boot marker only on explicit request."""
        if self.controller_role:
            return {'ok': False, 'error': '此串口是 ESPHome 板卡控制器'}
        profile = _auto_profile or self.profile
        if profile.probe == 'manual':
            return {'ok': False, 'error': '当前配置仅提供原始串口，未启用 Linux shell 探测'}
        if init_boot_marker and profile.probe != 'linux':
            return {'ok': False, 'error': '仅默认 Linux 探测支持创建 /boot 软件标记'}
        if init_boot_marker and self.serial and self.probe_info.get('serial_source') != 'boot-marker':
            return {'ok': False, 'error': '设备已有身份，无需创建 /boot 软件标记'}
        origin = self.stop
        origin_connection = self.connection_id
        probe_command = profile.probe_command if profile.probe == 'custom' else PROBE_CMD
        if profile.probe == 'custom':
            # Isolate exit/exec/set -e and syntax errors from the interactive
            # console, so the nonce's completion marker is still emitted.
            probe_command = ('sh -c ' + shlex.quote(probe_command)
                             + '; __sd_probe_status=$?; '
                             + "printf '\\n__SD_PROBE_EXIT=%s\\n' \"$__sd_probe_status\"; "
                             + 'unset __sd_probe_status')
        cmd = probe_command
        if init_boot_marker:
            marker = marker_attempt[0] if marker_attempt is not None else None
            cmd = init_command(marker=marker, allow_create=marker_attempt is None or not self.serial)
            cmd += ' && { ' + probe_command + '; }'
        progress = {'on_stage': on_stage} if on_stage is not None else {}
        ok, raw = self._run_cmd(cmd, timeout=30, expected_connection=origin_connection, **progress)
        if not ok:
            return {'ok': False, 'error': raw}
        if on_stage is not None:
            on_stage('reading-probe-result')
        if profile.probe == 'custom':
            statuses = re.findall(r'^__SD_PROBE_EXIT=(\d+)\r?$', raw, re.M)
            if len(statuses) != 1:
                return {'ok': False, 'error': '自定义探测缺少或重复退出状态', 'raw': raw[-1200:]}
            exit_code = int(statuses[0])
            raw = re.sub(r'^__SD_PROBE_EXIT=\d+\r?\n?', '', raw, flags=re.M)
            if exit_code:
                return {'ok': False, 'error': '自定义探测命令退出码 %s' % exit_code,
                        'exit_code': exit_code, 'raw': raw[-1200:]}
        error = re.search(r'^BOOT_MARKER_ERROR=(.*)$', raw, re.M)
        if error:
            reason = error.group(1).rstrip('\r')
            if (marker_attempt is not None and reason in (
                    'not-a-regular-file', 'registered-marker-missing', 'invalid-existing-marker')
                    and raw.strip() == 'BOOT_MARKER_ERROR=' + reason):
                marker_attempt[1]('boot-marker-refused', {'reason': reason})
            return {'ok': False, 'error': '/boot 标记初始化失败: ' + reason}
        try:
            info = parse_probe(raw, strict=profile.probe != 'custom')
            if marker_attempt is not None:
                receipt = attempt_receipt(raw, marker_attempt[0], marker_serial(info))
        except ValueError as e:
            return {'ok': False, 'error': str(e)}
        if marker_attempt is not None:
            marker_attempt[1]('boot-marker-observed', receipt)
        info['ok'] = True
        if profile.probe == 'custom':
            info['exit_code'] = 0
        info['ts'] = time.time()
        info['needs_provisioning'] = not bool(eeprom_serial(info) or usable_serial(info.get('serial')))
        has_identity = bool(eeprom_serial(info) or usable_serial(info.get('serial'))
                            or hardware_serial(info) or marker_serial(info))
        metadata_only = profile.probe == 'custom' and not has_identity
        if metadata_only:
            info['identified'] = False
        if on_stage is not None:
            on_stage('applying-probe-result')
        with self.operation_lock:
            if self.stop is not origin or origin.is_set() or self.connection_id != origin_connection:
                return {'ok': False, 'error': '识别期间设备已重新枚举'}
            try:
                self.transactions.check_context()
            except TransactionError as error:
                return {'ok': False, 'error': str(error)}
            if metadata_only and identify_task is not None and self.serial:
                return {'ok': False, 'code': 'identity-mismatch', 'error': '探测结果未核实当前板号'}
            if self.manager and not metadata_only:
                try:
                    if association is not None:
                        bind_options = {'identify_task': identify_task} if identify_task is not None else {}
                        self.manager.identify(self, info, association=association, actor=actor, **bind_options)
                    elif identify_task is not None:
                        self.manager.identify(self, info, identify_task=identify_task)
                    else:
                        self.manager.identify(self, info)
                except (IdentityError, OSError) as error:
                    self.identity_error = str(error)
                    self.reported_serial = info.get('serial', '')
                    if isinstance(error, IdentityConfirmationRequired) and actor == 'web':
                        return {'ok': False, 'error': str(error), 'code': 'identity-confirmation-required',
                                'identity_confirmation': error.confirmation}
                    if isinstance(error, IdentityMismatch):
                        return {'ok': False, 'error': str(error), 'code': 'identity-mismatch'}
                    return {'ok': False, 'error': str(error)}
            self.identity_error = ''
            self.reported_serial = info.get('reported_serial', info.get('serial', ''))
            self.probe_info = info
            # Identity and storage follow the confirmed serial; hostname is display metadata.
            if info.get('serial') and not self.hostname:
                self.hostname = info['serial']
            self._say('识别结果: 序列号=%s 主机名=%s IP=%s sshd=%s'
                      % (info.get('serial') or '-', info.get('hostname') or '-',
                         ','.join(info.get('ips') or []) or '-', info.get('sshd') or '-'))
        return info

    def configure_root_ssh(self):
        return self.console.configure_root_ssh()

    def ssh_settings(self, profile=None, *, strict=False):
        """Public SSH configuration metadata; the password stays in the store."""
        family = self.login_os_family()
        profile = self.login_profile(family, profile)
        store = terminal_journal(self.manager)
        metadata = getattr(store, 'get_ssh_credentials_metadata', None)
        if self.serial and callable(metadata):
            try:
                settings = metadata(self.serial)
            except RegistryUnavailable:
                if strict:
                    raise
                settings = None
            except Exception:
                settings = None
            if (isinstance(settings, dict) and settings.get('saved')
                    and valid_ssh_user(settings.get('user'))):
                return {'saved': True, 'user': settings['user'], **({'os_family': family} if family else {})}
        result = {'saved': False, 'user': profile.ssh_user}
        if family:
            result['os_family'] = family
        if self._needs_ssh_credentials(family, profile):
            result.update(user='', needs_credentials=True)
        return result

    def ssh_connect(self, actor='web', title='', ssh_user=None, ssh_password=None, *, on_stage=None, identify_task=None):
        """Connect an independent SSH session without changing board credentials.

        没有 IP 就先识别一次 —— 这正是"识别设备"存在的意义:串口负责拿到
        IP/序列号/sshd 状态,SSH 会话负责后续高效操作。两者并存、各记各的日志。
        """
        grants = getattr(self.manager, 'agent_grants', None)
        if grants is not None:
            grants.check_actor(actor)
        stage = on_stage or (lambda *args: None)
        self.transactions.check_context()
        origin = self.stop
        connection_id = self.connection_id
        info = self.probe_info
        store = terminal_journal(self.manager)
        explicit = ssh_user is not None or ssh_password is not None
        # A resumed attachment may already show the archived serial and IP while
        # its new connection ID still has no evidence in the identity store.
        original_serial = self.serial
        verify_identity = False
        if actor == 'web' and explicit and original_serial and callable(
                getattr(store, 'connection_identified_as', None)):
            try:
                verify_identity = not store.connection_identified_as(connection_id, original_serial)
            except (sqlite3.Error, RegistryUnavailable):
                # Opening a temporary shell still works if the store is unavailable.
                pass
        stage('selecting-ssh-address')
        if identify_task is not None or verify_identity or not info.get('ips') or (self.manager and not self.serial):
            stage('reading-ssh-address-from-console')
            if identify_task is None:
                r = self.run_probe()
            else:
                r = self.run_probe(on_stage=on_stage, identify_task=identify_task)
                if (not r.get('ok') or not self.serial or self.board is None or self.board.connection is not self
                        or self.stop is not origin or origin.is_set() or self.connection_id != connection_id
                        or not store.connection_identified_as(connection_id, self.serial)):
                    raise SSHTargetUnidentified()
            if not r.get('ok'):
                if verify_identity:
                    return None, '保存 SSH 账号前未能核实本次连接的板号：%s' % r.get('error')
                return None, '需要先拿到 IP,但识别失败: %s' % r.get('error')
            if verify_identity and (self.stop is not origin or self.connection_id != connection_id
                                    or self.serial != original_serial or r.get('serial') != original_serial):
                return None, '本次连接尚未核实为所选板卡，请先识别设备后重试'
            info = self.probe_info
        from .session_base import ssh_address
        ip = ssh_address(info)
        if not ip:
            if identify_task is not None:
                raise SSHTargetUnidentified()
            return None, '没找到可用 IP(只看到 docker0 之类的内部地址)'
        stage('found-ssh-address', ip)
        self.reap_sessions()
        registry = self._sessions
        # A named agent gets one long-lived shell per board.  Reusing the PTY
        # preserves shell state (cwd, exported variables, tmux, etc.) and lets
        # the human UI keep one visible tab for that agent.  The web UI uses
        # actor=web and therefore continues to create an independent session.
        persistent = bool(actor and actor != 'web')
        if persistent:
            with self.sessions_lock:
                existing = next((candidate for candidate in self.ssh_sessions.values()
                                 if (getattr(candidate, 'kind', 'ssh') == 'ssh' and getattr(candidate, 'actor', '') == actor
                                     and not getattr(candidate, 'closed', True)
                                     and getattr(candidate, 'fd', None) is not None)), None)
                if existing and title:
                    existing.title = title
            if existing:
                stage('reusing-ssh-session')
                return existing, ''
        with registry.lock:
            if self._sessions is not registry:
                return None, '设备身份已变化，请重新建立 SSH 会话'
            if len(registry.sessions) + registry.pending >= SSH_LIMIT:
                return None, '终端会话已达上限(%d),请先关闭闲置会话' % SSH_LIMIT
            sid = 'ssh' + secrets.token_hex(12)
            registry.pending += 1
        session = None
        authenticated_transport = None
        attempted_passwords = []
        credential_serial = self.serial
        stored = None
        credential_revision = 0
        credential_store_available = callable(getattr(store, 'get_ssh_credentials', None))

        def safe_error(detail):
            value = str(detail)
            for secret in sorted(set(attempted_passwords), key=len, reverse=True):
                if secret:
                    value = value.replace(secret, '<redacted>')
            return value

        try:
            if self.stop is not origin or origin.is_set() or self.connection_id != connection_id:
                return None, '设备已重新枚举,请重新识别 IP'
            profile = self.profile
            stage('reading-ssh-settings')
            if credential_serial and credential_store_available:
                try:
                    stored = store.get_ssh_credentials(credential_serial)
                except Exception:
                    # An explicit replacement can still connect during a storage
                    # failure, but must not claim it remembered the credentials.
                    credential_store_available = False
                    if not explicit:
                        return None, '无法读取已保存 SSH 配置，请检查服务端存储'
                if isinstance(stored, dict):
                    credential_revision = stored['revision']
                else:
                    stored = None
            family = self.login_os_family() if not explicit and stored is None else ''
            profile = self.login_profile(family, profile)
            user = ssh_user if ssh_user is not None else (
                stored['ssh_user'] if stored else profile.ssh_user)
            password = (ssh_password if ssh_password is not None
                        else stored['ssh_password'] if stored else profile.ssh_password)
            if self._needs_ssh_credentials(family, profile):
                stage('ssh-credentials-needed')
                raise SSHAuthenticationError('', needs_credentials=True)
            if not valid_ssh_user(user) or not valid_ssh_password(password):
                return None, 'SSH 用户或密码格式无效'
            candidates = [password]
            if not explicit and stored is None and not family:
                candidates.extend(candidate for candidate in ('bianbu', 'debian')
                                  if candidate not in candidates)
            stage('authenticating-ssh-explicit' if explicit else 'authenticating-ssh-saved' if stored
                  else 'authenticating-ssh-default', ip)
            native_gateway = ssh_native.gateway()
            for candidate in candidates:
                self.transactions.check_context()
                if self.stop is not origin or origin.is_set() or self.connection_id != connection_id:
                    return None, '设备已重新枚举,请重新识别 IP'
                attempted_passwords.append(candidate)
                if native_gateway is None:
                    authenticated, denied, detail = check_password_login(ip, user, candidate)
                else:
                    authenticated_transport = ssh_native.NativeSshTerminal.authenticate(native_gateway, ip, user, candidate)
                    authenticated = authenticated_transport is not None
                    denied, detail = not authenticated, ''
                # A connection/cancellation change must win over a late login
                # result, including the last rejected candidate in the list.
                self.transactions.check_context()
                if self.stop is not origin or origin.is_set() or self.connection_id != connection_id:
                    return None, '设备已重新枚举,请重新识别 IP'
                if authenticated:
                    password = candidate
                    break
                if not denied:
                    return None, safe_error(detail)
            else:
                # Authentication failure returns control to the user; service
                # setup is separate. Never write credentials to the console.
                raise SSHAuthenticationError(user)
            stage('opening-ssh-terminal', ip)
            self.transactions.check_context()
            if (self.stop is not origin or origin.is_set() or self.connection_id != connection_id
                    or self._sessions is not registry or self.serial != credential_serial):
                return None, '设备已重新枚举,请重新识别 IP'
            session_args = {'user': user, 'password': password}
            if authenticated_transport is None:
                session = SshSession(sid, ip, self.label, self.stable_dir(), **session_args)
            else:
                session = ssh_native.NativeSshSession(sid, ip, self.label, self.stable_dir(),
                                                      transport=authenticated_transport, **session_args)
                authenticated_transport = None
            session.auto_configured = False
            session.ssh_credentials_saved = bool(stored and not explicit)
            session.ssh_credentials_note = ''
            session.actor, session.title = actor, title
            session.agent_grants = grants
            session._board_device = self
            control_session(session, actor, self.transactions.client_id)
            session.persistent = persistent
            if self.manager and self.serial:
                if store is None:
                    raise RegistryUnavailable()
                store.open_session(sid, self.serial, actor, title, ip)
                session.store = store
            if not session.ensure():
                session.close()
                return None, '建立 SSH 会话失败'
            with self.operation_lock:
                self.transactions.check_context()
                if (self.stop is not origin or origin.is_set() or self.connection_id != connection_id
                        or self._sessions is not registry or self.serial != credential_serial):
                    session.close()
                    return None, '设备已重新枚举,SSH 会话已关闭'
                if stored is not None and not explicit:
                    try:
                        current = store.get_ssh_credentials_metadata(credential_serial)
                        session.ssh_credentials_saved = bool(
                            current.get('saved') and current.get('revision') == credential_revision)
                        if not session.ssh_credentials_saved:
                            session.ssh_credentials_note = (
                                'SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存')
                    except Exception:
                        session.ssh_credentials_saved = False
                        session.ssh_credentials_note = 'SSH 已连接，但服务端凭据存储不可用'
                if actor == 'web':
                    if not credential_serial:
                        session.ssh_credentials_note = '设备尚未识别，SSH 凭据仅用于本次连接'
                    elif not credential_store_available:
                        session.ssh_credentials_saved = False
                        session.ssh_credentials_note = 'SSH 已连接，但服务端凭据存储不可用'
                    elif stored is not None and not explicit:
                        # A normal connection only uses the remembered value;
                        # it must not rewrite a setting changed in another page.
                        pass
                    else:
                        try:
                            # Compare the version read before authentication so
                            # a late connection cannot replace a newer setting.
                            session.ssh_credentials_saved = store.save_ssh_credentials(
                                credential_serial, user, password, connection_id,
                                credential_revision)
                            if not session.ssh_credentials_saved:
                                session.ssh_credentials_note = (
                                    'SSH 已连接，但已保存配置或设备身份已变化，本次凭据未保存')
                        except Exception:
                            # Keep the verified working terminal. Raw storage
                            # errors may contain SQL values, including passwords.
                            session.ssh_credentials_saved = False
                            session.ssh_credentials_note = 'SSH 已连接，但凭据保存失败，请检查服务端存储'
                with grants.lock if grants is not None else nullcontext():
                    if grants is not None:
                        grants.check_actor(actor)
                    with self.sessions_lock:
                        self.ssh_sessions[sid] = session
            return session, ''
        except (TransactionError, RegistryUnavailable):
            if session:
                session.close()
            raise
        except IdentityError as error:
            if session:
                session.close()
            return None, str(error)
        except SSHAuthenticationError:
            raise
        except (OSError, RuntimeError) as e:
            if session:
                session.close()
            return None, safe_error(e)
        finally:
            try:
                if authenticated_transport is not None:
                    authenticated_transport.close()
            finally:
                with registry.lock:
                    registry.pending -= 1

    def get_session(self, sid):
        with self.sessions_lock:
            return self.ssh_sessions.get(sid)

    def list_sessions(self):
        with self.sessions_lock:
            sessions = list(self.ssh_sessions.values())
        return [s.snapshot() for s in sessions]

    def close_session(self, sid):
        with self.sessions_lock:
            session = self.ssh_sessions.pop(sid, None)
        if session:
            session.close()                  # join/wait 不得放在注册表锁内
        return session is not None

    def reap_sessions(self):
        expired = []
        now = time.monotonic()
        with self.sessions_lock:
            for sid, session in list(self.ssh_sessions.items()):
                with session.cv:
                    # Persistent agent PTYs stay until an explicit close.  A
                    # dead persistent session is still removed immediately so
                    # the next agent call can establish a fresh one.
                    if not session.closed and (getattr(session, 'persistent', False)
                                               or not session.is_idle(now, SSH_IDLE)):
                        continue
                    # 判闲置和标记关闭必须原子;不能把刚被用户续用的会话关掉。
                    session.closed = True
                    session._stop.set()
                expired.append(self.ssh_sessions.pop(sid))
        for session in expired:
            session.close()

    def run_ssh_enable(self):
        """一键开 SSH:装了就直接启,没装先装(默认 root/bianbu 登录后执行)。"""
        ok, raw = self._run_cmd(SSH_CMD, timeout=240)
        if not ok:
            return {'ok': False, 'error': raw}
        state = ssh_enable_state(raw)
        good = state in ('active', 'activating')
        self._say('一键开 SSH: sshd=%s' % state)
        return {'ok': good, 'sshd': state,
                'error': '' if good else 'sshd 未能启动: ' + state}

    def archived_output(self, serial):
        board = self.board
        return self.log.archived_output(os.path.join(LOG_ROOT, board.archive_path)) if board and board.serial == serial else []

    def _flash_snapshot(self):
        # A USB observation belongs to a board, even if its UART is offline.
        # A pending UART has no board identity to associate with that observation.
        if not self.serial:
            return {'flash_connected': False, 'flash_mode': '', 'flash_mode_current': '', 'flash_last_seen': 0}
        connected = bool(getattr(self, 'flash_connected', False))
        mode = getattr(self, 'flash_mode', '')
        wiring = getattr(self, 'flash_wiring', {})
        current = (connected and wiring.get('state', 'verified') == 'verified'
                   and not (self.present and wiring.get('connection_id') and wiring['connection_id'] != self.connection_id))
        return {'flash_connected': connected, 'flash_mode': mode, 'flash_mode_current': mode if current else '',
                'flash_last_seen': getattr(self, 'flash_last_seen', 0)}

    def snapshot(self):
        with self.capture_lock:
            capture_events = list(self.capture_events)
        recent = self.log.recent_output()
        sampler = getattr(self.manager, 'board_usage', None)
        usage = sampler.snapshot(self.serial) if sampler and self.serial and self.present else {}
        degraded = {}
        identity_error = self.identity_error
        try:
            profile = self.profile
            owner = self.transactions.ownership()
            settings = self.ssh_settings(profile, strict=True)
        except (TransactionError, RegistryUnavailable) as error:
            if str(error) == '设备探测设置读取失败':
                identity_error = str(error)
            # Display local observations only. Never use fallback settings for a probe.
            profile = self.local_profile
            owner, settings = None, {}
            degraded = {'registry_degraded': True}
        management = getattr(self.manager, 'management_status', {}).get(self.serial)
        management_view = {}
        if management and management.get('provider') == 'redfish':
            management_view['management'] = management
        elif management and management.get('provider') == 'bmc':
            # The controller's observation alone does not make a board allocatable.
            fields = ('provider', 'reachable', 'identity_verified', 'availability', 'checked_at', 'source')
            management_view['management_observation'] = {key: management[key] for key in fields if key in management}
        return {'operation': None if degraded else self.transactions.snapshot(), 'input_owner': owner, **degraded,
                **management_view,
                'profile': profile.name,
                'probe_mode': profile.probe,
                'ssh_settings': settings,
                'serial_settings': asdict(self.serial_settings or profile.serial),
                'settings_pending': self.serial_settings is not None and self.serial_settings != profile.serial,
                'key': self.key, 'serial': self.serial, 'connection_id': self.connection_id, 'dev': self.dev if self.present else '',
                'by_path': self.by_path if self.present else '',
                'last_dev': self.record['last_dev'] if self.record else self.dev,
                'last_path': self.record['last_path'] if self.record else self.by_path,
                'last_seen': self.record['last_seen'] if self.record else self.last_rx,
                'state': ('online' if self.fd is not None and self.present else 'offline')
                         if self.serial or self.controller_role else 'pending',
                'controller': self.controller_role,
                'label': self.label,
                'attachment_label': self.attachment_label if not self.serial else '',
                'hostname': self.hostname, 'alive': self.fd is not None and self.present,
                **self._flash_snapshot(),
                'bytes': self.bytes, 'last_rx': self.last_rx,
                'last_health_check': self.last_health_check, 'capture_started': self.started,
                'serial_health': self.health.snapshot(),
                'capture_events': capture_events,
                'capture_paused': self.capture_paused.is_set(),
                'last_line': recent[-1]['text'][:160] if recent else '',
                'recent_output': recent, 'system_usage': usage,
                'log': os.path.basename(self.logpath or ''),
                'log_error': self.log_error,
                'probes': self.probed, 'fail_count': self.fail_count,
                'rescue_note': self.rescue_note, 'busy': self.probing,
                'identity_error': identity_error, 'reported_serial': self.reported_serial,
                'needs_provisioning': not self.controller_role and bool(self.probe_info.get('needs_provisioning') or not self.serial),
                'info': self.probe_info}
