#!/usr/bin/env python3
"""Agent-facing client for decklab; never opens a serial port locally."""
import argparse
import base64
import binascii
import http.client
import json
import math
import os
import re
import secrets
import shlex
import sys
import tempfile
import hashlib
from dataclasses import dataclass
from enum import Enum
from pathlib import Path
import time
from urllib.error import HTTPError, URLError
from urllib.parse import urlencode, urlsplit
from urllib.request import Request, urlopen


DEFAULT_URL = 'http://127.0.0.1:8898'
OUTPUT_LIMIT = 1024 * 1024
ANSI = re.compile(r'\x1b\[[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)')


def environment_setting(name, default=None):
    return os.environ.get(name, os.environ.get(name.replace('DECKLAB_', 'SERIALD_', 1), default))


class ClientError(Exception):
    def __init__(self, message, status=None, code=None, blocking_task_id=None, *, failure=None):
        super().__init__(message)
        self.status = status
        self.code = code
        self.blocking_task_id = blocking_task_id
        self.failure = failure if isinstance(failure, dict) else {}


class SubmissionUnconfirmed(ClientError):
    """A write may have been accepted; callers must query, never invent a new ID."""
    def __init__(self, request_id, error, task_id=None):
        super().__init__('Request %s is unconfirmed: %s; query the original request before any new submission'
                         % (request_id, error), code='submission-unconfirmed')
        self.request_id = request_id
        self.task_id = task_id
        self.outcome = 'unknown'


class TaskOutcome(str, Enum):
    NOT_ISSUED = 'not-issued'
    ISSUED = 'issued'
    ACKNOWLEDGED = 'acknowledged'
    OBSERVED = 'observed'
    VERIFIED = 'verified'
    UNKNOWN = 'unknown'


@dataclass(frozen=True)
class TaskReceipt:
    """Lifecycle and physical outcome are independent; neither implies test acceptance."""
    task_id: str
    request_id: str
    state: str
    outcome: TaskOutcome
    cancel_requested: bool

    @classmethod
    def from_response(cls, response, request_id=None):
        task = response.get('task') if isinstance(response, dict) else None
        if (not isinstance(task, dict) or not isinstance(task.get('id'), str) or not task['id']
                or task.get('state') not in ('queued', 'running', 'completed', 'failed', 'cancelled', 'interrupted')
                or not isinstance(task.get('request_id'), str)
                or request_id is not None and task['request_id'] != request_id
                or type(task.get('cancel_requested', False)) is not bool):
            raise ClientError('Invalid task receipt or request identity', code='invalid-task-receipt')
        try:
            outcome = TaskOutcome(task.get('outcome'))
        except (ValueError, TypeError):
            # Additive protocol revisions may name a new result. It is never a
            # reason to assume non-execution or verified content.
            outcome = TaskOutcome.UNKNOWN
        return cls(task['id'], task['request_id'], task['state'], outcome, task.get('cancel_requested', False))


def validate_request_id(value):
    if not isinstance(value, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', value):
        raise ClientError('request_id must contain 8–100 ASCII letters, digits, underscores or hyphens')
    return value


PORT_SELECTOR = re.compile(r'(?i)^port:(.*)$', re.S)
# Windows COM names drift when the adapter enumerates again, so they are not
# stable enough to address a physical port. Keep this check local so this
# single-file client never imports the station's port-alias module.
COM_NAME = re.compile(r'(?i)^COM[1-9][0-9]{0,7}$')


def port_selector_alias(selector):
    """Return the alias after a case-insensitive port: prefix, else None."""
    if not isinstance(selector, str):
        return None
    match = PORT_SELECTOR.match(selector)
    return match.group(1).strip() if match else None


def port_alias_matches(row, alias):
    """A live attachment can be addressed by the alias currently shown on it."""
    return (isinstance(row, dict) and bool(alias) and row.get('alive') is True
            and bool(row.get('by_path')) and isinstance(row.get('port_alias'), str)
            and row['port_alias'].casefold() == alias.casefold())


def port_addressable(row):
    """Old collectors omit port_addressable; fall back to the COM-name rule."""
    return (row.get('port_addressable') is not False
            and not COM_NAME.match(row.get('by_path') or ''))


def with_resolved_devices(result, clients):
    """Add the port resolution receipts to a CLI reply without replacing fields."""
    selections = [client.port_selection for client in clients
                  if isinstance(getattr(client, 'port_selection', None), dict)]
    if not isinstance(result, dict) or not selections:
        return result
    result = dict(result)
    if len(selections) == 1:
        result.setdefault('resolved_device', selections[0])
    else:
        result.setdefault('resolved_devices', selections)
    return result


class Client:
    def __init__(self, url, timeout=180, token=''):
        parsed = urlsplit(url)
        if (parsed.scheme not in ('http', 'https') or not parsed.netloc
                or parsed.query or parsed.fragment or parsed.username or parsed.password):
            raise ClientError('URL must be an http(s) service URL without credentials/query/fragment')
        self.url = url.rstrip('/')
        self.timeout = timeout
        self.response_status = None
        self.opener = None
        self.key = None
        self.serial = None
        self.connection_id = None
        self.actor = environment_setting('DECKLAB_ACTOR', 'agent')
        self.ssh_user = None
        self.ssh_password = None
        self.token = token
        self.client_id = ''
        self.execution_lease = None
        self.platform_device_id = None
        self.contract = None
        self.port_selection = None

    def request(self, route, payload=None, query=None, timeout=None, *, exact_payload=False):
        board_scoped = route.startswith('/api/desktop/') or route in ('/api/input-owner', '/api/input-renew',
                                '/api/flash-capabilities', '/api/flash-plan', '/api/flash-selection',
                                '/api/flash-recovery', '/api/flash-events') or (
            route == '/api/input-release' and isinstance(payload, dict) and payload.get('scope') == 'board') or (
            route == '/api/task-start' and isinstance(payload, dict) and payload.get('kind') in ('flash', 'nor-backup'))
        if payload is not None and not exact_payload:
            payload = dict(payload, actor=self.actor)
            if self.execution_lease and route not in ('/api/input-claim', '/api/input-renew', '/api/input-release',
                                                      '/api/agent-revoke'):
                payload.setdefault('execution_lease', dict(self.execution_lease))
            if self.serial and payload.get('key') and route != '/api/task-cancel':
                payload['serial'] = self.serial
            if self.connection_id and payload.get('key') and route != '/api/task-cancel' and not board_scoped:
                payload.setdefault('connection_id', self.connection_id)
        if query and self.serial and query.get('key') and route not in ('/api/tasks', '/api/task'):
            query = dict(query, serial=self.serial)
        if query and self.connection_id and query.get('key') and route not in ('/api/tasks', '/api/task') and not board_scoped:
            query = dict(query, connection_id=self.connection_id)
        url = self.url + route
        if query:
            url += '?' + urlencode(query)
        data = None if payload is None else json.dumps(payload, ensure_ascii=route != '/api/desktop/clipboard').encode('utf-8')
        body_limit = 2 * 1024 ** 2 if route == '/api/artifact-append' else 65536
        if data is not None and len(data) > body_limit:
            raise ClientError('Request exceeds the service limit of %d bytes' % body_limit)
        headers = {'Content-Type': 'application/json'}
        # Explicit terminal controllers take precedence over caller metadata.
        if self.client_id and 'client_id' not in (payload or {}) and 'client_id' not in (query or {}):
            headers['X-DeckLab-Client-Id'] = self.client_id
        if self.token:
            headers['Authorization'] = 'Bearer ' + self.token
        request = Request(url, data=data, headers=headers)
        self.response_status = None
        try:
            open_request = self.opener.open if self.opener is not None else urlopen
            with open_request(request, timeout=timeout or self.timeout) as response:
                self.response_status = getattr(response, 'status', None)
                result = json.load(response)
        except HTTPError as error:
            self.response_status = error.code
            try:
                with error:
                    detail = error.read(256 * 1024 if route.startswith('/api/desktop/') else 4096).decode('utf-8', 'replace')
            except (OSError, http.client.HTTPException) as read_error:
                raise ClientError('HTTP %s: incomplete error response' % error.code, status=error.code) from read_error
            try:
                failure = json.loads(detail)
                code = failure.get('code') if isinstance(failure, dict) else None
                blocking = failure.get('blocking_task_id') if isinstance(failure, dict) else None
            except ValueError:
                failure = code = blocking = None
            message = 'HTTP %s: %s' % (error.code, detail)
            if isinstance(blocking, str) and blocking:
                message += ' (blocking task %s)' % blocking
            raise ClientError(message, status=error.code, code=code,
                              blocking_task_id=blocking if isinstance(blocking, str) else None, failure=failure) from error
        except (URLError, OSError, ValueError, http.client.HTTPException) as error:
            raise ClientError(str(error)) from error
        if not isinstance(result, dict):
            raise ClientError('Expected a JSON object from decklab')
        if result.get('ok') is False:
            raise ClientError(result.get('error') or 'Service reported failure', code=result.get('code'),
                              blocking_task_id=result.get('blocking_task_id'), failure=result)
        return result

    def _adopt(self, device):
        self.key = device['key']
        self.serial = device.get('serial')
        self.connection_id = device.get('connection_id')
        return device

    def select(self, selector):
        devices = self.request('/api/devices')['devices']
        exact = [d for d in devices if d['key'] == selector]
        if exact:
            matches = exact
        else:
            alias = port_selector_alias(selector)
            if alias is not None:
                if not alias:
                    raise ClientError('port: requires a port alias', status=400, code='invalid-selector')
                matches = [d for d in devices if port_alias_matches(d, alias)]
                if not matches:
                    # An empty port, an out-of-scope port and a port holding a
                    # board outside the grant stay indistinguishable on purpose.
                    raise ClientError('No board is currently attached to port %s in this grant' % alias,
                                      status=404, code='port-not-found')
                if len(matches) > 1:
                    raise ClientError('More than one board is attached to port %s in this grant' % alias,
                                      status=409, code='port-ambiguous')
                if not port_addressable(matches[0]):
                    raise ClientError('Port %s is only identified by a Windows COM name; '
                                      'it cannot be addressed by alias' % alias,
                                      status=400, code='port-not-addressable')
                self._adopt(matches[0])
                self.port_selection = {'selector': selector, 'port_alias': matches[0]['port_alias'],
                                       'key': self.key, 'serial': self.serial or '',
                                       'connection_id': self.connection_id}
                return matches[0]
            matches = [d for d in devices if selector in (d.get('label'), d.get('serial'))]
        if len(matches) != 1:
            raise ClientError('Device selector must match exactly one key/label or serial; '
                              'run devices and use the full key')
        self.port_selection = None
        return self._adopt(matches[0])

    def negotiate(self, kind=None):
        """Require the advertised durable HTTP contract before a platform submission."""
        capability = self.request('/api/capabilities')
        contract, tasks = capability.get('contract'), capability.get('tasks')
        if (capability.get('api_version') != 1 or not isinstance(contract, dict)
                or contract.get('name') != 'decklab-execution'
                or type(contract.get('revision')) is not int or contract['revision'] < 1
                or not isinstance(tasks, dict)):
            raise ClientError('Server does not advertise the DeckLab execution contract', code='unsupported-contract')
        dedup, lookup, outcome = (tasks.get(name) for name in ('request_dedup', 'request_lookup', 'outcome'))
        if (not isinstance(dedup, dict) or dedup.get('supported') is not True
                or dedup.get('persistent') is not True or dedup.get('parameter') != 'request_id'
                or dedup.get('scope') != ['actor', 'request_id']
                or not isinstance(lookup, dict) or lookup.get('supported') is not True
                or lookup.get('endpoint') != '/api/task' or lookup.get('parameter') != 'request_id'
                or not isinstance(outcome, dict) or outcome.get('field') != 'outcome'
                or outcome.get('independent_of_state') is not True
                or not isinstance(outcome.get('values'), list)
                or not all(isinstance(value, str) for value in outcome['values'])
                or not {item.value for item in TaskOutcome}.issubset(outcome['values'])
                or not isinstance(dedup.get('kinds'), list)
                or kind is not None and kind not in dedup['kinds']):
            raise ClientError('Server lacks durable request lookup or typed outcomes for this operation',
                              code='unsupported-contract')
        self.contract = capability
        return capability

    def select_mapping(self, mapping):
        """Resolve a platform record by exact board identity and saved connection generation."""
        self.key, self.serial, self.connection_id, self.platform_device_id = None, None, None, None
        if (not isinstance(mapping, dict) or any(not isinstance(mapping.get(name), str) or not mapping[name]
                for name in ('platform_device_id', 'serial', 'connection_id'))):
            raise ClientError('Mapping requires platform_device_id, serial and connection_id', code='invalid-mapping')
        devices = self.request('/api/devices').get('devices')
        matches = [device for device in devices or [] if isinstance(device, dict)
                   and device.get('serial') == mapping['serial']]
        if (len(matches) != 1 or matches[0].get('connection_id') != mapping['connection_id']
                or not isinstance(matches[0].get('key'), str) or not matches[0]['key']):
            raise ClientError('Platform mapping is missing, ambiguous or its connection changed', code='stale-mapping')
        self.key, self.serial, self.connection_id = (matches[0][name] for name in ('key', 'serial', 'connection_id'))
        self.platform_device_id = mapping['platform_device_id']
        return matches[0]

    def task_by_request(self, request_id):
        request_id = validate_request_id(request_id)
        # Control ignores this override for Agent grants and pins their actor.
        # The owner may use it to query the actor saved by its earlier POST.
        result = self.get('/api/task', request_id=request_id, lookup_actor=self.actor)
        TaskReceipt.from_response(result, request_id)
        return result

    def submit_task(self, kind, request_id=None, **payload):
        """POST once. A lost response is reconciled by GET using the same request ID."""
        request_id = validate_request_id(request_id if request_id is not None else secrets.token_hex(16))
        capability = self.negotiate(kind)
        if payload.get('resolve_flash_target') is True:
            flashing = capability.get('flashing')
            if not isinstance(flashing, dict) or flashing.get('download_target_resolution_field') != 'resolve_flash_target':
                raise ClientError('Server does not advertise verified USB download target resolution',
                                  code='unsupported-contract')
        try:
            result = self.post('/api/task-start', kind=kind, request_id=request_id, **payload)
        except ClientError as error:
            if error.status is not None and error.status < 500 and error.status != 408:
                raise
            try:
                return self.task_by_request(request_id)
            except ClientError as lookup_error:
                raise SubmissionUnconfirmed(request_id, lookup_error) from error
        try:
            TaskReceipt.from_response(result, request_id)
        except ClientError as error:
            task = result.get('task')
            raise SubmissionUnconfirmed(request_id, error,
                task.get('id') if isinstance(task, dict) else None) from error
        return result

    def input_owner(self):
        """Observe public ownership; a public snapshot can never restore a lost secret."""
        return self.get('/api/input-owner')

    def _remember_lease(self, response):
        owner, proof = response.get('input_owner'), response.get('execution_lease')
        if (not isinstance(owner, dict) or owner.get('scope') != 'board'
                or not isinstance(proof, dict) or set(proof) != {'id', 'generation', 'token'}
                or not isinstance(proof.get('id'), str) or not proof['id']
                or not isinstance(proof.get('token'), str) or not proof['token']
                or type(proof.get('generation')) is not int or proof['generation'] < 1
                or proof.get('generation') != owner.get('generation')
                or proof['id'] != owner.get('id') or owner.get('serial') != self.serial
                or self.execution_lease is not None and any(
                    proof[field] != self.execution_lease[field] for field in ('id', 'generation'))):
            error = ClientError('Invalid board lease receipt; inspect ownership before another claim',
                                code='lease-unconfirmed')
            error.outcome = 'unknown'
            raise error
        self.execution_lease = dict(proof)
        # Return only the public receipt. Tokens are used for writes, never printed.
        return {key: value for key, value in response.items() if key != 'execution_lease'}

    def claim_board(self, ttl=300):
        if not self.serial or not self.connection_id:
            raise ClientError('Select an identified board and connection before claiming it')
        if type(ttl) is not int or not 30 <= ttl <= 3600:
            raise ClientError('Board lease ttl must be an integer from 30 to 3600 seconds')
        if self.execution_lease:
            raise ClientError('This client already holds a board lease; renew or release it')
        lease = self.negotiate().get('execution_lease')
        if (not isinstance(lease, dict) or lease.get('supported') is not True
                or lease.get('resource') != 'board' or lease.get('scope') != 'collector'):
            raise ClientError('Server does not advertise board execution leases', code='unsupported-contract')
        try:
            return self._remember_lease(self.post('/api/input-claim', scope='board', ttl=ttl))
        except ClientError as error:
            if error.status is not None and error.status < 500 and error.status != 408:
                raise
            failure = ClientError('Board lease claim is unconfirmed; inspect input-owner, do not claim again',
                                  code='lease-unconfirmed')
            failure.outcome = 'unknown'
            raise failure from error

    def renew_board(self, ttl=300):
        if not self.execution_lease:
            raise ClientError('This client has no board lease proof')
        if type(ttl) is not int or not 30 <= ttl <= 3600:
            raise ClientError('Board lease ttl must be an integer from 30 to 3600 seconds')
        return self._remember_lease(self._lease_request('/api/input-renew', ttl=ttl,
                                                        execution_lease=dict(self.execution_lease)))

    def _lease_request(self, route, **payload):
        try:
            return self.post(route, **payload)
        except ClientError as error:
            if error.status is None or error.status >= 500 or error.status == 408:
                failure = ClientError('Lease update is unconfirmed; inspect input-owner before further writes',
                                      code='lease-unconfirmed')
                failure.outcome = 'unknown'
                raise failure from error
            raise

    def release_board(self, process_stopped_confirmed=False, reason=''):
        if not self.execution_lease:
            raise ClientError('This client has no board lease proof')
        if type(process_stopped_confirmed) is not bool:
            raise ClientError('process_stopped_confirmed must be a boolean')
        if process_stopped_confirmed and (not isinstance(reason, str) or not reason.strip()
                                          or len(reason.encode('utf-8')) > 2048):
            raise ClientError('Recovery release requires a nonempty reason of at most 2048 UTF-8 bytes')
        payload = {'scope': 'board', 'execution_lease': dict(self.execution_lease)}
        if process_stopped_confirmed:
            payload.update(process_stopped_confirmed=True, reason=reason)
        result = self._lease_request('/api/input-release', **payload)
        if 'input_owner' not in result or result['input_owner'] is not None:
            failure = ClientError('Lease release was not confirmed; retain the original proof', code='lease-unconfirmed')
            failure.outcome = 'unknown'
            raise failure
        self.execution_lease = None
        return result

    def revoke_grant(self, grant_id):
        """Owner operation; preserve denial and backend-stop receipts independently."""
        return self.request('/api/agent-revoke', payload={'id': grant_id})

    def get(self, route, **query):
        return self.request(route, query=dict(query, key=self.key))

    def post(self, route, **payload):
        return self.request(route, payload=dict(payload, key=self.key))

    def read(self, sid, off, timeout=None, *, client_id=''):
        query = {'key': self.key, 'sid': sid, 'off': off}
        if client_id:
            query['client_id'] = client_id
        result = self.request('/api/session', query=query, timeout=timeout)
        if result.get('key') != self.key or result.get('sid') != sid:
            raise ClientError('Response belongs to a different device or session')
        try:
            data = base64.b64decode(result['data_b64'], validate=True)
            end = result['off']
            if type(end) is not int or end < len(data) or end < off:
                raise ValueError('invalid/regressed offset; service may have restarted')
        except (KeyError, ValueError, TypeError, binascii.Error) as error:
            raise ClientError('Invalid stream response: %s' % error) from error
        result['gap'] = off > 0 and end - len(data) > off
        return result, data


def frame_command(command, nonce):
    if not command.strip() or len(command.encode('utf-8')) > 2048:
        raise ClientError('Command must contain 1–2048 UTF-8 bytes')
    if any(ord(char) < 32 and char not in '\n\t' or ord(char) == 127 for char in command):
        raise ClientError('Command contains terminal control characters; use send for raw input')
    # A child shell prevents `exit`, `exec`, and `set -e` from eating the end marker.
    # Split markers cannot be mistaken for their echoed command line.
    line = ("printf '\\n%s%s\\n' '__SD_AGENT_B_' %s; sh -c %s </dev/null; "
            "printf '\\n%s%s:%%s\\n' '__SD_AGENT_E_' %s \"$?\"\r")
    line = line % ('%s', '%s', shlex.quote(nonce + '__'), shlex.quote(command),
                   '%s', '%s', shlex.quote(nonce + '__'))
    if max(len(part.encode('utf-8')) for part in line.split('\n')) <= 512:
        return line
    # BusyBox ash's interactive editor can truncate input around 1022 bytes,
    # even when the kernel canonical limit is larger. Build the exact frame
    # from short quoted pieces using POSIX builtins. The child sh above still
    # isolates exit/exec/set -e and retains the original command's exit code.
    # Assemble inside a subshell to preserve the reused parent shell's state.
    script = line.rstrip('\r')
    name = '__decklab_agent_command'
    prefix = name + '=${' + name + '}'
    lines = ['(', name + "=''"]
    offset = 0
    while offset < len(script):
        size = min(400, len(script) - offset)
        while len((prefix + shlex.quote(script[offset:offset + size])).encode('utf-8')) > 512:
            size //= 2
        lines.append(prefix + shlex.quote(script[offset:offset + size]))
        offset += size
    lines.extend(['eval "$' + name + '"', ')'])
    return '\n'.join(lines) + '\r'


def parse_frame(data, nonce):
    text = ANSI.sub('', data.decode('utf-8', 'replace')).replace('\r\n', '\n')
    start = re.search(r'(?m)^__SD_AGENT_B_' + nonce + r'__\n', text)
    if not start:
        return None, ''
    body = text[start.end():]
    end = re.search(r'\n__SD_AGENT_E_' + nonce + r'__:(\d{1,3})\n', body)
    if not end:
        return None, body
    return int(end.group(1)), body[:end.start()]


def execute(client, command, timeout):
    nonce = secrets.token_hex(12)
    framed = frame_command(command, nonce)
    result = {'ok': False, 'key': client.key, 'completed': False, 'exit_code': None,
              'output': '', 'sent': False, 'session_closed': False}
    sid = None
    captured = bytearray()
    try:
        # Non-web actors reuse one persistent shell.  The service still records
        # this command's result, while the PTY remains available for the next
        # invocation and visible in the human UI until ssh-close.
        credentials = {}
        if isinstance(getattr(client, 'ssh_user', None), str):
            credentials['ssh_user'] = client.ssh_user
        if isinstance(getattr(client, 'ssh_password', None), str):
            credentials['ssh_password'] = client.ssh_password
        opened = client.post('/api/ssh-connect', title=command, **credentials)
        client.key = opened.get('device_key') or client.key
        client.serial = opened.get('serial') or client.serial
        result['key'] = client.key
        sid = opened.get('sid')
        if not isinstance(sid, str) or not re.fullmatch(r'ssh[0-9a-f]+', sid):
            sid = None
            raise ClientError('Service did not return a valid SSH session ID')
        result['sid'] = sid
        # The server advertises the policy explicitly.  Keeping the default
        # false lets this client continue to clean up correctly against an
        # older collector during an upgrade.
        result['session_persistent'] = bool(opened.get('persistent', False))
        deadline = time.monotonic() + timeout
        off = 0
        ready = False
        while True:
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise ClientError('Timed out waiting for SSH login or command completion')
            packet, data = client.read(sid, off, timeout=min(client.timeout, remaining))
            off = packet['off']
            if packet['gap']:
                raise ClientError('Output was lost from the service scrollback buffer')
            captured.extend(data)
            if len(captured) > OUTPUT_LIMIT:
                del captured[:-OUTPUT_LIMIT]
                raise ClientError('Command exceeded the 1 MiB output limit')
            if not ready:
                tail = ANSI.sub('', captured.decode('utf-8', 'replace'))[-512:]
                if packet['alive'] and re.search(r'[#$]\s*$', tail):
                    captured.clear()
                    # Once dispatch starts, a network failure cannot prove non-execution.
                    result['sent'] = True
                    client.request('/api/session-send', payload={
                        'key': client.key, 'sid': sid, 'data': framed},
                        timeout=max(0.01, deadline - time.monotonic()))
                    ready = True
            else:
                code, output = parse_frame(captured, nonce)
                result['output'] = output
                if code is not None:
                    result.update(ok=code == 0, completed=True, exit_code=code)
                    break
            if not packet['alive']:
                raise ClientError('SSH session ended before command completion')
            if not data:
                time.sleep(min(0.05, max(0, deadline - time.monotonic())))
    except (ClientError, KeyboardInterrupt) as error:
        result['error'] = str(error) or 'Interrupted'
        if result['sent']:
            _, result['output'] = parse_frame(captured, nonce)
        else:
            result['output'] = captured.decode('utf-8', 'replace')
    finally:
        if sid is not None:
            try:
                client.post('/api/session-result', sid=sid, completed=result['completed'],
                            exit_code=result['exit_code'])
            except ClientError as error:
                result['recording_error'] = str(error)
                result['ok'] = False
            if not result.get('session_persistent'):
                try:
                    client.post('/api/session-close', sid=sid)
                    result['session_closed'] = True
                except (ClientError, KeyboardInterrupt) as error:
                    result['cleanup_error'] = str(error) or 'Cleanup interrupted'
                    result['ok'] = False
        result['may_still_be_running'] = result['sent'] and not result['completed']
    return result


def positive_timeout(value):
    value = float(value)
    if not math.isfinite(value) or value <= 0 or value > 3600:
        raise argparse.ArgumentTypeError('timeout must be greater than 0 and at most 3600 seconds')
    return value


def stage_upload_artifact(client, local):
    """Prepare a bounded, checksum-verified upload without operating the board."""
    path = Path(local).expanduser()
    if not path.is_file():
        raise ClientError('Local source must be a regular file')
    artifact = client.post('/api/artifact-create', name=path.name, size=path.stat().st_size)['artifact']
    complete = False
    try:
        offset, digest = 0, hashlib.sha256()
        with path.open('rb') as source:
            while True:
                data = source.read(1024 * 1024)
                if not data:
                    break
                result = client.post('/api/artifact-append', id=artifact['id'], offset=offset,
                                     data_b64=base64.b64encode(data).decode('ascii'))['artifact']
                offset += len(data)
                digest.update(data)
                if result.get('received') != offset:
                    raise ClientError('Host staging offset mismatch')
        sealed = client.post('/api/artifact-seal', id=artifact['id'])['artifact']
        if sealed.get('size') != offset or sealed.get('sha256') != digest.hexdigest():
            raise ClientError('Host staging SHA-256 mismatch')
        complete = True
        return dict(sealed, id=artifact['id'])
    finally:
        if not complete:
            try:
                client.post('/api/artifact-delete', id=artifact['id'])
            except ClientError:
                pass  # Idle artifact expiry handles unreachable staging services.


FILE_TRANSFER_CHANNELS = ('serial', 'adb', 'ssh')


def transfer_options(client, **channels):
    requested = {name: channel for name, channel in channels.items() if channel is not None}
    if any(channel not in FILE_TRANSFER_CHANNELS for channel in requested.values()):
        raise ClientError('Choose a file transfer channel from serial, adb or ssh')
    explicit = set(requested.values()) - {'serial'}
    if explicit:
        transfer = client.request('/api/capabilities').get('file_transfer')
        supported = transfer.get('channels') if isinstance(transfer, dict) else None
        if not isinstance(supported, list) or not all(channel in supported for channel in explicit):
            raise ClientError('This station does not advertise the requested file transfer channel')
    return requested


def stage_upload_task(client, local, remote, overwrite=False, *, channel=None):
    """Send a host artifact, then let the collector run the transfer."""
    options = transfer_options(client, channel=channel)
    artifact = stage_upload_artifact(client, local)
    # A lost task-start response must never trigger deletion or automatic replay:
    # the collector may already have claimed the artifact.
    return client.post('/api/task-start', kind='file-upload', artifact_id=artifact['id'],
                       path=remote, overwrite=overwrite, connection_id=client.connection_id, **options)


def flash_plan(client, artifact_id, mode, selections, verify, target_storage=None):
    if mode == 'full' and (not artifact_id or selections):
        raise ClientError('Full image mode requires --artifact and does not accept --partition')
    if mode == 'partitions' and not artifact_id and not selections:
        raise ClientError('Partition mode requires --artifact to prepare selection, or at least one --partition')
    if mode == 'partitions' and not artifact_id:
        artifact_id = selections[0][2]
    if target_storage and mode != 'full':
        raise ClientError('--target-storage selects a complete disk; partition mode uses --partition')
    payload = {'mode': mode, 'verify': verify, 'selections': [
        {'storage': storage, 'partition': partition, 'artifact_id': artifact}
        for storage, partition, artifact in selections]}
    if artifact_id:
        payload['artifact_id'] = artifact_id
    if target_storage:
        payload['target_storage'] = target_storage
    return client.post('/api/flash-plan', **payload)


def submit_flash_request(client, route, request_id, **payload):
    try:
        return client.post(route, request_id=request_id, **payload)
    except ClientError as error:
        if error.status is not None:
            raise
        raise ClientError('Flash request %s: %s; submission is unconfirmed. Inspect tasks, '
                          'or retry the identical plan with the same request ID.'
                          % (request_id, error)) from error


def wait_task(client, response):
    task = response.get('task')
    if not isinstance(task, dict) or not isinstance(task.get('id'), str) or not task['id']:
        raise ClientError('Invalid task submission; inspect task history before retrying')
    task_id = task['id']
    try:
        while True:
            if not isinstance(task, dict) or task.get('id') != task_id:
                raise ClientError('Task response belongs to a different operation')
            state = task.get('state')
            if state == 'completed':
                if not isinstance(task.get('result'), dict):
                    raise ClientError('Invalid task result')
                return dict(task['result'], task_id=task_id)
            if state in ('failed', 'cancelled', 'interrupted'):
                raise ClientError(task.get('error') or state)
            if state not in ('queued', 'running'):
                raise ClientError('Invalid task state')
            time.sleep(0.5)
            task = client.get('/api/task', id=task_id).get('task')
    except KeyboardInterrupt:
        try:
            client.post('/api/task-cancel', id=task_id)
            detail = 'cancellation requested; check final state'
        except ClientError:
            detail = 'cancellation unconfirmed; check final state'
        raise ClientError('Interrupted task %s: %s' % (task_id, detail)) from None
    except ClientError as error:
        raise ClientError('Task %s: %s' % (task_id, error), status=error.status, code=error.code) from error


def file_put(client, local, remote, overwrite=False, *, channel=None):
    return wait_task(client, stage_upload_task(client, local, remote, overwrite, channel=channel))


def artifact_download_request(client, artifact_id, *, byte_range=None):
    query = {'id': artifact_id}
    if client.key:
        query['key'] = client.key
    if client.serial:
        query['serial'] = client.serial
    headers = {'Authorization': 'Bearer ' + client.token} if client.token else {}
    if byte_range is not None:
        headers['Range'] = 'bytes=%d-%d' % byte_range
    return Request(client.url + '/api/artifact-download?' + urlencode(query), headers=headers)


def fetch_task_file(client, task_id, local, overwrite=False):
    """Retrieve a completed download without reading UART or buffering the file."""
    target = Path(local).expanduser().absolute()
    if not target.parent.is_dir():
        raise ClientError('Local destination directory does not exist')
    if not overwrite and os.path.lexists(target):
        raise ClientError('Local destination already exists; pass --overwrite to replace it')
    task = client.get('/api/task', id=task_id).get('task')
    if (not isinstance(task, dict) or task.get('id') != task_id
            or task.get('kind') != 'file-download' or task.get('state') != 'completed'):
        raise ClientError('Task is not a completed file download')
    result = task.get('result') or {}
    if not isinstance(result, dict):
        raise ClientError('Invalid download task metadata')
    size, sha, artifact_id = result.get('size'), result.get('sha256'), result.get('artifact_id')
    if (type(size) is not int or size < 0 or not isinstance(sha, str)
            or not re.fullmatch('[a-f0-9]{64}', sha) or not isinstance(artifact_id, str)
            or not re.fullmatch('[a-f0-9]{24}', artifact_id)):
        raise ClientError('Invalid download task metadata')
    request = artifact_download_request(client, artifact_id)
    temp = None
    try:
        with urlopen(request, timeout=client.timeout) as incoming:
            if (incoming.headers.get('Content-Length') != str(size)
                    or incoming.headers.get('X-Checksum-SHA256') != sha):
                raise ClientError('Download headers do not match task metadata')
            digest, received = hashlib.sha256(), 0
            with tempfile.NamedTemporaryFile(dir=target.parent, prefix='.decklab-', delete=False) as sink:
                temp = sink.name
                while True:
                    data = incoming.read(65536)
                    if not data:
                        break
                    received += len(data)
                    if received > size:
                        raise ClientError('Downloaded file exceeds expected size')
                    sink.write(data)
                    digest.update(data)
                sink.flush()
                os.fsync(sink.fileno())
            if received != size or digest.hexdigest() != sha:
                raise ClientError('Downloaded file size or SHA-256 mismatch')
        if overwrite:
            os.replace(temp, target)
        else:
            os.link(temp, target)
            os.unlink(temp)
        temp = None
        downloaded = dict(ok=True, task_id=task_id, local=str(target), size=size, sha256=sha)
        if result.get('channel') in FILE_TRANSFER_CHANNELS:
            downloaded['channel'] = result['channel']
        return downloaded
    except HTTPError as error:
        error.close()
        raise ClientError('HTTP %s while retrieving task file' % error.code, status=error.code) from error
    except (URLError, OSError, http.client.HTTPException) as error:
        raise ClientError(str(error)) from error
    finally:
        if temp and os.path.exists(temp):
            os.unlink(temp)


def start_download_task(client, remote, *, channel=None):
    options = transfer_options(client, channel=channel)
    return client.post('/api/task-start', kind='file-download', path=remote,
                       connection_id=client.connection_id, **options)


def file_get(client, remote, local, overwrite=False, *, channel=None):
    target = Path(local).expanduser().absolute()
    if not target.parent.is_dir():
        raise ClientError('Local destination directory does not exist')
    if not overwrite and os.path.lexists(target):
        raise ClientError('Local destination already exists; pass --overwrite to replace it')
    completed = wait_task(client, start_download_task(client, remote, channel=channel))
    return fetch_task_file(client, completed['task_id'], target, overwrite)


def start_copy_task(source, destination, remote, to_path, overwrite=False, *,
                    source_channel=None, destination_channel=None):
    if source.connection_id == destination.connection_id and source.key == destination.key:
        raise ClientError('Source and destination must be different devices')
    options = transfer_options(source, source_channel=source_channel, destination_channel=destination_channel)
    return source.post('/api/task-start', kind='file-copy', connection_id=source.connection_id,
        to_key=destination.key, to_serial=destination.serial or '',
        to_connection_id=destination.connection_id, path=remote, to_path=to_path, overwrite=overwrite, **options)


def file_copy(source, destination, remote, to_path, overwrite=False, *,
              source_channel=None, destination_channel=None):
    return wait_task(source, start_copy_task(source, destination, remote, to_path, overwrite,
        source_channel=source_channel, destination_channel=destination_channel))


def nonnegative(value):
    value = int(value)
    if value < 0:
        raise argparse.ArgumentTypeError('value must be nonnegative')
    return value


def parser():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--url', default=environment_setting('DECKLAB_URL', DEFAULT_URL))
    p.add_argument('--http-timeout', type=positive_timeout, default=180)
    p.add_argument('--token', default=environment_setting('DECKLAB_TOKEN', ''),
                   help='access token; defaults to DECKLAB_TOKEN')
    p.add_argument('--device', help='device label (key), immutable board serial, or port:<alias>')
    p.add_argument('--actor', default=environment_setting('DECKLAB_ACTOR', 'agent'),
                   help='operator name shown in history, e.g. claude-code/session-name')
    p.add_argument('--ssh-user', default=environment_setting('DECKLAB_SSH_USER_OVERRIDE'),
                   help='SSH login user for this request; otherwise server configuration')
    p.add_argument('--ssh-password', default=environment_setting('DECKLAB_SSH_PASSWORD_OVERRIDE'),
                   help='SSH password for this request; prefer the environment variable')
    commands = p.add_subparsers(dest='action', required=True)
    commands.add_parser('health', help='show collector process health and uptime')
    commands.add_parser('devices', help='list devices without probing them')
    commands.add_parser('capabilities', help='show supported protocol features without accessing boards')
    commands.add_parser('diagnostics', help='export a sanitized platform summary without logs or credentials')
    commands.add_parser('hardware', help='list configured board hardware actions without executing them')
    commands.add_parser('flash-capabilities', help='inspect configured flashing capabilities without resetting the board')
    flash_upload = commands.add_parser('flash-upload', help='stage an image with size/SHA-256 verification; does not flash')
    flash_upload.add_argument('--local', required=True, help='local image or flashing package')
    flash_preview = commands.add_parser('flash-plan', help='preview exact image/partition writes; does not reset or flash')
    flash_preview.add_argument('--artifact', help='sealed image artifact returned by flash-upload')
    flash_preview.add_argument('--mode', choices=('full', 'partitions'), default='full')
    flash_preview.add_argument('--partition', nargs=3, action='append', default=[],
                               metavar=('STORAGE', 'PARTITION', 'ARTIFACT'),
                               help='explicit storage/partition and sealed payload; omit to prepare partition selection')
    flash_preview.add_argument('--verify', choices=('required', 'if-supported'), default='if-supported')
    flash_preview.add_argument('--target-storage', help='explicit storage ID for a complete disk image')
    flash_start = commands.add_parser('flash-start', help='start one previewed flash; assumes download mode is ready')
    flash_start.add_argument('plan_id')
    flash_start.add_argument('--binding-revision', required=True, type=nonnegative)
    flash_start.add_argument('--request-id', required=True,
                             help='stable submission ID; reuse only for this exact plan after a lost response')
    flash_events = commands.add_parser('flash-events', help='read bounded flash events after a saved cursor')
    flash_events.add_argument('id', help='flash task ID')
    flash_events.add_argument('--after', type=nonnegative, default=0)
    flash_selection = commands.add_parser('flash-selection', help='preview selected partitions in an awaiting-selection task')
    flash_selection.add_argument('id', help='original flash task ID')
    flash_selection.add_argument('--layout-digest', required=True, help='actual layout digest returned by the task')
    flash_selection.add_argument('--partition', nargs=3, action='append', required=True,
                                 metavar=('STORAGE', 'PARTITION', 'ARTIFACT'))
    flash_continue = commands.add_parser('flash-continue', help='submit the final preview to the same waiting flash task')
    flash_continue.add_argument('id', help='original flash task ID')
    flash_continue.add_argument('--layout-digest', required=True)
    flash_continue.add_argument('--plan-id', required=True, help='plan returned by flash-selection')
    flash_continue.add_argument('--request-id', required=True, help='stable ID for this exact selection submission')
    flash_recovery = commands.add_parser('flash-recovery', help='confirm a stopped executor and release its recovery hold; web owner only')
    flash_recovery.add_argument('id', help='original interrupted or failed flash task ID')
    flash_recovery.add_argument('--attempt-id', required=True, help='original execution attempt from task details')
    flash_recovery.add_argument('--reason', required=True, help='how execution termination was independently checked')
    flash_recovery.add_argument('--confirm-stopped', action='store_true', required=True,
                                help='explicit confirmation that no executor process remains active')
    tasks = commands.add_parser('tasks', help='list durable tasks; optionally select a device')
    tasks.add_argument('--limit', type=nonnegative, default=20)
    tasks.add_argument('--offset', type=nonnegative, default=0)
    task = commands.add_parser('task', help='read a durable task by ID')
    task.add_argument('id')
    task_request = commands.add_parser('task-request', help='query an original durable submission without resending it')
    task_request.add_argument('request_id')
    task_cancel = commands.add_parser('task-cancel', help='request cancellation of a durable task')
    task_cancel.add_argument('id')
    fetch_file = commands.add_parser('file-fetch', help='save a completed download task with size/SHA-256 verification')
    fetch_file.add_argument('id', help='completed file-download task ID')
    fetch_file.add_argument('--local', required=True)
    fetch_file.add_argument('--overwrite', action='store_true')
    task_start = commands.add_parser('task-start', help='start a background device operation')
    task_start.add_argument('kind', choices=('identify', 'ssh-enable', 'ssh-connect', 'adb-connect',
        'hardware-power-on', 'hardware-power-off', 'hardware-reset', 'hardware-enter-download', 'hardware-flash'))
    task_start.add_argument('--request-id', help='stable platform attempt ID; generated once if omitted')
    adb = commands.add_parser('adb-command', help='start an audited ADB shell task on an identified USB board')
    adb.add_argument('command', help='board shell text, saved with its output in the task record')
    adb.add_argument('--timeout', type=int, default=60, help='seconds to wait for the ADB receipt')
    adb.add_argument('--request-id', help='stable attempt ID; generated once if omitted')
    commands.add_parser('operation', help='show the active serial operation and cancellation ID')
    cancel = commands.add_parser('operation-cancel', help='cancel your active serial operation by ID')
    cancel.add_argument('id', help='operation ID returned by operation')
    commands.add_parser('input-claim', help='reserve serial input for your actor; others can watch')
    release = commands.add_parser('input-release', help='release your serial input reservation')
    release.add_argument('id', help='reservation ID returned by input-claim or operation')
    read = commands.add_parser('read', help='read captured output; save off for the next call')
    read.add_argument('--sid', default='serial')
    read.add_argument('--off', type=nonnegative, default=0)
    read.add_argument('--tail', type=nonnegative, default=16384, help='maximum bytes; 0 returns all')
    send = commands.add_parser('send', help='send terminal input; does not wait for a command result')
    send.add_argument('--sid', default='serial')
    source = send.add_mutually_exclusive_group(required=True)
    source.add_argument('--text')
    source.add_argument('--file', help='UTF-8 input file, or - for stdin')
    send.add_argument('--enter', action='store_true', help='append CR (otherwise input is literal)')
    run = commands.add_parser('exec', help='run a command in your persistent SSH session')
    run.add_argument('--command', required=True, help='quote for the LOCAL shell')
    run.add_argument('--timeout', type=positive_timeout, default=60,
                     help='SSH login + command timeout, after session creation')
    identify = commands.add_parser('identify', help='actively identify board; may log in on the serial console')
    identify.add_argument('--init-boot-marker', action='store_true',
                          help='explicitly create /boot/decklab-id once as a software identity fallback')
    commands.add_parser('sessions', help='list serial, USB ADB and SSH sessions')
    commands.add_parser('adb-open', help='open an interactive USB ADB shell')
    adb_close = commands.add_parser('adb-close', help='close an interactive USB ADB shell')
    adb_close.add_argument('--sid', required=True)
    commands.add_parser('ssh-open', help='open or reuse your persistent interactive SSH session')
    close = commands.add_parser('ssh-close', help='close only your own SSH session')
    close.add_argument('--sid', required=True)
    commands.add_parser('logs', help='list stored log files and boot IDs')
    boot_log = commands.add_parser('boot-log', help='read one complete archived boot, including across days')
    boot_choice = boot_log.add_mutually_exclusive_group(required=True)
    boot_choice.add_argument('--latest', action='store_true', help='read the newest detected boot')
    boot_choice.add_argument('--id', help='stable boot ID from logs')
    boot_search = commands.add_parser('boot-search', help='search all archived boots on this device')
    boot_search.add_argument('--query', required=True)
    boot_search.add_argument('--offset', type=nonnegative, default=0)

    compare = commands.add_parser('boot-compare', help='compare two archived boots, possibly across boards')
    compare.add_argument('--baseline-id', required=True, help='boot ID from logs on baseline device')
    compare.add_argument('--target-id', required=True, help='boot ID from logs on --device')
    compare.add_argument('--baseline-device', help='different baseline board; defaults to --device')
    commands.add_parser('activity', help='show USB ADB and SSH session history and agent activity')
    log = commands.add_parser('log', help='read a stored log online')
    log.add_argument('--file', required=True)
    log.add_argument('--off', type=nonnegative)
    rename = commands.add_parser('rename', help='change a known board label without moving its logs')
    rename.add_argument('--label', required=True)
    put = commands.add_parser('file-put', help='upload a local file to the board')
    put.add_argument('--local', required=True)
    put.add_argument('--remote', required=True, help='absolute path on the board')
    put.add_argument('--channel', choices=FILE_TRANSFER_CHANNELS, help='board transfer channel (default: serial)')
    put.add_argument('--overwrite', action='store_true')
    put.add_argument('--background', action='store_true', help='stage locally, then return a durable collector task')
    get = commands.add_parser('file-get', help='download a board file')
    get.add_argument('--remote', required=True, help='absolute path on the board')
    get.add_argument('--channel', choices=FILE_TRANSFER_CHANNELS, help='board transfer channel (default: serial)')
    get.add_argument('--local', help='local output path; required unless --background')
    get.add_argument('--overwrite', action='store_true')
    get.add_argument('--background', action='store_true', help='return a durable task; retrieve it with file-fetch <task-id> --local <path>')
    copy = commands.add_parser('file-copy', help='copy a file to another board through this host')
    copy.add_argument('--remote', required=True, help='absolute source path')
    copy.add_argument('--to-device', required=True)
    copy.add_argument('--to-path', required=True, help='absolute destination path')
    copy.add_argument('--source-channel', choices=FILE_TRANSFER_CHANNELS, help='source board channel (default: serial)')
    copy.add_argument('--destination-channel', choices=FILE_TRANSFER_CHANNELS,
                      help='destination board channel (default: serial)')
    copy.add_argument('--overwrite', action='store_true')
    copy.add_argument('--background', action='store_true', help='return a durable collector task without waiting')
    return p


def main(argv=None):
    # Agents consume JSON through pipes, where Windows otherwise uses the
    # legacy locale encoding even though API/archive text is UTF-8.
    for stream in (sys.stdout, sys.stderr):
        configure = getattr(stream, 'reconfigure', None)
        if callable(configure):
            configure(encoding='utf-8')
    p = parser()
    args = p.parse_args(argv)
    try:
        client = Client(args.url, args.http_timeout, args.token)
        clients = [client]
        client.actor = args.actor
        client.ssh_user, client.ssh_password = args.ssh_user, args.ssh_password
        if args.action in ('devices', 'health', 'capabilities', 'diagnostics'):
            result = client.request('/api/' + args.action)
        elif args.action in ('tasks', 'task', 'task-request', 'task-cancel', 'file-fetch'):
            if args.device:
                client.select(args.device)
            if args.action == 'file-fetch':
                result = fetch_task_file(client, args.id, args.local, args.overwrite)
            elif args.action == 'tasks':
                query = dict(limit=args.limit, offset=args.offset)
                if args.device:
                    query['target_serial'] = client.serial
                result = client.get('/api/tasks', **query)
            elif args.action == 'task':
                result = client.get('/api/task', id=args.id)
            elif args.action == 'task-request':
                result = client.task_by_request(args.request_id)
            else:
                result = client.post('/api/task-cancel', id=args.id)
        else:
            if not args.device:
                raise ClientError('--device is required; run devices to find the full key')
            client.select(args.device)
            if args.action == 'task-start':
                result = client.submit_task(args.kind, args.request_id, connection_id=client.connection_id)
            elif args.action == 'adb-command':
                result = client.submit_task('adb-command', args.request_id, connection_id=client.connection_id,
                                            command=args.command, timeout=args.timeout)
            elif args.action == 'flash-capabilities':
                result = client.get('/api/flash-capabilities')
            elif args.action == 'flash-upload':
                if not client.serial:
                    raise ClientError('Flashing requires a registered board serial')
                result = {'ok': True, 'artifact': stage_upload_artifact(client, args.local)}
            elif args.action == 'flash-plan':
                result = flash_plan(client, args.artifact, args.mode, args.partition, args.verify, args.target_storage)
            elif args.action == 'flash-start':
                result = submit_flash_request(client, '/api/task-start', args.request_id, kind='flash',
                                              plan_id=args.plan_id, binding_revision=args.binding_revision)
            elif args.action == 'flash-events':
                result = client.get('/api/flash-events', id=args.id, after=args.after)
            elif args.action == 'flash-selection':
                result = client.post('/api/flash-selection', id=args.id, layout_digest=args.layout_digest,
                    preview=True, selections=[{'storage': storage, 'partition': partition, 'artifact_id': artifact}
                                              for storage, partition, artifact in args.partition])
            elif args.action == 'flash-continue':
                result = submit_flash_request(client, '/api/flash-selection', args.request_id, id=args.id,
                                              layout_digest=args.layout_digest, plan_id=args.plan_id)
            elif args.action == 'flash-recovery':
                result = client.post('/api/flash-recovery', id=args.id, attempt_id=args.attempt_id,
                                     reason=args.reason, confirm_stopped=args.confirm_stopped)
            elif args.action == 'read':
                result, data = client.read(args.sid, args.off)
                dropped = max(0, len(data) - args.tail) if args.tail else 0
                data = data[dropped:]
                result.update(data=data.decode('utf-8', 'replace'),
                              data_b64=base64.b64encode(data).decode('ascii'),
                              truncated_bytes=dropped, start_off=result['off'] - len(data))
            elif args.action == 'rename':
                result = client.post('/api/label', label=args.label)
            elif args.action == 'operation-cancel':
                result = client.post('/api/operation-cancel', id=args.id)
            elif args.action == 'input-claim':
                result = client.post('/api/input-claim')
            elif args.action == 'input-release':
                result = client.post('/api/input-release', id=args.id)
            elif args.action == 'boot-log':
                boot_id = args.id
                if args.latest:
                    boots = client.get('/api/logs').get('boots', [])
                    if not boots:
                        raise ClientError('No detected boot is archived; collection may have started after boot')
                    boot_id = boots[0]['id']
                result = client.get('/api/boot-log', id=boot_id)
            elif args.action == 'boot-search':
                result = client.get('/api/boot-search', q=args.query, offset=args.offset)
            elif args.action == 'log':
                result = client.get('/api/log', file=args.file, **({} if args.off is None else {'off': args.off}))
            elif args.action == 'send':
                text = args.text
                if args.file == '-':
                    text = sys.stdin.read(65537)
                elif args.file:
                    with open(args.file, encoding='utf-8') as source:
                        text = source.read(65537)
                result = client.post('/api/session-send', sid=args.sid,
                                     data=text + ('\r' if args.enter else ''))
            elif args.action == 'file-put':
                result = (stage_upload_task if args.background else file_put)(
                    client, args.local, args.remote, args.overwrite, channel=args.channel)
            elif args.action == 'file-get':
                if args.background:
                    if args.local:
                        raise ClientError('--background saves on the host; omit --local and retrieve with file-fetch')
                    result = start_download_task(client, args.remote, channel=args.channel)
                else:
                    if not args.local:
                        raise ClientError('--local is required unless --background')
                    result = file_get(client, args.remote, args.local, args.overwrite, channel=args.channel)
            elif args.action == 'file-copy':
                destination = Client(args.url, args.http_timeout, args.token)
                destination.actor = args.actor
                destination.select(args.to_device)
                clients.append(destination)
                result = (start_copy_task if args.background else file_copy)(
                    client, destination, args.remote, args.to_path, args.overwrite,
                    source_channel=args.source_channel, destination_channel=args.destination_channel)
            elif args.action == 'boot-compare':
                baseline = client
                if args.baseline_device:
                    baseline = Client(args.url, args.http_timeout, args.token)
                    baseline.select(args.baseline_device)
                    clients.append(baseline)
                result = client.request('/api/boot-compare', query={
                    'left_key': baseline.key, 'left_serial': baseline.serial,
                    'left_id': args.baseline_id, 'right_key': client.key,
                    'right_serial': client.serial, 'right_id': args.target_id})
            elif args.action == 'exec':
                result = execute(client, args.command, args.timeout)
            elif args.action == 'adb-open':
                result = wait_task(client, client.submit_task('adb-connect', connection_id=client.connection_id))
            elif args.action == 'adb-close':
                if not re.fullmatch(r'adb[0-9a-f]+', args.sid):
                    raise ClientError('--sid must identify an ADB session')
                result = client.post('/api/session-close', sid=args.sid)
            elif args.action == 'ssh-close':
                if not re.fullmatch(r'ssh[0-9a-f]+', args.sid):
                    raise ClientError('--sid must be an SSH session ID returned by ssh-open')
                result = client.post('/api/session-close', sid=args.sid)
            elif args.action in ('identify', 'ssh-open'):
                route = '/api/identify' if args.action == 'identify' else '/api/ssh-connect'
                payload = {'init_boot_marker': True} if args.action == 'identify' and args.init_boot_marker else {}
                if args.action == 'ssh-open':
                    if client.ssh_user is not None: payload['ssh_user'] = client.ssh_user
                    if client.ssh_password is not None: payload['ssh_password'] = client.ssh_password
                result = client.post(route, **payload)
            else:
                result = client.get('/api/' + args.action)
        print(json.dumps(with_resolved_devices(result, clients), ensure_ascii=False))
        return 0 if result.get('ok', True) else 1
    except (ClientError, OSError, ValueError, KeyboardInterrupt) as error:
        result = {'ok': False, 'error': str(error) or 'Interrupted'}
        for name in ('code', 'status', 'request_id', 'task_id', 'outcome'):
            value = getattr(error, name, None)
            if value is not None:
                result[name] = value
        print(json.dumps(result, ensure_ascii=False))
        return 1


if __name__ == '__main__':
    sys.exit(main())
