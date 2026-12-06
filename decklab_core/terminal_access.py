"""Shared station operations for observing and handing off terminal input."""

import re


class InvalidTerminalHandoff(ValueError):
    """The caller did not supply a valid observation of the terminal."""


class TerminalHandoffUnconfirmed(Exception):
    """The collector may have applied the handoff. Read the original session."""


def terminal_channel(sid):
    if isinstance(sid, str) and re.fullmatch(r'serial|(?:adb|ssh)[0-9a-f]+', sid):
        return sid if sid == 'serial' else sid[:3]
    return None


class TerminalAccess:
    """Operate on one attachment using transports already scoped by the caller."""

    def __init__(self, read, write=None, *, actor='', client_id='', transport_errors=()):
        self.read = read
        self.write = write
        self.controller = {'actor': actor, 'client_id': client_id}
        self.transport_errors = (*transport_errors, ValueError)

    def sessions(self):
        return self.read('/api/sessions')

    def serial_owner(self):
        return self.read('/api/input-owner', scope='serial').get('input_owner')

    def session(self, sid):
        return next((row for row in self.sessions()['sessions']
                     if row.get('sid') == sid and row.get('alive')), None)

    def _owns(self, state):
        return isinstance(state, dict) and self.controller == {
            'actor': state.get('actor'), 'client_id': state.get('client_id', '')}

    def owned_revision(self, sid, receipt):
        if sid == 'serial':
            owner = receipt.get('input_owner') or {}
            if self._owns(owner) and owner.get('scope') != 'board':
                value = owner.get('id')
                if isinstance(value, str) and re.fullmatch(r'[0-9a-f]{24}', value):
                    return value
        else:
            state = receipt.get('terminal_state') or {}
            revision = state.get('control_revision')
            if self._owns(state.get('controller')) and type(revision) is int and 0 <= revision < 2 ** 53:
                return revision
        return None

    def _recover_claim(self, sid, observed):
        if sid == 'serial':
            receipt = {'input_owner': self.serial_owner()}
            owned = self.owned_revision(sid, receipt)
            # An already-held serial claim can reuse its ID.
            if owned is not None:
                return receipt
        else:
            receipt = self.session(sid) or {}
            owned = self.owned_revision(sid, receipt)
            # The collector advances revisions by one when changing controller.
            if owned in (observed, observed + 1):
                return {'sid': sid, 'terminal_state': receipt['terminal_state'], 'terminal_writable': True}
        return None

    def handoff(self, sid, action, observed):
        channel = terminal_channel(sid)
        if not channel or action not in ('claim', 'release'):
            raise InvalidTerminalHandoff('Specify a listed terminal and a claim or release action')
        if channel == 'serial':
            if not isinstance(observed, str) or not re.fullmatch(r'(?:[0-9a-f]{24})?', observed):
                raise InvalidTerminalHandoff('Use the observed serial input owner ID, or an empty string if unowned')
            if action == 'release' and not observed:
                raise InvalidTerminalHandoff('An observed serial input owner ID is required to release input')
            route = '/api/input-claim' if action == 'claim' else '/api/input-release'
            payload = ({'takeover': bool(observed), 'expected_owner': observed} if action == 'claim'
                       else {'id': observed})
        else:
            if type(observed) is not int or not 0 <= observed < 2 ** 53:
                raise InvalidTerminalHandoff('Use the observed terminal control revision')
            route = '/api/session-takeover' if action == 'claim' else '/api/session-release'
            payload = {'sid': sid, 'control_revision': observed}
        try:
            return self.write(route, **payload)
        except self.transport_errors as error:
            status = getattr(error, 'status', None)
            if status is not None and status < 500 and status != 408:
                raise
            if action == 'claim':
                try:
                    recovered = self._recover_claim(sid, observed)
                except (*self.transport_errors, KeyError):
                    recovered = None
                if recovered is not None:
                    return {'ok': True, **recovered, 'confirmation': 'observed'}
            raise TerminalHandoffUnconfirmed(sid) from error
