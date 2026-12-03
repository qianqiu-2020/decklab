"""Shared terminal persistence provided by the exclusive station registry."""

from .storage import IdentityError
from .tasks import RegistryOutcomeUnknown, RegistryUnavailable, TaskError


def terminal_journal(manager):
    store = getattr(manager, 'store', None)
    return store if store is not None else getattr(manager, 'terminal_registry', None)


class NativeTerminalJournal:
    def __init__(self, owner):
        self.owner = owner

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

    def event(self, serial, actor, action, detail=''):
        if not self._changed('event', serial=serial, actor=actor, event=action, detail=detail):
            raise RegistryOutcomeUnknown(None, 'terminal-event')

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
