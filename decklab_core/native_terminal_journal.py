"""Shared terminal persistence provided by the exclusive station registry."""

from collections import deque
from itertools import islice
import threading

from .storage import IdentityError
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError


def terminal_journal(manager):
    store = getattr(manager, 'store', None)
    return store if store is not None else getattr(manager, 'terminal_registry', None)


class NativeTerminalJournal:
    def __init__(self, owner):
        self.owner = owner
        self._capture_pending = deque(maxlen=512)
        self._capture_lock = threading.Lock()
        self._capture_flush_lock = threading.Lock()

    def _request(self, action, *, receipt, mutates=False, **fields):
        try:
            result = self.owner.terminal_journal(action, mutates=mutates, **fields)
        except RegistryUnavailable:
            raise
        except TaskError as error:
            if error.status in (400, 404, 409):
                raise IdentityError(str(error)) from None
            raise
        if not isinstance(result, dict) or set(result) != {receipt}:
            if mutates:
                raise RegistryOutcomeUnknown(None, action)
            raise RegistryUnavailable()
        return result[receipt]

    def _changed(self, action, *, mutates=True, **fields):
        result = self._request(action, receipt='changed', mutates=mutates, **fields)
        if type(result) is not bool:
            if mutates:
                raise RegistryOutcomeUnknown(None, action)
            raise RegistryUnavailable()
        return result

    def open_session(self, sid, serial, actor, title, ip):
        if not self._changed('open', sid=sid, serial=serial, actor=actor, title=title, address=ip):
            raise RegistryOutcomeUnknown(None, 'terminal-open')

    def close_session(self, sid):
        if not self._changed('close', sid=sid):
            raise RegistryOutcomeUnknown(None, 'terminal-close')

    def session_result(self, serial, sid, completed, exit_code, actor=None):
        if type(completed) is not bool or (exit_code is not None and
                (type(exit_code) is not int or not 0 <= exit_code <= 255)):
            raise IdentityError('非法执行结果')
        if completed != (exit_code is not None):
            raise IdentityError('completed 与 exit_code 不一致')
        if not self._changed('result', serial=serial, sid=sid, completed=completed,
                             exit_code=exit_code, actor=actor):
            raise RegistryOutcomeUnknown(None, 'terminal-result')

    def history(self, serial, session_offset, event_offset, limit, kind):
        page = self._request('history', receipt='history', serial=serial, kind=kind or '',
                             session_offset=session_offset, event_offset=event_offset, limit=limit)
        if (not isinstance(page, dict) or set(page) != {'sessions', 'events', 'session_total', 'event_total'}
                or any(not isinstance(page[name], list) or len(page[name]) > limit or
                       any(not isinstance(row, dict) or row.get('serial') != serial for row in page[name])
                       for name in ('sessions', 'events'))
                or any(type(page[name]) is not int or page[name] < 0 for name in ('session_total', 'event_total'))):
            raise RegistryUnavailable()
        return page

    def serial_capture_events(self, serial):
        events = self._request('capture', receipt='capture', serial=serial)
        if not isinstance(events, list) or len(events) > 24:
            raise RegistryUnavailable()
        return events

    def queue_capture_event(self, serial, event):
        # The UART reader does not wait for registry IPC or disk commit.
        with self._capture_lock:
            self._capture_pending.append({'serial': serial, 'event': event})

    def flush_capture_events(self, *, closing=False):
        with self._capture_flush_lock:
            with self._capture_lock:
                limit = len(self._capture_pending) if closing else 32
                batch = list(islice(self._capture_pending, limit))
            if not batch:
                return True
            try:
                confirmed = self._changed('capture-log', capture=batch)
            except RegistryUnavailable:
                return False
            if not confirmed:
                return False
            with self._capture_lock:
                for record in batch:
                    if self._capture_pending and self._capture_pending[0] is record:
                        self._capture_pending.popleft()
            return True

    def event(self, serial, actor, action, detail=''):
        if not self._changed('event', serial=serial, actor=actor, event=action, detail=detail[:2048]):
            raise RegistryOutcomeUnknown(None, 'terminal-event')

    def prepare_session_input(self, serial):
        result = self.owner.terminal_audit('prepare', serial=serial)
        key = result.get('audit_key')
        if set(result) != {'audit_key'} or not isinstance(key, str) or len(key) > 256:
            raise RegistryUnavailable()

        def record(sid, actor, commands):
            self.record_session_input(serial, sid, actor, commands, audit_key=key)

        return record

    def record_session_input(self, serial, sid, actor, commands, *, audit_key=''):
        result = self.owner.terminal_audit('record', serial=serial, sid=sid, actor=actor,
                                           commands=commands, audit_key=audit_key)
        if result != {'audit_key': ''}:
            raise RegistryOutcomeUnknown(None, 'terminal-audit')

    def commands(self, serial, limit=20):
        result = self.owner.terminal_audit('commands', serial=serial, limit=limit)
        rows = result.get('commands')
        if (result.get('audit_key') != '' or not isinstance(rows, list) or len(rows) > limit
                or any(not isinstance(row, dict) or not isinstance(row.get('command'), str)
                       or type(row.get('use_count')) is not int for row in rows)):
            raise RegistryUnavailable()
        return rows

    def connection_identified_as(self, connection_id, serial):
        return self._changed('identified', mutates=False, serial=serial, connection_id=connection_id)

    def get_ssh_credentials(self, serial):
        return self.owner.board_ssh_login(serial)

    def get_ssh_credentials_metadata(self, serial):
        result = self._request('login-metadata', receipt='login', serial=serial)
        if (not isinstance(result, dict) or set(result) != {'user', 'saved', 'revision'}
                or not isinstance(result['user'], str) or type(result['saved']) is not bool
                or type(result['revision']) is not int or result['revision'] < 0):
            raise RegistryUnavailable()
        return result

    def save_ssh_credentials(self, serial, ssh_user, ssh_password, connection_id, expected_revision):
        return self._changed('save-login', serial=serial, ssh_user=ssh_user, ssh_password=ssh_password,
                             connection_id=connection_id, revision=expected_revision)
