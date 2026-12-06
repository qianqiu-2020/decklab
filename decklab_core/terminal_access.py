"""Shared station operations for observing and controlling terminals."""

import base64
from dataclasses import dataclass
import re
import secrets
import time


class InvalidTerminalHandoff(ValueError):
    """The caller did not supply a valid observation of the terminal."""


class TerminalHandoffUnconfirmed(Exception):
    """The collector may have applied the handoff. Read the original session."""


class InvalidTerminalOutput(ValueError):
    """The output packet is invalid or belongs to another capture."""


def adb_recovery_request_id(task_id):
    if not isinstance(task_id, str) or not re.fullmatch(r'[0-9a-f]{24}', task_id):
        raise ValueError('ADB recovery requires the original task ID')
    return 'adb-recovery-' + task_id


@dataclass(frozen=True)
class TerminalWindow:
    mode: str
    limit: int

    def capture(self, buffer, base, offset):
        """Slice an existing buffer while its capture lock is held."""
        head = base + len(buffer)
        start = min(head, max(base, offset))
        if self.mode == 'tail':
            first, end = max(start, head - self.limit), head
        else:
            first, end = start, min(head, start + self.limit)
        data = bytes(buffer[first - base:end - base])
        return data, {'start_off': first, 'off': end, 'head_off': head,
                      'gap': 0 < offset < base, 'truncated_bytes': first - start, 'more': end < head}


def terminal_channel(sid):
    if isinstance(sid, str) and re.fullmatch(r'serial|(?:adb|ssh)[0-9a-f]+', sid):
        return sid if sid == 'serial' else sid[:3]
    return None


def run_shared_command(sid, command, deadline, read, send, *, transport_errors=()):
    """Frame one command in an existing shell and read its receipt from that session."""
    from decklabctl import ClientError, OUTPUT_LIMIT, frame_command, parse_frame

    result = {'sid': sid, 'channel': terminal_channel(sid), 'outcome': 'not-issued'}
    errors = (ClientError, OSError, ValueError, KeyError, TypeError, *transport_errors)
    try:
        nonce = secrets.token_hex(12)
        framed = frame_command(command, nonce)
        head = read(2**63 - 1)
        off = head['off']
        if head.get('alive') is not True or type(off) is not int or not 0 <= off < 2**63 - 1:
            raise InvalidTerminalOutput('终端已断开或输出位置无效')
        result['start_off'] = result['off'] = off
        if time.monotonic() >= deadline:
            raise TimeoutError('等待终端超时，命令未下发')
        result['outcome'] = 'unknown'
        if send(framed).get('ok') is not True:
            raise InvalidTerminalOutput('未收到终端输入回执，请查看原会话')
        captured = bytearray()
        while time.monotonic() < deadline:
            packet = read(off)
            data = base64.b64decode(packet['data_b64'], validate=True)
            if (packet.get('gap') or packet.get('start_off', off) != off
                    or type(packet.get('off')) is not int or packet['off'] != off + len(data)):
                raise InvalidTerminalOutput('命令输出有缺口，请查看原会话')
            off = result['off'] = packet['off']
            captured.extend(data)
            if len(captured) > OUTPUT_LIMIT:
                raise InvalidTerminalOutput('命令输出超过读取上限，请查看原会话')
            code, output = parse_frame(captured, nonce)
            if code is not None:
                return {**result, 'outcome': 'observed', 'exit_code': code, 'stdout': output[:8192],
                        'output_truncated': len(output) > 8192}
            if not packet.get('alive'):
                raise InvalidTerminalOutput('终端已断开，命令结果待核对')
            if not packet.get('more'):
                time.sleep(min(.15, max(0, deadline - time.monotonic())))
        raise TimeoutError('等待命令回显超时，请查看原会话')
    except errors as error:
        return {**result, 'error': str(error) or '无法读取终端，请查看原会话'}


class TerminalAccess:
    """Operate on one attachment using transports already scoped by the caller."""

    def __init__(self, read, write=None, *, actor='', client_id='', transport_errors=()):
        self.read = read
        self.write = write
        self.controller = {'actor': actor, 'client_id': client_id}
        self.transport_errors = (*transport_errors, ValueError)

    def sessions(self):
        return self.read('/api/sessions')

    def output(self, key, sid, offset, limit, *, mode='tail', wait_seconds=0, **caller):
        wait = {'wait_seconds': wait_seconds} if wait_seconds else {}
        packet = self.read('/api/session', sid=sid, off=offset, wait=0, window=mode, max_bytes=limit, **wait, **caller)
        try:
            if packet.get('key') != key or packet.get('sid') != sid:
                raise ValueError
            raw = base64.b64decode(packet['data_b64'], validate=True)
            end = packet['off']
            if type(end) is not int or end < max(offset, len(raw)):
                raise ValueError
            # An older collector returns an unbounded packet. Preserve its cursor
            # semantics when upgrading the Web or Agent process independently.
            if 'head_off' not in packet:
                raw, fields = TerminalWindow(mode, limit).capture(raw, end - len(raw), offset)
                packet.update(fields, data_b64=base64.b64encode(raw).decode('ascii'))
            elif (type(packet['head_off']) is not int or end > packet['head_off']
                  or type(packet['start_off']) is not int or packet['start_off'] != end - len(raw)
                  or len(raw) > limit):
                raise ValueError
        except (KeyError, ValueError, TypeError) as error:
            raise InvalidTerminalOutput('Terminal output is invalid or its capture cursor changed') from error
        packet['data'] = raw.decode('utf-8', 'replace')
        return packet

    def screen(self, key, sid, **caller):
        packet = self.read('/api/session', sid=sid, off=0, screen=1, wait=0, **caller)
        if packet.get('key') != key or packet.get('sid') != sid:
            raise InvalidTerminalOutput('Screen belongs to a different terminal')
        state = packet.get('terminal_state') or {}
        screen = packet.get('terminal_snapshot')
        fields = ('key', 'sid', 'off', 'alive', 'terminal_state', 'terminal_writable', 'input_owner')
        result = {field: packet[field] for field in fields if field in packet}
        result['available'] = bool(state.get('managed') and isinstance(screen, dict))
        if result['available']:
            # The browser replays these fields. Parser adapter state is internal.
            result['terminal_snapshot'] = {field: screen[field] for field in ('data', 'pending', 'geometry')
                                           if field in screen}
        return result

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
