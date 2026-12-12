"""Board control providers, independent of UART and flashing transports.

Providers bind to administrator-configured targets. A mutating request is sent
once; an absent/invalid receipt is an unknown outcome, never a retry signal.
"""
from dataclasses import dataclass
from hashlib import sha256
import json
import os
import re
import ssl
import stat
import time
from typing import Protocol
from urllib.parse import quote, urlsplit
from urllib.request import Request, build_opener, HTTPRedirectHandler, HTTPSHandler, ProxyHandler

from .bmc_native import bmc_session, observe_bmc
from .identity import usable_serial
from .profiles import _unique_object
from .external_control import external_actions
from .redfish import redfish_actions
from .serial_relay import relay_actions
from .tasks import TaskError, TaskCancelled
from .transactions import TransactionError


CONTROL_ACTIONS = ('power-on', 'power-off', 'reset', 'enter-download')
MAX_RESPONSE = 1024 * 1024


class BoundControl(Protocol):
    def run(self, check, cleanup_failed=None, outcome=None): ...


class ControlAction(Protocol):
    provider: str
    timeout: int
    allow_agent: bool
    exclusive_serial: bool

    def bind(self, device) -> BoundControl: ...


def record_control_outcome(context, value, receipt):
    if value == 'issued':
        context.issued()
        context.stage('sending-board-control')
        return
    if value == 'acknowledged':
        # The control journal accepts the confirmation and its receipt in one transition.
        receipt['acknowledged'] = True
        context.store.update(context.id, outcome=value, result={'control': receipt, 'control_result': value})
        context.stage('board-controller-acknowledged')
        return
    context.mark_outcome(value)


class _NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, request, fp, code, message, headers, new_url):
        return None


def _credentials(path):
    """Read only a bounded private file, without putting secrets in errors."""
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0))
        with os.fdopen(fd, 'rb') as source:
            info = os.fstat(source.fileno())
            if (not stat.S_ISREG(info.st_mode) or info.st_size > 4096
                    or (os.name == 'posix' and info.st_mode & 0o077)):
                raise ValueError()
            value = json.loads(source.read(4097).decode('utf-8-sig'), object_pairs_hook=_unique_object)
        if (not isinstance(value, dict) or set(value) != {'username', 'password'}
                or any(not isinstance(v, str) or not v or len(v.encode()) > 2048 for v in value.values())):
            raise ValueError()
        return value
    except (OSError, ValueError, UnicodeError):
        raise TaskError('BMC credentials require a private JSON file containing username and password', 503) from None


@dataclass(frozen=True)
class BmcTarget:
    """SpacemiT BMC HTTP provider; credentials and tokens stay server-side."""
    origin: str
    board: str
    module_index: int
    usb_port: str
    credentials_file: str
    timeout: int
    ca_file: str
    expected_serial: str
    provider = 'bmc'

    @property
    def resource_id(self):
        address = json.dumps([self.origin.lower(), self.board, self.module_index, self.usb_port]).encode()
        return 'bmc:' + sha256(address).hexdigest()

    def inspect(self, check):
        deadline = time.monotonic() + min(5, self.timeout)

        def check_time():
            check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError()
            return remaining

        try:
            check()
            status = observe_bmc(self, _credentials(self.credentials_file), check_time)
        except (OSError, ValueError):
            raise TaskError('BMC observation failed', 502) from None
        if self.expected_serial:
            status['source'] = 'bmc-inventory'
        return {'provider': self.provider, **status, 'checked_at': time.time()}


@dataclass(frozen=True)
class BmcAction(BmcTarget):
    action: str
    allow_agent: bool
    exclusive_serial = False

    def bind(self, device):
        # This provider never opens a serial device or depends on its COM/tty.
        return self

    def _legacy(self, credentials, check_time, issue):
        tls = ssl.create_default_context(cafile=self.ca_file or None)
        opener = build_opener(ProxyHandler({}), _NoRedirect(), HTTPSHandler(context=tls))

        def request(path, value=None, token=None, mutation=False):
            remaining = check_time()
            headers = {'Accept': 'application/json'}
            if token:
                headers['Authorization'] = 'Bearer ' + token
            body = None
            if value is not None:
                headers['Content-Type'] = 'application/json'
                body = json.dumps(value).encode()
            if mutation:
                issue()
            with opener.open(Request(self.origin + path, data=body, headers=headers),
                             timeout=min(5, remaining)) as response:
                if response.status != 200:
                    raise ValueError()
                raw = bytearray()
                while len(raw) <= MAX_RESPONSE:
                    check_time()
                    chunk = response.read1(min(65536, MAX_RESPONSE + 1 - len(raw)))
                    if not chunk:
                        break
                    raw.extend(chunk)
            check_time()
            if len(raw) > MAX_RESPONSE:
                raise ValueError()
            result = json.loads(raw, object_pairs_hook=_unique_object)
            if not isinstance(result, dict) or type(result.get('code')) is not int or result['code'] != 0:
                raise ValueError()
            return result.get('data')

        login = request('/api/v1/login', credentials)
        token = login.get('access_token') if isinstance(login, dict) else None
        if not isinstance(token, str) or not token or len(token) > 16384 or any(c in token for c in '\r\n'):
            raise ValueError()
        board = quote(self.board, safe='')
        identity = request('/api/v1/devices/name/' + board, token=token)
        if (not isinstance(identity, dict) or identity.get('name') != self.board
                or type(identity.get('module_index')) is not int
                or identity['module_index'] != self.module_index
                or identity.get('adb_port') != 'usb:' + self.usb_port):
            raise TaskError('BMC board mapping changed; no control request sent', 409)
        prefix = '/api/v1/openbmc/devices/' + board
        if self.action == 'enter-download':
            request(prefix + '/firmware-update', {}, token, mutation=True)
        else:
            reset_type = {'reset': 'ForceRestart', 'power-on': 'PowerOn', 'power-off': 'PowerOff'}[self.action]
            request(prefix + '/reset', {'reset_type': reset_type}, token, mutation=True)

    def run(self, check, cleanup_failed=None, outcome=None):
        started = time.monotonic()
        deadline = started + self.timeout
        sent = False

        def check_time():
            check()
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise TimeoutError()
            return remaining

        def issue():
            nonlocal sent
            check_time()
            # A network exception after this point cannot prove the command was skipped.
            if outcome is not None:
                outcome('issued')
            sent = True

        try:
            check_time()
            credentials = _credentials(self.credentials_file)
            with bmc_session(self, credentials, check_time) as native:
                if native is None:
                    self._legacy(credentials, check_time, issue)
                else:
                    issue()
                    native.execute()
            if outcome is not None:
                outcome('acknowledged')
            return {'provider': self.provider, 'control_result': 'acknowledged',
                    'duration_ms': round((time.monotonic() - started) * 1000)}
        except Exception as error:
            if sent:
                if outcome is not None:
                    outcome('unknown')
                message = 'BMC control outcome unknown; inspect the original task and board before another action'
                if isinstance(error, TaskCancelled) or isinstance(error, TransactionError) and error.code == 'cancelled':
                    raise TaskCancelled(message) from None
                raise TaskError(message, error.status if isinstance(error, TaskError) else 502) from None
            if isinstance(error, (TaskCancelled, TransactionError)):
                raise
            if isinstance(error, TaskError):
                raise
            # Never include upstream response bodies, URLs, headers or tokens.
            raise TaskError('BMC control preflight failed; no control request sent', 502) from None


def bmc_control(value, serial=''):
    allowed = {'provider', 'url', 'board', 'module_index', 'usb_port', 'credentials_file',
               'actions', 'timeout', 'allow_agent', 'ca_file', 'observe_only'}
    if not isinstance(value, dict) or set(value) - allowed or value.get('provider') != 'bmc':
        raise ValueError('invalid BMC control configuration')
    origin = value.get('url')
    try:
        parts = urlsplit(origin) if isinstance(origin, str) else None
        valid = (parts and parts.scheme in ('http', 'https') and parts.hostname
                 and parts.port != 0 and not parts.username and not parts.password
                 and parts.path in ('', '/') and not parts.query and not parts.fragment
                 and len(origin) <= 2048 and not any(c.isspace() or ord(c) < 32 for c in origin))
    except ValueError:
        valid = False
    board, module, usb = value.get('board'), value.get('module_index'), value.get('usb_port')
    credentials, ca = value.get('credentials_file'), value.get('ca_file', '')
    observe_only = value.get('observe_only', False)
    actions = value.get('actions', [] if observe_only else None)
    timeout, agent = value.get('timeout', 30), value.get('allow_agent', False)
    if (not valid or not isinstance(board, str) or not re.fullmatch(r'[A-Za-z0-9_-]{1,100}', board)
            or type(module) is not int or not 0 <= module <= 65535
            or not isinstance(usb, str) or not re.fullmatch(r'[1-9][0-9]*-[1-9][0-9]*(?:\.[1-9][0-9]*)*', usb)
            or not isinstance(credentials, str) or not os.path.isabs(credentials) or '\x00' in credentials
            or not isinstance(ca, str) or ca and (not os.path.isabs(ca) or '\x00' in ca)
            or not isinstance(actions, list) or any(a not in CONTROL_ACTIONS for a in actions)
            or len(set(actions)) != len(actions)
            or type(timeout) is not int or not 1 <= timeout <= 3600 or type(agent) is not bool
            or type(observe_only) is not bool or observe_only == bool(actions)):
        raise ValueError('BMC configuration requires a fixed URL, board mapping, private credentials file and explicit access')
    if observe_only and (agent or not usable_serial(serial) or serial != serial.strip()):
        raise ValueError('BMC observation-only registration requires the expected board serial and no agent actions')
    target_args = (origin.rstrip('/'), board, module, usb, credentials, timeout, ca, serial if observe_only else '')
    return {action: BmcAction(*target_args, action, agent) for action in actions}, BmcTarget(*target_args)


def bmc_actions(value):
    return bmc_control(value)[0]


# New integrations implement bind(device) -> run(check, cleanup_failed), keeping
# task ownership, authorization, cancellation and audit in HardwareOperation.
CONTROL_PROVIDERS = {'bmc': bmc_actions, 'redfish': redfish_actions, 'serial-relay': relay_actions,
                     'external': external_actions}


def control_actions(value):
    provider = value.get('provider') if isinstance(value, dict) else None
    factory = CONTROL_PROVIDERS.get(provider) if isinstance(provider, str) else None
    if factory is None:
        raise ValueError('unsupported board control provider')
    return factory(value)
