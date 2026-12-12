"""Shared SSH stream, lifecycle, logging and audit; adapters own only IO."""
import codecs
from contextlib import contextmanager, ExitStack
import os
import threading
import time

from .config import ANSI, DATE_FMT, SCROLLBACK
from .terminal_backend import SharedTerminal


class SSHAuthenticationError(RuntimeError):
    """Authentication was rejected; credentials never belong in error metadata."""
    def __init__(self, user, *, needs_credentials=False):
        self.user = user
        self.code = 'ssh-credentials-required' if needs_credentials else 'ssh-authentication-failed'
        super().__init__('请填写该系统的 SSH 用户和密码' if needs_credentials else 'SSH 认证失败，请填写 SSH 用户和密码后重试')


class SSHTargetUnidentified(RuntimeError):
    def __init__(self):
        super().__init__('SSH 连接需要核实串口身份和 IP，请在设备菜单中识别或核对板卡')


def ssh_address(info):
    for row in info.get('ips') or []:
        interface, _, cidr = row.partition(' ')
        if cidr and interface != 'docker0' and not cidr.startswith(('172.17.', '127.')):
            return cidr.split('/')[0]
    return None


def valid_ssh_user(value):
    return (isinstance(value, str) and 0 < len(value) <= 128 and value.isprintable()
            and not value.startswith('-') and '@' not in value
            and not any(char.isspace() for char in value))


def valid_ssh_password(value):
    return (isinstance(value, str) and len(value) <= 4096
            and not any(char in value for char in '\r\n\x00'))


def open_ssh_terminal(manager, device, payload, actor, *, on_stage=None, recovery_boot=None, identify_task=None, collaborator=None):
    from .results import response
    from .tasks import RegistryUnavailable
    user = payload.get('ssh_user')
    password = payload.get('ssh_password')
    if user is not None and not valid_ssh_user(user):
        return response(400, {'ok': False, 'error': 'ssh_user must be an unambiguous login name of at most 128 characters'})
    if password is not None and not valid_ssh_password(password):
        return response(400, {'ok': False, 'error': 'ssh_password must be a single-line string of at most 4096 characters'})
    options = {'on_stage': on_stage} if on_stage is not None else {}
    if identify_task is not None:
        options['identify_task'] = identify_task
    title = 'SSH · ' + collaborator['name'] if collaborator else str(payload.get('title') or '')[:2048]
    try:
        session, err = device.ssh_connect(actor=actor, title=title,
                                          ssh_user=user, ssh_password=password, **options)
    except SSHAuthenticationError as error:
        return response(502, {'ok': False, 'code': error.code, 'ssh_user': error.user, 'error': str(error)})
    except SSHTargetUnidentified as error:
        return response(409, {'ok': False, 'code': 'ssh-target-not-identified', 'error': str(error)})
    except RegistryUnavailable:
        return response(503, {'ok': False, 'code': 'registry-unavailable', 'error': '终端会话登记未确认'})
    if not session:
        return response(502, {'ok': False, 'error': err})
    if collaborator:
        session.collaborator = collaborator
    note = getattr(session, 'ssh_credentials_note', '')
    return response(200, {'ok': True, 'sid': session.sid, 'ip': session.ip,
                          'persistent': bool(getattr(session, 'persistent', False)),
                          'auto_configured': bool(getattr(session, 'auto_configured', False)),
                          'ssh_credentials_saved': getattr(session, 'ssh_credentials_saved', False) is True,
                          'ssh_credentials_note': note if isinstance(note, str) else '',
                          'device_key': device.key, 'serial': device.serial,
                          **({'collaborator':collaborator} if collaborator else {})})


class SessionBase:
    kind = 'ssh'
    transport_errors = (OSError, RuntimeError)
    join_timeout = None

    def __init__(self, sid, ip, label, logdir, user=None, password=None):
        self.sid, self.ip, self.label = sid, ip, label
        self.user = user or os.environ.get('DECKLAB_SSH_USER', 'root')
        self.password = password if password is not None else os.environ.get('DECKLAB_SSH_PASSWORD', 'bianbu')
        self.actor, self.title, self.persistent, self.store = 'web', '', False, None
        self.collaborator = None
        self.archive_close_confirmed = None
        self.agent_grants = None
        self.buf, self.base = bytearray(), 0
        self.cv = threading.Condition()
        self.write_lock = threading.Lock()
        self._lifecycle_lock = threading.Lock()
        self._finish_lock = threading.Lock()
        self._log_lock = threading.RLock()
        self._stop, self._disposed = threading.Event(), threading.Event()
        self._thread, self._started_once, self.closed = None, False, False
        self.fd = None
        self.started, self.last_touch = time.time(), time.monotonic()
        self.cols, self.rows = 120, 32
        self.terminal = SharedTerminal(self.kind, self.cols, self.rows)
        self.takeovers = set()
        self.transport_error = ''
        self._logdir, self._logday = logdir, time.strftime(DATE_FMT)
        self.logf, self.logpath, self.log_error = None, None, ''
        self._log_retry_after = 0.0
        self._log_decoder = codecs.getincrementaldecoder('utf-8')('replace')
        self._log_pending, self._log_finished = '', False
        self._open_log(logdir)

    def _diagnostic(self, error):
        """Redact exception diagnostics without changing ordinary terminal data."""
        text = str(error)
        password = self.password
        return text.replace(password, '<redacted>') if password else text

    def _open_log(self, logdir):
        try:
            os.makedirs(logdir, exist_ok=True)
            day = time.strftime(DATE_FMT)
            # A move can disambiguate a collision with an older session.
            if self.logpath and self._logday == day and os.path.dirname(self.logpath) == os.fspath(logdir):
                path = self.logpath
            else:
                path = os.path.join(logdir, '%s-%s-%s.log' % (self.kind, self.sid, day))
            self.logf = open(path, 'a', encoding='utf-8', buffering=1)
            self.logpath, self._logday, self.log_error = path, day, ''
        except OSError as error:
            self.logf = None
            self.log_error = self._diagnostic(error)
            self._log_retry_after = time.monotonic() + 5

    def _release_log_handle(self):
        if self.logf:
            try:
                self.logf.close()
            except OSError as error:
                self.log_error = self._diagnostic(error)
            self.logf = None

    def _log(self, data, final=False):
        with self._log_lock:
            if not self.logf and not self._log_finished and time.monotonic() >= self._log_retry_after:
                self._open_log(self._logdir)
            if self.logf and not self._log_finished and self._logday != time.strftime(DATE_FMT):
                self._release_log_handle()
                self._open_log(self._logdir)
            if not self.logf or self._log_finished:
                return
            self._log_pending += self._log_decoder.decode(data, final=final)
            self._log_finished = final
            lines = self._log_pending.split('\n')
            self._log_pending = lines.pop()
            if final or len(self._log_pending) > 16384:
                lines.append(self._log_pending)
                self._log_pending = ''
            stamp = time.strftime('%Y-%m-%d %H:%M:%S')
            try:
                for raw in lines:
                    line = ANSI.sub('', raw.rstrip('\r').split('\r')[-1]).rstrip()
                    if line:
                        self.logf.write('%s  %s\n' % (stamp, line))
                self.log_error = ''
            except OSError as error:
                self.log_error = self._diagnostic(error)
                self._release_log_handle()
                self._log_retry_after = time.monotonic() + 5

    def _close_log(self):
        self._log(b'', final=True)
        with self._log_lock:
            self._log_finished = True
            self._release_log_handle()

    def _append(self, data, live=True):
        chunk = data if isinstance(data, bytes) else data.encode('utf-8', 'replace')
        self._log(chunk)
        with self.cv:
            self.buf += chunk
            if len(self.buf) > SCROLLBACK:
                drop = len(self.buf) - SCROLLBACK
                del self.buf[:drop]
                self.base += drop
            replies = self.terminal.feed(chunk, self.base + len(self.buf), live=live)
            self.cv.notify_all()
        for reply in replies:
            from contextlib import nullcontext
            from .board_maintenance import maintenance_for
            from .transactions import TransactionError
            device = getattr(self, '_board_device', None)
            maintenance = maintenance_for(getattr(device, 'manager', None))
            try:
                with maintenance.operation(device.serial, allow_parallel=True) if maintenance else nullcontext():
                    self.write(reply)
            except TransactionError:
                # A background parser has no caller's execution proof. Keep
                # observing output without injecting replies into a held board.
                pass

    def ensure(self):
        with self._lifecycle_lock:
            if not self._actor_allowed():
                return False
            with self.cv:
                if self.closed or self._started_once:
                    return self.fd is not None and not self.closed
                self._started_once = True
            try:
                fd = self._open_transport()
                with self.cv:
                    self.fd = fd
                    self.last_touch = time.monotonic()
                if not self._actor_allowed():
                    self._finish()
                    return False
                self._append('\r\n*** 已建立 %s 会话 %s@%s (%dx%d) ***\r\n'
                             % (self.kind.upper(), self.user, self.ip, self.cols, self.rows), live=False)
                self._thread = threading.Thread(target=self._reader, args=(fd,), daemon=True)
                self._thread.start()
                return True
            except self.transport_errors as error:
                self.transport_error = self._diagnostic(error)
                self._append('\r\n*** 建立 %s 会话失败: %s ***\r\n' % (self.kind.upper(), self.transport_error), live=False)
                self._thread = None
                self._finish()
                return False

    def _reader(self, fd):
        try:
            while not self._stop.is_set():
                try:
                    data = self._receive(fd)
                except (BlockingIOError, InterruptedError, TimeoutError):
                    continue
                except self.transport_errors as error:
                    self.transport_error = self._diagnostic(error)
                    break
                if data is None:
                    continue
                if not data:
                    break
                self._append(data)
        finally:
            try:
                self._append('\r\n*** %s 会话已结束 ***\r\n' % self.kind.upper(), live=False)
            except self.transport_errors as error:
                self.transport_error = self._diagnostic(error)
            finally:
                self._finish()

    def _finish(self):
        with self._finish_lock:
            if self._disposed.is_set():
                return
            self._stop.set()
            try:
                with self.write_lock:
                    with self.cv:
                        self.closed = True
                        fd, self.fd = self.fd, None
                        self.cv.notify_all()
                    self._dispose_transport(fd)
            except self.transport_errors as error:
                self.transport_error = self._diagnostic(error)
            finally:
                self._close_log()
                self.terminal.close()
                try:
                    if self.store:
                        from .tasks import RegistryUnavailable
                        try:
                            self.store.close_session(self.sid)
                        except RegistryUnavailable:
                            self.archive_close_confirmed = False
                        else:
                            self.archive_close_confirmed = True
                finally:
                    self._disposed.set()

    def close(self):
        with self._lifecycle_lock:
            if self._disposed.is_set():
                return
            with self.cv:
                self.closed = True
                self.cv.notify_all()
            self._stop.set()
            self.append_marker('*** 会话已关闭 ***')
            try:
                self._interrupt_transport()
            except self.transport_errors as error:
                self.transport_error = self._diagnostic(error)
            if self._thread is not None:
                self._thread.join(timeout=self.join_timeout)
            self._finish()

    def read(self, off, wait=15.0, *, window=None):
        if off <= 0:
            wait = 0
        deadline = time.monotonic() + wait
        with self.cv:
            self.last_touch = time.monotonic()
            while (not self.closed and self.fd is not None and off >= self.base + len(self.buf)
                   and (remaining := deadline - time.monotonic()) > 0):
                self.cv.wait(min(1.0, remaining))
            if window is not None:
                data, offsets = window.capture(self.buf, self.base, off)
                return offsets, data, self.fd is not None and not self.closed
            start = max(off - self.base, 0) if off > self.base else 0
            return self.base + len(self.buf), bytes(self.buf[start:]), self.fd is not None and not self.closed

    def write(self, text, actor=None, client_id=''):
        with self.write_lock:
            if not self._actor_allowed(actor):
                return False
            if actor is not None and not self.terminal.control(actor, client_id):
                return False
            with self.cv:
                if self.closed or self.fd is None:
                    return False
                self.last_touch = time.monotonic()
                fd = self.fd
            try:
                self._send(fd, text.encode('utf-8', 'replace'))
                return True
            except self.transport_errors as error:
                self.transport_error = self._diagnostic(error)
                return False

    def resize(self, cols, rows, actor=None, client_id=''):
        if cols < 20 or rows < 5 or cols > 500 or rows > 200:
            return False
        with self.write_lock:
            if not self._actor_allowed(actor):
                return False
            if actor is not None and not self.terminal.control(actor, client_id):
                return False
            with self.cv:
                if self.closed or self.fd is None:
                    return False
                previous = self.cols, self.rows
                self.cols, self.rows = cols, rows
                self.last_touch = time.monotonic()
                fd = self.fd
                try:
                    # Publish the grid before a SIGWINCH-triggered repaint can
                    # enter the parser. Readers publish under this same lock.
                    self._resize(fd)
                    self.terminal.resize(cols, rows)
                    self.cv.notify_all()
                    return True
                except self.transport_errors as error:
                    self.transport_error = self._diagnostic(error)
                    self.cols, self.rows = previous
                    return False

    def is_idle(self, now, ttl):
        with self.cv:
            return self.closed or now - self.last_touch >= ttl

    def append_marker(self, text):
        self._append('\r\n%s\r\n' % text, live=False)

    def snapshot(self):
        with self.cv:
            snapshot = {'sid': self.sid, 'kind': self.kind, 'ip': self.ip,
                    'actor': self.actor, 'title': self.title, 'persistent': self.persistent,
                    'log_error': self.log_error, 'transport_error': self.transport_error,
                    'alive': self.fd is not None and not self.closed,
                    'started': self.started, 'bytes': len(self.buf),
                    'terminal_state': self.terminal.metadata()}
            if getattr(self, 'share_creator', ''):
                snapshot['share_creator'] = self.share_creator
            if self.collaborator:
                snapshot['collaborator'] = self.collaborator
            return snapshot

    def takeover(self, actor, client_id, revision=None):
        with self.write_lock:
            if self.closed or not self._actor_allowed(actor):
                return False
            if not self.terminal.control(actor, client_id, takeover=True, revision=revision):
                return False
            self.takeovers.add(actor)
            with self.cv:
                self.cv.notify_all()
            return True

    def begin_close(self, actor, client_id):
        with self.write_lock:
            if self.closed or not self._actor_allowed(actor) or not self.terminal.control(actor, client_id):
                return False
            self.closed = True
            return True

    def release_control(self, actor, client_id, revision):
        with self.write_lock:
            if self.closed or not self._actor_allowed(actor) or not self.terminal.release_control(
                    actor, client_id, revision):
                return False
            self.takeovers.discard(actor)
            returned = self.terminal.controller
            if returned and returned['actor'] != self.actor:
                self.takeovers.add(returned['actor'])
            with self.cv:
                self.cv.notify_all()
            return True

    def _actor_allowed(self, actor=None):
        grants = getattr(self, 'agent_grants', None)
        if grants is None:
            return True
        from .agent_grants import GrantRevoked
        try:
            grants.check_actor(self.actor)
            if actor is not None:
                grants.check_actor(actor)
            return True
        except GrantRevoked:
            return False

    def revoke_actor(self, actor):
        """Remove a revoked takeover without closing another user's shell."""
        with self.write_lock:
            self.takeovers.discard(actor)
            with self.terminal.lock:
                previous = self.terminal.return_controller
                if previous and previous['actor'] == actor:
                    self.terminal.return_controller = previous = None
                    self.terminal.control_revision += 1
                owner = self.terminal.controller
                if owner is not None and owner.get('actor') == actor:
                    self.terminal.controller, self.terminal.return_controller = previous, None
                    self.terminal.control_revision += 1
            with self.cv:
                self.cv.notify_all()

    def _open_transport(self):
        raise NotImplementedError

    def _receive(self, fd):
        raise NotImplementedError

    def _send(self, fd, data):
        raise NotImplementedError

    def _resize(self, fd):
        raise NotImplementedError

    def _dispose_transport(self, fd):
        raise NotImplementedError

    def _interrupt_transport(self):
        pass


class ArchiveRelocation:
    def __init__(self):
        self.committed = False

    def commit(self, staged=()):
        self.paths = dict(staged)
        self.committed = True


@contextmanager
def relocate_session_logs(sessions, destination):
    """Pause handles while archives move, preserving partial UTF-8 and lines.

    Caller marks commit immediately after its registry transaction succeeds.
    Before commit, any exception resumes the original directory. Afterwards,
    even cleanup failure resumes the committed destination.
    """
    sessions = sorted({id(s): s for s in sessions if isinstance(s, SessionBase)
                       and os.path.abspath(s._logdir) != os.path.abspath(destination)}.values(),
                      key=lambda session: (session.sid, id(session)))
    relocation = ArchiveRelocation()
    with ExitStack() as stack:
        for session in sessions:
            stack.enter_context(session._log_lock)
        originals = [(session, session._logdir) for session in sessions]
        for session, _ in originals:
            session._release_log_handle()
        try:
            yield relocation
        finally:
            for session, original in originals:
                session._logdir = destination if relocation.committed else original
                if relocation.committed:
                    session.logpath = relocation.paths.get(session.logpath, session.logpath)
                session._log_retry_after = 0
                if not session._log_finished:
                    session._open_log(session._logdir)
