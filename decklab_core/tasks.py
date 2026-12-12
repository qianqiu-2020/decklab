"""Durable operation history with bounded workers and cooperative cancellation.

Only one TaskManager owns a collector's task execution. Restart never replays
commands: queued/running records become interrupted, keeping partial progress.
"""
import hashlib
import hmac
import json
import logging
import math
import os
from pathlib import Path
import re
import secrets
import stat
import sys
import tempfile
import threading
import time

from .api_contract import BOARD_POWER_ACTIONS, FILE_TRANSFER_CHANNELS, OUTCOMES


_OUTCOME_FIELD = '_task_outcome'
FILE_TRANSFER_TASK_KINDS = ('file-copy', 'file-upload', 'file-download')
BOARD_COMMAND_TASK_KINDS = ('adb-command', 'ssh-command', 'serial-command', 'ssh-enable')
TERMINAL_OPEN_TASK_KINDS = ('ssh-connect', 'adb-connect')
BOARD_CONTROL_TASK_KINDS = (*('hardware-' + action for action in BOARD_POWER_ACTIONS), 'hardware-flash')
TASK_ID = re.compile(r'[0-9a-f]{24}')
DISCRETE_TASK_KINDS = ('identify', 'ssh-enable', 'ssh-connect', 'adb-connect', 'file-copy', 'file-upload',
                       'file-download', *BOARD_CONTROL_TASK_KINDS)


class TaskError(ValueError):
    def __init__(self, message, status=400, *, blocking_task_id=None, code=None):
        super().__init__(message)
        self.status = status
        if blocking_task_id is not None:
            self.blocking_task_id = blocking_task_id
        if code is not None:
            self.code = code


class ControllerUnreachable(TaskError):
    """The controller could not be reached before dispatch."""


class SlotEntityUnavailable(TaskError):
    """The controller responded but the requested slot is unavailable."""


class TaskCancelled(Exception):
    pass


def task_cancelled(error):
    return isinstance(error, TaskCancelled) or getattr(error, 'code', '') in ('cancelled', 'authorization-revoked')


class TaskPolicyUnavailable(TaskError):
    def __init__(self):
        super().__init__('native task policy unavailable', 503)


class RegistryUnavailable(TaskError):
    def __init__(self, message='task registry owner unavailable'):
        super().__init__(message, 503)


class RegistryOutcomeUnknown(RegistryUnavailable):
    def __init__(self, task_id, operation, request_id=None):
        self.task_id, self.operation = task_id, operation
        self.request_id = request_id
        super().__init__('task transition outcome unknown; read the original task before acting')


def _task_identifier(value):
    if value is None:
        return secrets.token_hex(12)
    if not isinstance(value, str) or not TASK_ID.fullmatch(value):
        raise TaskError('invalid task ID')
    return value


def _source_task_decision(event, kind, previous_state, outcome, cleanup, cancelled, entered):
    """Source-only task policy for development without a built native worker."""
    hold = 'keep'
    remote_command = kind in ('adb-command', 'ssh-command')
    if event == 'complete':
        state = 'completed'
        if outcome == 'issued':
            outcome = 'acknowledged'
    elif event == 'fail':
        state = 'cancelled' if cancelled else 'failed'
        uncertain = cleanup is False or previous_state == 'queued' and outcome != 'not-issued'
        outcome = 'not-issued' if not uncertain and (not entered or outcome == 'not-issued') else 'unknown'
    elif event == 'restart':
        state = 'interrupted'
        if outcome != 'not-issued' and not ((remote_command or kind == 'serial-command') and cleanup is True):
            outcome = 'unknown'
        if remote_command and (cleanup is True or outcome == 'not-issued'):
            hold = 'release'
        elif kind == 'serial-command' and cleanup is False:
            hold = 'restore'
    elif event == 'cleanup':
        state = ''
        if outcome == 'not-issued' and (not entered or remote_command) and cleanup is not False:
            hold = 'release'
    else:
        raise TaskError('unknown task policy event')
    return {'state': state, 'outcome': outcome, 'hold': hold}


def _native_task_policy(payload):
    from .adb_native import decide_task_policy
    from .native_binary import bundled_gateway

    try:
        binary = bundled_gateway()
    except RuntimeError as error:
        raise TaskPolicyUnavailable() from error
    if binary is None:
        if getattr(sys, 'frozen', False) or (Path(__file__).resolve().parents[1] / 'installation.json').is_file():
            raise TaskPolicyUnavailable()
        return None
    try:
        decision = decide_task_policy(binary, payload)
    except (OSError, RuntimeError, ValueError) as error:
        raise TaskPolicyUnavailable() from error
    if decision is None and payload.get('event') in ('issue', 'recover-holds'):
        return None  # Older workers explicitly lack this operation.
    if not isinstance(decision, dict):
        raise TaskPolicyUnavailable()
    return decision


def _source_issue_action(row):
    if row['cancel_requested']:
        return 'cancelled'
    return 'issue' if row['state'] == 'running' else 'inactive'


def _authorize_issue(row):
    snapshot = {'state': row['state'], 'cancel_requested': bool(row['cancel_requested'])}
    decision = _native_task_policy({'event': 'issue', 'issue': snapshot})
    if decision is None:
        action = _source_issue_action(snapshot)
    elif set(decision) == {'action'} and decision['action'] in ('issue', 'cancelled', 'inactive'):
        action = decision['action']
    else:
        raise TaskPolicyUnavailable()
    if action == 'cancelled':
        raise TaskCancelled('task cancelled')
    if action != 'issue':
        raise TaskError('task is no longer active before dispatch', 409)


def _task_decision(event, row, result, *, cancelled=False, entered=False):
    result = result if isinstance(result, dict) else {}
    outcome = result.get(_OUTCOME_FIELD)
    if outcome not in OUTCOMES:
        outcome = 'unknown'
    cleanup = result.get('cleanup_confirmed')
    if type(cleanup) is not bool:
        cleanup = None
    decision = _native_task_policy({
        'event': event, 'kind': row['kind'], 'state': row['state'], 'outcome': outcome,
        'cleanup_confirmed': cleanup, 'cancelled': cancelled, 'entered': entered,
    })
    if decision is None:
        return _source_task_decision(event, row['kind'], row['state'], outcome, cleanup, cancelled, entered)
    states = {'complete': ('completed',), 'fail': ('failed', 'cancelled'),
              'restart': ('interrupted',), 'cleanup': ('',)}
    holds = {'restart': ('keep', 'release', 'restore'), 'cleanup': ('keep', 'release')}
    if (set(decision) != {'state', 'outcome', 'hold'}
            or decision['state'] not in states[event] or decision['outcome'] not in OUTCOMES
            or decision['hold'] not in holds.get(event, ('keep',))):
        raise TaskPolicyUnavailable()
    return decision


def _source_task_admission(active, limit, closing, previous, input_digest):
    if previous is not None:
        if hmac.compare_digest(previous['input_digest'], input_digest):
            return 'replay', previous['task_id']
        return 'conflict', ''
    if closing:
        return 'stopping', ''
    if active >= limit:
        return 'busy', ''
    return 'create', secrets.token_hex(12)


def _task_admission(active, limit, closing, previous, input_digest):
    evidence = {'active': active, 'limit': limit, 'closing': closing,
                'existing_id': previous['task_id'] if previous is not None else '',
                'existing_digest': previous['input_digest'] if previous is not None else '',
                'submitted_digest': input_digest or ''}
    decision = _native_task_policy({'event': 'admit', 'admission': evidence})
    if decision is None:
        action, task_id = _source_task_admission(active, limit, closing, previous, input_digest)
    else:
        action, task_id = decision.get('action'), decision.get('task_id')
        choices = ('conflict', 'replay') if previous is not None else ('create', 'stopping', 'busy')
        if (set(decision) != {'action', 'task_id'} or action not in choices or not isinstance(task_id, str)
                or (action in ('replay', 'create') and not TASK_ID.fullmatch(task_id))
                or (action == 'replay' and task_id != evidence['existing_id'])
                or (action not in ('replay', 'create') and task_id)):
            raise TaskPolicyUnavailable()
    if action == 'conflict':
        raise TaskError('flash request ID was already used with different input', 409)
    if action == 'stopping':
        raise TaskError('collector is stopping', 503)
    if action == 'busy':
        raise TaskError('too many active tasks', 429)
    return action, task_id


def _source_queue_plan(operation, row, *, allow_release=True):
    queued = row['state'] == 'queued'
    unstarted = queued and row['outcome'] == 'not-issued' and not row['cleanup_uncertain']
    if operation == 'cancel':
        if row['requester'] not in ('web', row['actor']):
            return 'forbidden', '', '', 'keep'
        if unstarted and allow_release:
            return 'cancel', 'cancelled', 'not-issued', 'release-active'
        if queued or row['state'] == 'running':
            return 'signal', '', '', 'keep'
    elif queued:
        if row['cancel_requested']:
            return ('cancel', 'cancelled', 'not-issued', 'release-active') if unstarted else (
                'cancel', 'cancelled', 'unknown', 'keep')
        if not unstarted:
            raise TaskPolicyUnavailable()
        return 'start', 'running', 'not-issued' if row['tracks_outcome'] else 'issued', 'keep'
    return 'unchanged', '', '', 'keep'


def _queue_plan(operation, row):
    try:
        plan = _native_task_policy({'event': 'queue', 'queue': dict(row, operation=operation)})
    except TaskPolicyUnavailable:
        if operation != 'cancel':
            raise
        # Stopping is still safe if the native service is unavailable. Record
        # the request without assuming the adapter is absent or releasing it.
        return _source_queue_plan(operation, row, allow_release=False)
    if plan is None:
        return _source_queue_plan(operation, row)
    if set(plan) != {'action', 'state', 'outcome', 'hold'}:
        raise TaskPolicyUnavailable()
    action, state, outcome, hold = (plan[key] for key in ('action', 'state', 'outcome', 'hold'))
    queued = row['state'] == 'queued'
    unstarted = queued and row['outcome'] == 'not-issued' and not row['cleanup_uncertain']
    if operation == 'cancel' and row['requester'] not in ('web', row['actor']) and action != 'forbidden':
        raise TaskPolicyUnavailable()
    if action == 'start':
        allowed = operation == 'claim' and unstarted and not row['cancel_requested'] and (
            state == 'running' and outcome in ('not-issued', 'issued') and hold == 'keep')
    elif action == 'cancel':
        allowed = queued and (operation == 'cancel' or row['cancel_requested']) and state == 'cancelled' and (
            (outcome, hold) == ('unknown', 'keep') or (outcome, hold) == ('not-issued', 'release-active')
            and unstarted)
    else:
        allowed = (not state and not outcome and hold == 'keep' and (
            action == 'unchanged' or operation == 'cancel' and (
                action == 'forbidden' or action == 'signal' and (queued or row['state'] == 'running'))))
    if not allowed:
        raise TaskPolicyUnavailable()
    return action, state, outcome, hold


def _check_result_fields(value):
    if isinstance(value, dict):
        for key, item in value.items():
            if str(key).lower().replace('-', '_') in (
                    'password', 'ssh_password', 'token', 'authorization', 'cookie',
                    'client_secret', 'private_key'):
                raise TaskError('task results must not contain credentials')
            _check_result_fields(item)
    elif isinstance(value, list):
        for item in value:
            _check_result_fields(item)


def _check_transfer_progress(transfer):
    invalid = TaskError('invalid file transfer progress')
    if (not isinstance(transfer, dict)
            or set(transfer) - {'direction', 'source', 'destination', 'total_bytes', 'sha256', 'stages',
                               'failed_side', 'failed_operation'}
            or transfer.get('direction') not in ('copy', 'upload', 'download')):
        raise invalid
    total = transfer.get('total_bytes')
    if total is not None and (type(total) is not int or total < 0):
        raise invalid
    if 'sha256' in transfer and (not isinstance(transfer['sha256'], str)
                                 or not re.fullmatch(r'[a-f0-9]{64}', transfer['sha256'])):
        raise invalid
    if ('failed_side' in transfer and transfer['failed_side'] not in ('source', 'destination')
            or 'failed_operation' in transfer and transfer['failed_operation'] not in
            ('preparing', 'reading', 'writing', 'verifying')):
        raise invalid

    def timestamp(value):
        return type(value) in (int, float) and 0 <= value and math.isfinite(value)

    stages = transfer.get('stages')
    if not isinstance(stages, list) or not 1 <= len(stages) <= 6 or any(
            not isinstance(stage, dict) or set(stage) != {'phase', 'at'}
            or stage['phase'] not in ('checking', 'copying', 'uploading', 'downloading', 'verifying', 'completed')
            or not timestamp(stage['at']) for stage in stages):
        raise invalid
    for side in ('source', 'destination'):
        endpoint = transfer.get(side)
        if (not isinstance(endpoint, dict)
                or endpoint.get('state') not in ('waiting', 'running', 'complete', 'failed', 'cancelled', 'stopped')):
            raise invalid
        kind = endpoint.get('kind')
        expected_kind = 'host' if (side, transfer['direction']) in (('source', 'upload'), ('destination', 'download')) else 'board'
        if kind != expected_kind:
            raise invalid
        fields = {'device': 1024, 'serial': 100, 'connection_id': 80, 'path': 1024} if kind == 'board' else {'name': 255}
        allowed = {'kind', 'state', 'bytes', 'verified_bytes', 'started_at', 'finished_at', *fields}
        if kind == 'board':
            allowed.add('channel')
            if endpoint.get('channel') not in FILE_TRANSFER_CHANNELS or not all(name in endpoint for name in fields):
                raise invalid
        if side == 'destination':
            allowed.add('attempted_bytes')
        if (set(endpoint) - allowed or any(
                not isinstance(endpoint[name], str) or len(endpoint[name].encode()) > size
                for name, size in fields.items() if name in endpoint) or any(
                not timestamp(endpoint[name]) for name in ('started_at', 'finished_at') if name in endpoint)):
            raise invalid
        counts = ('verified_bytes', 'bytes', 'attempted_bytes') if side == 'destination' else ('verified_bytes', 'bytes')
        values = [endpoint.get(name) for name in counts]
        if (any(type(value) is not int or value < 0 or (total is not None and value > total) for value in values)
                or values != sorted(values)):
            raise invalid


def _encode_request_document(document):
    try:
        raw = json.dumps(document, sort_keys=True, separators=(',', ':'), allow_nan=False).encode()
    except (ValueError, TypeError, UnicodeError):
        raise TaskError('invalid task request input') from None
    if len(raw) > 65536:
        raise TaskError('task request input too large', 413)
    return raw


def _read_private_request_key(path):
    try:
        fd = os.open(path, os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0))
        with os.fdopen(fd, 'rb') as source:
            info = os.fstat(source.fileno())
            if (not stat.S_ISREG(info.st_mode) or info.st_size != 32
                    or os.name == 'posix' and (info.st_uid != os.geteuid() or info.st_mode & 0o077)):
                raise ValueError()
            key = source.read(33)
        if len(key) != 32:
            raise ValueError()
        return key
    except (OSError, ValueError):
        raise TaskError('private task request key is unavailable or not owner-only', 503) from None


class TaskStore:
    def __init__(self, store):
        self.store = store

    def request_digest(self, document):
        """Compare private request inputs without storing credentials or bare password hashes.

        The random HMAC key is separate from SQLite and must accompany a private
        runtime backup. Losing it with existing discrete requests fails closed.
        """
        raw = _encode_request_document(document)
        return hmac.new(self.request_key(), raw, hashlib.sha256).hexdigest()

    def request_key(self):
        """Initialize the key once, only when no original requests need it."""
        with self.store.lock:
            key = getattr(self.store, '_task_request_hmac_key', None)
            if key is None:
                key = self._request_key()
                self.store._task_request_hmac_key = key
        return key

    def _request_key(self):
        if self.store.path == ':memory:':
            return secrets.token_bytes(32)
        path = Path(self.store.path).with_name('.task-request-hmac.key')
        if not path.exists():
            placeholders = ','.join('?' for _ in DISCRETE_TASK_KINDS)
            if self.store.db.execute('SELECT 1 FROM flash_requests r JOIN tasks t ON t.id=r.task_id '
                                     'WHERE t.kind IN (' + placeholders + ') LIMIT 1',
                                     DISCRETE_TASK_KINDS).fetchone():
                raise TaskError('private task request key is missing; restore the original runtime key', 503)
            temporary = None
            try:
                fd, temporary = tempfile.mkstemp(prefix='.task-request-key-', dir=path.parent)
                with os.fdopen(fd, 'wb') as target:
                    target.write(secrets.token_bytes(32))
                    target.flush()
                    os.fsync(target.fileno())
                try:
                    # Publish a fully written owner-only key without replacing a
                    # concurrent initializer's key. A symlink is never followed.
                    os.link(temporary, path)
                except FileExistsError:
                    pass
                if os.name == 'posix':
                    directory = os.open(path.parent, os.O_RDONLY | getattr(os, 'O_DIRECTORY', 0))
                    try:
                        os.fsync(directory)
                    finally:
                        os.close(directory)
            except OSError:
                raise TaskError('private task request key could not be initialized', 503) from None
            finally:
                if temporary is not None:
                    try:
                        os.unlink(temporary)
                    except FileNotFoundError:
                        pass
        return _read_private_request_key(path)

    def _saved_request(self, actor, request_id):
        with self.store.lock:
            return self.store.db.execute('SELECT input_digest,task_id FROM flash_requests '
                                         'WHERE actor=? AND request_id=?', (actor, request_id)).fetchone()

    def find_request(self, actor, request_id, input_digest=None):
        from .flash_store import validate_request
        validate_request(request_id, input_digest if input_digest is not None else '0' * 64)
        row = self._saved_request(actor, request_id)
        if row is not None and input_digest is not None and not hmac.compare_digest(row['input_digest'], input_digest):
            raise TaskError('task request ID was already used with different input', 409)
        return row['task_id'] if row else None

    def create(self, kind, actor, client_id, targets, request_id=None, input_digest=None, flash_target=None, *, task_id=None):
        if not all(isinstance(value, str) and value and len(value) <= 80 for value in (kind, actor)):
            raise TaskError('invalid task kind or actor')
        if not isinstance(client_id, str) or len(client_id) > 80:
            raise TaskError('invalid task client')
        if not isinstance(targets, list) or not 1 <= len(targets) <= 8:
            raise TaskError('tasks require 1–8 connection targets')
        normalized = set()
        for target in targets:
            if not isinstance(target, dict) or set(target) != {'serial', 'connection_id'}:
                raise TaskError('invalid task target')
            serial, connection = target['serial'], target['connection_id']
            if (not isinstance(serial, str) or len(serial.encode()) > 100
                    or not isinstance(connection, str) or not connection or len(connection) > 80):
                raise TaskError('invalid task identity')
            normalized.add((serial, connection))
        task_id, now = _task_identifier(task_id), time.time()
        with self.store.lock, self.store.db:
            if request_id is not None:
                from .flash_store import validate_request
                validate_request(request_id, input_digest)
            if flash_target is not None:
                target_id, generation = flash_target
                row = self.store.db.execute('SELECT generation,present,serial FROM flash_targets WHERE id=?', (target_id,)).fetchone()
                if (len(normalized) != 1 or row is None or not row['present'] or row['generation'] != generation
                        or (row['serial'] or '') != next(iter(normalized))[0]):
                    raise TaskError('flash USB target generation changed', 409)
            self.store.db.execute('INSERT INTO tasks VALUES (?,?,?,?,?,?,?,?,?,?,?)',
                                  (task_id, kind, actor, client_id if actor == 'web' else '',
                                   'queued', '{}', json.dumps({_OUTCOME_FIELD: 'not-issued'}), '', now, now, 0))
            self.store.db.executemany('INSERT INTO task_targets VALUES (?,?,?)',
                                     [(task_id, serial, connection) for serial, connection in normalized])
            if flash_target is not None:
                self.store.db.execute('INSERT INTO task_flash_targets VALUES(?,?,?)', (task_id, *flash_target))
                if row['serial']:
                    self.store.db.execute('INSERT INTO task_board_targets VALUES(?,?)', (task_id, row['serial']))
            if request_id is not None:
                self.store.db.execute('INSERT INTO flash_requests VALUES (?,?,?,?)',
                                      (actor, request_id, input_digest, task_id))
        return task_id

    def create_board(self, kind, actor, client_id, serial, request_id, input_digest,
                     details, resources, connection_id=None, *, initial_state='queued',
                     resource_state='active', error='', target_id=None, target_generation=None, task_id=None):
        """Atomically bind one execution, idempotency key and durable resource holds."""
        from .flash_store import encode_document, validate_request
        validate_request(request_id, input_digest)
        if kind not in ('flash', 'flash-inspect', 'ram-boot', 'board-test', 'adb-command', 'ssh-command', 'team-plan') or not isinstance(actor, str) or not actor or len(actor) > 80:
            raise TaskError('invalid board task kind or actor')
        if not isinstance(client_id, str) or len(client_id) > 80:
            raise TaskError('invalid board task client')
        if not isinstance(serial, str) or len(serial.encode()) > 100 or not (serial or target_id):
            raise TaskError('invalid board task serial')
        if target_id is not None:
            if (not isinstance(target_id, str) or not target_id or len(target_id) > 80
                    or not isinstance(target_generation, str) or not target_generation or len(target_generation) > 80):
                raise TaskError('automatic flash targets require a valid target and USB generation')
        elif target_generation is not None:
            raise TaskError('USB generation requires a flash target')
        if not serial and connection_id is not None:
            raise TaskError('unidentified USB target cannot carry a UART connection')
        if connection_id is not None and (not isinstance(connection_id, str) or not connection_id
                                           or len(connection_id) > 80):
            raise TaskError('invalid board task connection snapshot')
        if ((initial_state, resource_state) not in (('queued', 'active'), ('failed', 'recovery'))
                or not isinstance(error, str) or len(error) > 2048):
            raise TaskError('invalid board task initial state')
        encoded = encode_document(details)
        task_id, now = _task_identifier(task_id), time.time()
        with self.store.lock, self.store.db:
            if target_id and initial_state == 'queued' and not self.store.db.in_transaction:
                # Seal the generation check and task/hold inserts against a
                # concurrent refresh on another registry connection.
                self.store.db.execute('BEGIN IMMEDIATE')
            if serial and self.store.db.execute('SELECT serial FROM boards WHERE serial=?', (serial,)).fetchone() is None:
                raise TaskError('flash board is not registered', 404)
            if target_id:
                target = self.store.db.execute('SELECT generation,serial,present FROM flash_targets WHERE id=?',
                                               (target_id,)).fetchone()
                if (target is None or initial_state == 'queued' and (
                        target['generation'] != target_generation
                        or (target['serial'] or '') != serial or not target['present'])):
                    raise TaskError('flash USB target generation or identity changed', 409)
            self.store.db.execute('INSERT INTO tasks VALUES(?,?,?,?,?,?,?,?,?,?,?)',
                (task_id, kind, actor, client_id if actor == 'web' else '', initial_state, '{}',
                 json.dumps({_OUTCOME_FIELD: 'not-issued' if initial_state == 'queued' else 'unknown'}), error, now, now, 0))
            if serial:
                self.store.db.execute('INSERT INTO task_board_targets VALUES(?,?)', (task_id, serial))
            if target_id:
                self.store.db.execute('INSERT INTO task_flash_targets VALUES(?,?,?)',
                                      (task_id, target_id, target_generation))
            if connection_id is not None:
                self.store.db.execute('INSERT INTO task_targets VALUES(?,?,?)', (task_id, serial, connection_id))
            self.store.db.execute('INSERT INTO flash_requests VALUES(?,?,?,?)',
                                  (actor, request_id, input_digest, task_id))
            self.store.db.execute('INSERT INTO flash_details VALUES(?,?,0)', (task_id, encoded))
            self.store.db.executemany('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                [(resource, task_id, resource_state, now) for resource in resources])
        return task_id

    def get(self, task_id):
        if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
            raise TaskError('task not found', 404)
        with self.store.lock:
            row = self.store.db.execute('SELECT * FROM tasks WHERE id=?', (task_id,)).fetchone()
            if row is None:
                raise TaskError('task not found', 404)
            record = dict(row)
            request = self.store.db.execute('SELECT request_id FROM flash_requests WHERE task_id=?',
                                            (task_id,)).fetchone()
            record['request_id'] = request[0] if request else None
            record['targets'] = [dict(target) for target in self.store.db.execute(
                'SELECT t.serial,t.connection_id,c.serial AS resolved_serial FROM task_targets t '
                'LEFT JOIN connection_identities c ON c.connection_id=t.connection_id '
                'WHERE task_id=? ORDER BY t.serial,t.connection_id',
                (task_id,))]
            board_targets = [row[0] for row in self.store.db.execute(
                'SELECT serial FROM task_board_targets WHERE task_id=? ORDER BY serial', (task_id,))]
            if board_targets:
                record['board_targets'] = board_targets
            flash_targets = [dict(target) for target in self.store.db.execute(
                'SELECT target_id,generation FROM task_flash_targets WHERE task_id=? ORDER BY target_id', (task_id,))]
            if flash_targets:
                record['flash_targets'] = flash_targets
            detail = self.store.db.execute('SELECT document FROM flash_details WHERE task_id=?',
                                            (task_id,)).fetchone()
            if detail and record['kind'] not in FILE_TRANSFER_TASK_KINDS:
                from .flash_store import FlashStore
                record['flash'] = FlashStore(self.store).public_details(task_id)
        for target in record['targets']:
            if target['resolved_serial'] is None:
                del target['resolved_serial']
        record['progress'] = json.loads(record['progress'])
        record['result'] = json.loads(record['result']) if record['result'] is not None else None
        if isinstance(record['result'], dict):
            record['outcome'] = record['result'].pop(_OUTCOME_FIELD, 'unknown')
            if not record['result']:
                record['result'] = None
        else:
            record['outcome'] = 'not-issued' if record['state'] == 'queued' else 'unknown'
        record['cancel_requested'] = bool(record['cancel_requested'])
        return record

    def list(self, actor=None, serials=None, limit=20, offset=0, connection_id=None, target_serial=None,
             target_id=None, flash_history=False, file_transfer_history=False, connection_scope=False, hide_batches=False):
        if type(limit) is not int or not 1 <= limit <= 100 or type(offset) is not int or offset < 0:
            raise TaskError('invalid task pagination')
        if target_id is not None and (not isinstance(target_id, str)
                                      or not re.fullmatch(r'[0-9a-f]{24}', target_id)):
            raise TaskError('invalid flash target filter')
        clauses, arguments = [], []
        if hide_batches:
            clauses.append("(kind!='hardware-enter-download' OR (json_extract(result,'$.operation') IS NOT 'identify-batch' "
                           "AND NOT EXISTS (SELECT 1 FROM flash_details d WHERE d.task_id=tasks.id "
                           "AND json_type(d.document,'$.identify_batch')='object')))")
            clauses.append("(kind!='flash-inspect' OR NOT EXISTS (SELECT 1 FROM flash_details d "
                           "JOIN flash_requests r ON r.task_id=d.task_id WHERE d.task_id=tasks.id "
                           "AND r.request_id GLOB ('identify-usb-'||json_extract(d.document,'$.parent_task_id')||'-slot[0-3]')))")
        if flash_history:
            clauses.append("kind IN ('flash','flash-inspect','flash-preview','ram-boot')")
        if file_transfer_history:
            clauses.append('kind IN (?, ?, ?)')
            arguments.extend(FILE_TRANSFER_TASK_KINDS)
        if actor is not None:
            clauses.append('actor=?')
            arguments.append(actor)
        # Resolved identity is separate from immutable submission snapshots.
        # Legacy one-target identify results remain readable without inventing a
        # connection mapping during upgrade; multi-target results never widen scope.
        effective = ("COALESCE((SELECT serial FROM connection_identities c WHERE c.connection_id=t.connection_id),"
                     "NULLIF(t.serial,''),CASE WHEN tasks.kind='identify' AND "
                     "(SELECT COUNT(*) FROM task_targets WHERE task_id=tasks.id)=1 "
                     "THEN json_extract(tasks.result,'$.serial') END,'')")
        if serials is not None:
            if not serials:
                return []
            placeholders = ','.join('?' for _ in serials)
            clauses.append('NOT EXISTS (SELECT 1 FROM task_targets t WHERE t.task_id=tasks.id AND '
                           + effective + ' NOT IN (' + placeholders + '))')
            arguments.extend(serials)
            # An unbound download attachment has no board grant, even if its
            # historical target lists are otherwise empty (all([]) is unsafe).
            clauses.append('NOT EXISTS (SELECT 1 FROM task_flash_targets f WHERE f.task_id=tasks.id '
                           'AND NOT EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id))')
            clauses.append('NOT EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=tasks.id '
                           'AND b.serial NOT IN (' + placeholders + '))')
            arguments.extend(serials)
        if target_serial is not None:
            if not isinstance(target_serial, str) or not target_serial or len(target_serial.encode()) > 100:
                raise TaskError('invalid task target serial')
            clauses.append('(EXISTS (SELECT 1 FROM task_targets t WHERE t.task_id=tasks.id AND '
                           + effective + '=?) OR EXISTS (SELECT 1 FROM task_board_targets b '
                           'WHERE b.task_id=tasks.id AND b.serial=?))')
            arguments.extend((target_serial, target_serial))
        if connection_id is not None:
            if not isinstance(connection_id, str) or not connection_id or len(connection_id) > 80:
                raise TaskError('invalid task connection')
            clauses.append('EXISTS (SELECT 1 FROM task_targets WHERE task_id=tasks.id AND connection_id=?)')
            arguments.append(connection_id)
            if connection_scope:
                clauses.append('NOT EXISTS (SELECT 1 FROM task_targets WHERE task_id=tasks.id AND connection_id!=?)')
                arguments.append(connection_id)
        if target_id is not None:
            clauses.append('EXISTS (SELECT 1 FROM task_flash_targets f WHERE f.task_id=tasks.id AND target_id=?)')
            arguments.append(target_id)
        where = ' WHERE ' + ' AND '.join(clauses) if clauses else ''
        with self.store.lock:
            ids = [row[0] for row in self.store.db.execute(
                'SELECT id FROM tasks' + where + ' ORDER BY created DESC,id DESC LIMIT ? OFFSET ?',
                (*arguments, limit, offset))]
            return [self.get(task_id) for task_id in ids]

    def titanx_case_receipts(self, serial, job_id, case_code, round_number, kind='adb-command', *, reservation=None):
        # Match completed or incomplete commands from the original board.
        # Include steps shared by the job, and the selected case and round.
        root = {'adb-command': '$.adb_receipt', 'ssh-command': '$.ssh_receipt', 'serial-command': '$.serial_receipt'}[kind]
        condition = f"json_extract(t.result, '{root}.titanx.job_id') = ?"
        args = (job_id,)
        if reservation:
            lease, actor, start, end = reservation
            condition = (f"json_extract(t.result, '{root}.titanx.job_id') IS NULL AND "
                         f"json_extract(t.result, '{root}.reservation_id') = ? AND "
                         f"(json_extract(t.result, '{root}.stdin_sha256') IS NULL OR "
                         f"json_extract(t.result, '{root}.stdin_role') = 'command') AND "
                         "t.actor=? AND t.created BETWEEN ? AND ?")
            args = (lease, actor, start, end)
        with self.store.lock:
            rows = self.store.db.execute(f"""
                SELECT t.id, t.state, t.created,
                       json_extract(t.result, '{root}.exit_code') AS exit_code,
                       json_extract(t.result, '{root}.titanx.command_id') AS command_id,
                       json_extract(t.result, '{root}.titanx.case_code') AS case_code,
                       json_extract(t.result, '{root}.titanx.round') AS round
                FROM tasks t
                WHERE t.kind = ?
                  AND (EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=?)
                       OR EXISTS (SELECT 1 FROM task_targets d WHERE d.task_id=t.id AND d.serial=?))
                  AND ({condition})
                  AND (json_extract(t.result, '{root}.titanx.case_code') IS NULL
                       OR upper(json_extract(t.result, '{root}.titanx.case_code')) = upper(?))
                  AND (json_extract(t.result, '{root}.titanx.round') IS NULL
                       OR json_extract(t.result, '{root}.titanx.round') = ?)
                ORDER BY t.created DESC, t.id DESC
                LIMIT 20
                """, (kind, serial, serial, *args, case_code, round_number)).fetchall()
            return [dict(row) for row in rows]

    def case_script_upload(self, serial, actor, path, start, end):
        # Uploads precede execution and share its generated, per-run remote path.
        prefix = "file='" + path + "'\n"
        with self.store.lock:
            rows = self.store.db.execute("""
                WITH uploads AS (
                    SELECT t.id,t.kind,t.created,t.state,json_extract(t.result,'$._task_outcome') AS outcome,
                        coalesce(json_extract(t.result,'$.adb_receipt'),
                                 json_extract(t.result,'$.ssh_receipt'),
                                 json_extract(t.result,'$.serial_receipt')) AS receipt
                    FROM tasks t WHERE t.actor=? AND t.created BETWEEN ? AND ?
                    AND t.kind IN ('adb-command','ssh-command','serial-command')
                    AND (EXISTS (SELECT 1 FROM task_board_targets b WHERE b.task_id=t.id AND b.serial=?)
                         OR EXISTS (SELECT 1 FROM task_targets d WHERE d.task_id=t.id AND d.serial=?)))
                SELECT * FROM uploads WHERE instr(json_extract(receipt,'$.command'), ?) = 1
                AND json_extract(receipt,'$.stdin_sha256') IS NOT NULL
                ORDER BY created DESC LIMIT 2""", (actor, start, end, serial, serial, prefix)).fetchall()
        if len(rows) == 1:
            row = rows[0]
            receipt = json.loads(row['receipt'])
            script = {key: receipt[key] for key in ('stdin_sha256', 'stdin_size', 'script_preview') if key in receipt}
            script['upload'] = {**{key:row[key] for key in ('id','kind','created','state','outcome')},
                **{key:receipt.get(key) for key in ('command','identity_channel','exit_code','stdout','stderr',
                    'stdout_truncated_bytes','stderr_truncated_bytes')}, 'path':path}
            if 'script_preview' not in script and 0 < script.get('stdin_size', 0) <= 65536:
                with self.store.lock:
                    saved = self.store.db.execute("""
                        SELECT json_extract(t.result,'$.adb_receipt.script_preview')
                        FROM task_board_targets b JOIN tasks t ON t.id=b.task_id
                        WHERE b.serial=? AND t.kind='adb-command' AND t.actor=?
                        AND json_extract(t.result,'$.adb_receipt.stdin_sha256')=?
                        AND json_extract(t.result,'$.adb_receipt.script_preview') IS NOT NULL LIMIT 1
                        """, (serial, actor, script.get('stdin_sha256'))).fetchone()
                if saved and hashlib.sha256(saved[0].encode()).hexdigest() == script['stdin_sha256']:
                    script.update(script_preview=saved[0], matched_digest=True)
            return script
        return {}

    @staticmethod
    def visible_serial(task, serial):
        if task.get('board_targets'):
            return all(value == serial for value in task['board_targets'])
        if task.get('flash_targets'):
            return False
        targets = task['targets']
        if len(targets) == 1 and not targets[0]['serial'] and 'resolved_serial' not in targets[0]:
            return task['kind'] == 'identify' and (task.get('result') or {}).get('serial') == serial
        return all(target.get('resolved_serial', target['serial']) == serial for target in targets)

    def update(self, task_id, state=None, progress=None, result=None, error='', outcome=None, *,
               _event=None, _cancelled=False, _entered=False):
        if state is not None and state not in ('running', 'completed', 'failed', 'cancelled'):
            raise TaskError('invalid task state')
        if progress is not None:
            if not isinstance(progress, dict):
                raise TaskError('invalid task progress')
            counts, labels = {'done', 'total'}, {'phase'}
            if progress.get('phase') == 'writing':
                counts.update(('partition_done', 'partition_total', 'bytes_per_second', 'step_started_ms'))
                labels.update(('component', 'storage', 'partition'))
            elif progress.get('phase') == 'writing-nor':
                labels.add('partition')
            for key in ('channel', 'source_channel', 'destination_channel'):
                if key in progress:
                    if progress[key] not in FILE_TRANSFER_CHANNELS:
                        raise TaskError('invalid file transfer channel')
                    labels.add(key)
            if set(progress) - counts - labels - {'stages', 'stream', 'transfer'}:
                raise TaskError('invalid task progress')
            if 'transfer' in progress:
                _check_transfer_progress(progress['transfer'])
            if 'stream' in progress:
                stream = progress['stream']
                phases = {'read': ('streaming-image',), 'write': ('writing-gpt', 'writing', 'writing-nor')}
                if not isinstance(stream, dict) or set(stream) - set(phases) or any(
                        not isinstance(sample, dict) or set(sample) - {'phase', 'done', 'total', 'partition', 'bytes_per_second', 'step_started_ms'}
                        or sample.get('phase') not in phases[kind]
                        or type(sample.get('done')) is not int or type(sample.get('total')) is not int
                        or not 0 <= sample['done'] <= sample['total']
                        or ('bytes_per_second' in sample and (
                            type(sample['bytes_per_second']) is not int or sample['bytes_per_second'] <= 0))
                        or ('step_started_ms' in sample and (
                            sample['phase'] != 'writing-nor' or type(sample['step_started_ms']) is not int or sample['step_started_ms'] <= 0))
                        or ('partition' in sample and (not isinstance(sample['partition'], str)
                            or len(sample['partition']) > 160)) for kind, sample in stream.items()):
                    raise TaskError('invalid task stream progress')
            if 'stages' in progress:
                stages = progress['stages']
                if not isinstance(stages, list) or not 1 <= len(stages) <= 16 or any(
                        not isinstance(stage, dict) or set(stage) - {'phase', 'at_ms', 'endpoint'}
                        or not isinstance(stage.get('phase'), str) or not 1 <= len(stage['phase']) <= 80
                        or type(stage.get('at_ms')) is not int or stage['at_ms'] < 0
                        or ('endpoint' in stage and (not isinstance(stage['endpoint'], str)
                            or not re.fullmatch(r'[A-Za-z0-9.:_%\-]{1,80}', stage['endpoint']))) for stage in stages):
                    raise TaskError('invalid task progress stages')
            for name in counts:
                if name in progress and (type(progress[name]) is not int or progress[name] < 0):
                    raise TaskError('invalid task progress count')
            for name in labels:
                if name in progress and (not isinstance(progress[name], str) or len(progress[name]) > 160):
                    raise TaskError('invalid task progress label')
        if outcome is not None and outcome not in OUTCOMES:
            raise TaskError('invalid physical outcome')
        if isinstance(result, dict) and _OUTCOME_FIELD in result:
            raise TaskError('reserved task result field')
        encoded = json.dumps(result, allow_nan=False) if result is not None else None
        if encoded and len(encoded.encode()) > 65536:
            raise TaskError('task result too large')
        if encoded:
            _check_result_fields(json.loads(encoded))
        with self.store.lock, self.store.db:
            row = self.store.db.execute('SELECT kind,state,result,cancel_requested FROM tasks WHERE id=?',
                                        (task_id,)).fetchone()
            issue = _event == 'issue'
            if row is None or not issue and row['state'] not in ('queued', 'running'):
                return False
            old = json.loads(row['result']) if row['result'] is not None else {}
            old_outcome = old.get(_OUTCOME_FIELD, 'unknown') if isinstance(old, dict) else 'unknown'
            if issue:
                _authorize_issue(row)
                outcome = 'issued'
            elif _event:
                transition = _task_decision(_event, row, old, cancelled=_cancelled, entered=_entered)
                state, outcome = transition['state'], transition['outcome']
            if outcome is not None or encoded is not None:
                # Keep physical outcome independent of the adapter's business
                # result, including when failure metadata is written later.
                merged = json.loads(encoded) if encoded is not None else old
                if not isinstance(merged, dict):
                    raise TaskError('task result must be an object')
                merged[_OUTCOME_FIELD] = outcome if outcome is not None else old_outcome
                encoded = json.dumps(merged, allow_nan=False)
                if len(encoded.encode()) > 65536:
                    raise TaskError('task result too large')
            assignments, values = ['updated=?'], [time.time()]
            for field, value in (('state', state), ('progress', json.dumps(progress) if progress is not None else None),
                                 ('result', encoded)):
                if value is not None:
                    assignments.append(field + '=?'); values.append(value)
            if state in ('failed', 'cancelled'):
                assignments.append('error=?'); values.append(str(error)[:2048])
            statement = 'UPDATE tasks SET ' + ','.join(assignments) + ' WHERE id=?'
            if issue:
                changed = self.store.db.execute(statement + " AND state='running' AND cancel_requested=0 AND result IS ?",
                                                (*values, task_id, row['result'])).rowcount
                if not changed:
                    current = self.store.db.execute('SELECT cancel_requested FROM tasks WHERE id=?',
                                                    (task_id,)).fetchone()
                    if current and current['cancel_requested']:
                        raise TaskCancelled('task cancelled')
                    raise TaskError('task changed before dispatch', 409)
                return True
            return bool(self.store.db.execute(statement + " AND state IN ('queued','running')",
                                              (*values, task_id)).rowcount)

    def advance(self, task_id, event, *, result=None, error='', cancelled=False, entered=False):
        return self.update(task_id, result=result, error=error, _event=event,
                           _cancelled=cancelled, _entered=entered)

    def issue(self, task_id, result=None):
        if not self.update(task_id, result=result, _event='issue'):
            raise TaskError('task not found before dispatch', 404)

    def fail_without_policy(self, task_id, error, cancelled, entered):
        with self.store.lock:
            record = self.get(task_id)
            existing = record['outcome']
            result = record['result'] or {}
            uncertain = (isinstance(result, dict) and result.get('cleanup_confirmed') is False) or (
                record['state'] == 'queued' and existing != 'not-issued')
            return self.update(task_id, state='cancelled' if cancelled else 'failed', error=error,
                               outcome='not-issued' if not uncertain and (not entered or existing == 'not-issued') else 'unknown')

    def release_after_worker(self, task_id, entered):
        with self.store.lock:
            row = self.store.db.execute('SELECT kind,state,result FROM tasks WHERE id=?', (task_id,)).fetchone()
            if row is None:
                return False
            result = json.loads(row['result']) if row['result'] else {}
            try:
                return _task_decision('cleanup', row, result, entered=entered)['hold'] == 'release'
            except TaskPolicyUnavailable:
                # No adapter ran when its wrapper was never entered.
                return not entered and isinstance(result, dict) and result.get(_OUTCOME_FIELD) == 'not-issued' and (
                    result.get('cleanup_confirmed') is not False)

    def _schedule(self, task_id, operation, *, requester='', tracks=False):
        if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
            raise TaskError('task not found', 404)
        with self.store.lock, self.store.db:
            while True:
                row = self.store.db.execute('SELECT actor,state,result,cancel_requested FROM tasks WHERE id=?',
                                            (task_id,)).fetchone()
                if row is None:
                    raise TaskError('task not found', 404)
                result = json.loads(row['result']) if row['result'] is not None else {}
                result = result if isinstance(result, dict) else {}
                saved_outcome = result.get(_OUTCOME_FIELD)
                action, state, outcome, hold = _queue_plan(operation, {
                    'state': row['state'], 'outcome': saved_outcome if saved_outcome in OUTCOMES else 'unknown',
                    'actor': row['actor'], 'requester': requester, 'cancel_requested': bool(row['cancel_requested']),
                    'tracks_outcome': tracks, 'cleanup_uncertain': result.get('cleanup_confirmed') is False,
                })
                if action == 'forbidden':
                    raise TaskError('cannot cancel another actor task', 403)
                if action == 'unchanged':
                    return False
                expected = (task_id, row['state'], row['result'], row['cancel_requested'])
                where = ' WHERE id=? AND state=? AND result IS ? AND cancel_requested=?'
                now = time.time()
                if action == 'signal':
                    changed = self.store.db.execute('UPDATE tasks SET cancel_requested=1,updated=?' + where,
                                                    (now, *expected)).rowcount
                else:
                    result[_OUTCOME_FIELD] = outcome
                    cancelled = action == 'cancel'
                    changed = self.store.db.execute(
                        'UPDATE tasks SET state=?,result=?,error=?,cancel_requested=?,updated=?' + where,
                        (state, json.dumps(result, allow_nan=False), 'task cancelled' if cancelled else '',
                         int(cancelled), now, *expected)).rowcount
                if not changed:
                    continue
                if hold == 'release-active':
                    self.store.db.execute("DELETE FROM flash_resource_holds WHERE task_id=? AND state='active'", (task_id,))
                return action == 'start' if operation == 'claim' else True

    def claim(self, task_id, tracks=False):
        return self._schedule(task_id, 'claim', tracks=tracks)

    def request_cancel(self, task_id, actor='web'):
        return self._schedule(task_id, 'cancel', requester=actor)

    def retain_cleanup_failure(self, task_id, serial):
        """Retain the existing board resource when process shutdown is unproven.

        No flash details or synthetic flash task are created. Human recovery may
        append a recovery_confirmation later; the failed cleanup fact remains.
        """
        if not isinstance(serial, str) or not serial or len(serial.encode()) > 100:
            raise TaskError('cleanup recovery requires a board serial')
        with self.store.lock, self.store.db:
            row = self.store.db.execute('SELECT result FROM tasks WHERE id=?', (task_id,)).fetchone()
            if row is None:
                raise TaskError('task not found', 404)
            result = json.loads(row['result']) if row['result'] else {}
            if not isinstance(result, dict):
                result = {}
            result.update(cleanup_confirmed=False, **{_OUTCOME_FIELD: 'unknown'})
            now = time.time()
            self.store.db.execute('UPDATE tasks SET result=?,updated=? WHERE id=?',
                                  (json.dumps(result), now, task_id))
            # Never steal a resource retained by another operation. Its hold
            # still blocks the board; this task's cleanup flag independently
            # prevents a false actor-stopped acknowledgement.
            self.store.db.execute('INSERT OR IGNORE INTO flash_resource_holds VALUES(?,?,?,?)',
                                  ('board:' + serial, task_id, 'recovery', now))

    def recover(self):
        with self.store.lock, self.store.db:
            rows = self.store.db.execute("""SELECT id,kind,state,result FROM tasks
                WHERE state IN ('queued','running') OR (state='interrupted'
                    AND kind IN ('adb-command','ssh-command')
                    AND id IN (SELECT task_id FROM flash_resource_holds))""").fetchall()
            count = 0
            now = time.time()
            for row in rows:
                result = json.loads(row['result']) if row['result'] else {}
                if not isinstance(result, dict):
                    result = {}
                reason = 'collector restarted; execution outcome may be partial; not automatically replayed'
                try:
                    decision = _task_decision('restart', row, result)
                except TaskPolicyUnavailable:
                    # Keep all unresolved holds if the packaged decision worker is unavailable.
                    restore_serial = row['kind'] == 'serial-command' and result.get('cleanup_confirmed') is False
                    decision = {'outcome': 'not-issued' if result.get(_OUTCOME_FIELD) == 'not-issued' else 'unknown',
                                'hold': 'restore' if restore_serial else 'keep'}
                    reason += '. Native task policy unavailable, unfinished operations require review.'
                if row['state'] != 'interrupted':
                    result[_OUTCOME_FIELD] = decision['outcome']
                    self.store.db.execute("UPDATE tasks SET state='interrupted',result=?,updated=?,error=? WHERE id=?",
                                          (json.dumps(result), now, reason, row['id']))
                    count += 1
                if decision['hold'] == 'restore':
                    self.store.db.execute(
                        "INSERT OR IGNORE INTO flash_resource_holds "
                        "SELECT 'board:' || serial, task_id, 'recovery', ? FROM task_targets "
                        "WHERE task_id=? AND serial<>''", (now, row['id']))
                elif decision['hold'] == 'release':
                    self.store.db.execute('DELETE FROM flash_resource_holds WHERE task_id=?', (row['id'],))
            self.store.db.execute("UPDATE flash_resource_holds SET state='recovery',updated=? "
                                  "WHERE task_id IN (SELECT id FROM tasks WHERE state='interrupted')", (now,))
            return count


class TaskContext:
    def __init__(self, task_id, store, actor_check=None, tracks_outcome=False):
        self.id, self.store = task_id, store
        self.actor_check, self.tracks_outcome = actor_check, tracks_outcome
        self.cancelled = threading.Event()
        self._lock, self._hooks = threading.Lock(), []
        self._stages = []
        self.identifying_connection = None

    def check(self):
        if self.cancelled.is_set():
            raise TaskCancelled('task cancelled')
        if self.actor_check is not None:
            self.actor_check()

    def mark_outcome(self, outcome):
        self.store.update(self.id, outcome=outcome)

    def issued(self, result=None):
        """Persist before entering a transport: loss of receipt must remain unknown."""
        self.check()
        self.store.issue(self.id, result=result)

    def retain_cleanup_failure(self, serial):
        self.store.retain_cleanup_failure(self.id, serial)

    def progress(self, done, total, phase='', **details):
        self.check()
        self._progress(done, total, phase, details)

    def record_progress(self, done, total, phase='', **details):
        # Store what has already happened even when cancellation arrived.
        self._progress(done, total, phase, details)

    def stage(self, phase, endpoint=None, *, done=0, total=0):
        # A receipt can arrive as cancellation is requested. Recording what
        # reached this point does not grant permission to continue the work.
        step = {'phase': phase, 'at_ms': time.time_ns() // 1_000_000}
        if isinstance(endpoint, str) and re.fullmatch(r'[A-Za-z0-9.:_%\-]{1,80}', endpoint):
            step['endpoint'] = endpoint
        self._stages.append(step)
        del self._stages[:-16]
        self._progress(done, total, phase, {})

    def _progress(self, done, total, phase, details):
        if self._stages:
            details = dict(details, stages=self._stages)
        self.store.update(self.id, progress=dict(details, done=done, total=total, phase=phase))

    def on_cancel(self, hook):
        with self._lock:
            immediate = self.cancelled.is_set()
            if not immediate:
                self._hooks.append(hook)
        if immediate:
            hook()

    def cancel(self):
        with self._lock:
            self.cancelled.set()
            hooks, self._hooks = self._hooks, []
        for hook in hooks:
            try:
                hook()
            except Exception:
                # Cancellation remains requested even if a transport already closed.
                pass


class TaskManager:
    def __init__(self, store, max_active=4, *, registry_owner=None):
        if type(max_active) is not int or max_active < 1:
            raise TaskError('invalid worker limit')
        self.registry_owner = registry_owner
        if registry_owner is None:
            self.store = self._desktop_store = self.transfer_store = TaskStore(store)
        else:
            if store is not None:
                raise ValueError('native task runtime cannot attach a Python registry')
            registry_owner.claim_task_runtime()
            self._desktop_store = self.transfer_store = None
            if getattr(registry_owner, 'supports_transfer', False):
                from .native_transfer_tasks import NativeTransferTaskStore
                self.transfer_store = NativeTransferTaskStore(registry_owner)
            if registry_owner.supports_desktop:
                from .native_desktop_tasks import NativeDesktopTaskStore
                self._desktop_store = NativeDesktopTaskStore(registry_owner)
            if registry_owner.supports_board:
                from .native_board_tasks import NativeBoardTaskStore
                self.store = NativeBoardTaskStore(registry_owner)
            else:
                self.store = self._desktop_store
        self.max_active = max_active
        self._lock, self._active = threading.RLock(), {}
        self._closing = False
        self.agent_grants = None
        if registry_owner is None:
            self.store.recover()

    def _check_actor(self, actor):
        if self.agent_grants is not None:
            self.agent_grants.check_actor(actor)

    def _execution_runner(self, run, actor, client_id):
        """Hook for the existing execution coordinator to capture request context."""
        hook = getattr(self, 'execution_runner', None)
        return hook(run, actor, client_id) if hook is not None else run

    def _admit(self, actor, request_id, input_digest, *, require_request=False):
        previous = None
        if require_request or request_id is not None:
            from .flash_store import validate_request
            validate_request(request_id, input_digest)
            previous = self.store._saved_request(actor, request_id)
        else:
            input_digest = None
        action, task_id = _task_admission(len(self._active), self.max_active, self._closing, previous, input_digest)
        self._check_actor(actor)
        return action, task_id

    def start(self, kind, actor, client_id, targets, run, *, request_id=None, input_digest=None,
              tracks_outcome=False, flash_target=None):
        if not callable(run):
            raise TaskError('task runner must be callable')
        with self._lock:
            self._check_actor(actor)
            context_store = self._desktop_store
            if self.registry_owner is None:
                action, task_id = self._admit(actor, request_id, input_digest)
                if action == 'replay':
                    return self.store.get(task_id)
                run = self._execution_runner(run, actor, client_id)
                self.store.create(kind, actor, client_id, targets, request_id, input_digest, flash_target, task_id=task_id)
            else:
                args = (actor, client_id, targets, request_id, input_digest,
                        len(self._active), self.max_active, self._closing)
                if flash_target is not None or (not tracks_outcome and kind != 'image-download'):
                    raise TaskError('task kind is not supported by the native registry runtime', 503)
                if kind == 'image-download' and self.registry_owner.supports_board:
                    from .native_image_download import NativeImageDownloadStore
                    context_store = NativeImageDownloadStore(self.registry_owner)
                    task_id, replayed = context_store.accept(*args)
                elif kind == 'image-prepare' and self.registry_owner.supports_board:
                    from .native_image_preparation import NativeImagePreparationStore
                    context_store = NativeImagePreparationStore(self.registry_owner)
                    task_id, replayed = context_store.accept(*args)
                elif kind in FILE_TRANSFER_TASK_KINDS and self.transfer_store is not None:
                    context_store = self.transfer_store
                    task_id, replayed = context_store.accept(kind, *args)
                elif kind == 'desktop-input' and self._desktop_store is not None:
                    task_id, replayed = context_store.accept(*args)
                else:
                    raise TaskError('task kind is not supported by the native registry runtime', 503)
                if replayed:
                    return self.store.get(task_id)
                try:
                    run = self._execution_runner(run, actor, client_id)
                except Exception:
                    self._record_failure(task_id, 'worker could not start', False, False, store=context_store)
                    raise
            context = TaskContext(task_id, context_store, lambda: self._check_actor(actor), tracks_outcome)
            if kind == 'identify':
                context.identifying_connection = targets[0].get('connection_id') or '*'
            worker = threading.Thread(target=self._run, args=(context, run), daemon=True)
            self._active[task_id] = (context, worker)
            try:
                worker.start()
            except Exception:
                self._active.pop(task_id)
                self._record_failure(task_id, 'worker could not start', False, False, store=context.store)
                raise
        return self.store.get(task_id)

    def start_board(self, kind, actor, client_id, serial, run, *, request_id, input_digest,
                    details=None, resources=(), maintenance=None, connection_id=None,
                    target_id=None, target_generation=None, tracks_outcome=False, offline=False, remote=None,
                    resolve_flash_target=False, case_run=None, slot_control=None, identify_attachment=None,
                    identity_association=None, serial_rescue=None, download_maintainer=False,
                    download_usb_only=False):
        native = self.registry_owner is not None
        control = kind in BOARD_CONTROL_TASK_KINDS
        shell_case = kind == 'board-test' and case_run is not None
        terminal_open = kind in TERMINAL_OPEN_TASK_KINDS
        identify = kind == 'identify' and identify_attachment is not None
        rescue = kind == 'serial-rescue' and serial_rescue is not None
        if native and (not self.registry_owner.supports_board
                       or (kind not in BOARD_COMMAND_TASK_KINDS and not control and not shell_case
                           and not terminal_open and not identify and not rescue)
                       or target_id is not None or target_generation is not None or not tracks_outcome):
            raise TaskError('board task kind is not supported by the native registry runtime', 503)
        if not callable(run) or (not native and maintenance is None):
            raise TaskError('board task requires a runner and maintenance coordinator')
        with self._lock:
            self._check_actor(actor)
            context_store = self.store
            if native:
                run = self._execution_runner(run, actor, client_id)
                if control:
                    from .native_board_tasks import NativeControlTaskStore
                    context_store = NativeControlTaskStore(self.registry_owner, self.store)
                elif shell_case:
                    from .native_board_tasks import NativeShellCaseTaskStore
                    context_store = NativeShellCaseTaskStore(self.registry_owner, self.store)
                elif terminal_open:
                    from .native_board_tasks import NativeTerminalOpenTaskStore
                    context_store = NativeTerminalOpenTaskStore(self.registry_owner, self.store)
                elif identify:
                    from .native_board_tasks import NativeUARTIdentifyTaskStore
                    context_store = NativeUARTIdentifyTaskStore(self.registry_owner, self.store)
                elif rescue:
                    from .native_board_tasks import NativeSerialRescueTaskStore
                    context_store = NativeSerialRescueTaskStore(self.registry_owner, self.store)
                native_fields = {'case_run': case_run} if shell_case else {}
                if download_maintainer:
                    native_fields['download_maintainer'] = True
                if download_usb_only:
                    native_fields['download_usb_only'] = True
                if rescue:
                    native_fields['serial_rescue'] = serial_rescue
                if slot_control is not None:
                    native_fields['slot_control'] = slot_control
                if identify_attachment is not None:
                    native_fields['identify_attachment'] = identify_attachment
                if identity_association is not None:
                    native_fields['identity_association'] = identity_association
                task_id, replayed = self.store.accept_board(kind, actor, client_id, serial, connection_id, resources,
                    request_id, input_digest, len(self._active), self.max_active, self._closing,
                    offline=offline, remote=remote, resolve_flash_target=resolve_flash_target, **native_fields)
                if replayed:
                    return self.store.get(task_id)
            else:
                action, task_id = self._admit(actor, request_id, input_digest, require_request=True)
                if action == 'replay':
                    return self.store.get(task_id)
                run = self._execution_runner(run, actor, client_id)
                if kind == 'team-plan':
                    admission = maintenance.team_plan_admission(serial, actor, client_id)
                elif target_id is not None:
                    admission = maintenance.target_admission(target_id, target_generation, serial, resources, actor, client_id)
                else:
                    admission = maintenance.admission(serial, resources, actor, client_id)
                with admission as selected:
                    self.store.create_board(kind, actor, client_id, serial, request_id, input_digest,
                        details if details is not None else {}, selected, connection_id,
                        target_id=target_id, target_generation=target_generation, task_id=task_id)
            context = TaskContext(task_id, context_store, lambda: self._check_actor(actor), tracks_outcome)
            if slot_control is not None:
                context.identifying_connection = '*'
            elif kind == 'identify':
                context.identifying_connection = connection_id or '*'
            worker = (threading.Thread(target=self._run, args=(context, run), daemon=True) if native else
                      threading.Thread(target=self._run_board, args=(context, run, maintenance), daemon=True))
            self._active[task_id] = (context, worker)
            try:
                worker.start()
            except Exception:
                self._active.pop(task_id)
                self._record_failure(task_id, 'worker could not start', False, False, store=context.store)
                if not native:
                    maintenance.release(task_id, confirmed=True, active_only=True)
                raise
        return self.store.get(task_id)

    def identification_busy(self, connection_id):
        with self._lock:
            return any(context.identifying_connection in ('*', connection_id)
                       for context, _ in self._active.values())

    def start_owned(self, actor, client_id, accept, store, run, *, worker_name='registry task'):
        """Start a drain-tracked worker for a task the Go owner admits.

        ``accept(active, limit, closing)`` returns (task_id, replayed) with
        the measured worker count, as start_board does. ``store`` gives the
        worker's context its task-specific receipts.
        """
        if self.registry_owner is None or not callable(run):
            raise TaskError('task kind is not supported by the native registry runtime', 503)
        with self._lock:
            self._check_actor(actor)
            run = self._execution_runner(run, actor, client_id)
            task_id, replayed = accept(len(self._active), self.max_active, self._closing)
            if replayed:
                return store.get(task_id)
            context = TaskContext(task_id, store, lambda: self._check_actor(actor), True)
            if getattr(store, 'reserves_pending_uarts', False) is True:
                context.identifying_connection = '*'
            worker = threading.Thread(target=self._run, args=(context, run), daemon=True, name=worker_name)
            self._active[task_id] = (context, worker)
            try:
                worker.start()
            except Exception:
                self._active.pop(task_id)
                self._record_failure(task_id, 'worker could not start', False, False, store=store)
                raise
        return store.get(task_id)

    def _run_board(self, context, run, maintenance):
        entered = False
        context.defer_active_release = True
        def invoke(current):
            nonlocal entered
            entered = True
            return run(current)
        try:
            self._run(context, invoke)
        finally:
            # Cancellation before the worker enters the adapter has no external
            # side effects. Once entered, only the adapter can confirm cleanup.
            try:
                if self.store.release_after_worker(context.id, entered):
                    maintenance.release(context.id, confirmed=True, active_only=not entered)
            finally:
                with self._lock:
                    self._active.pop(context.id, None)

    def run_native_flash_probe(self, task_id, actor, accept, run, worker_not_started):
        """The synchronous HTTP caller waits on an ordinary drain-tracked worker."""
        _, worker, result = self._start_native_worker(task_id, actor, accept, run, worker_not_started, 'USB inspection')
        worker.join()
        value, error = result[0]
        if error is not None:
            raise error
        return value

    def start_native_flash_prepare(self, task_id, actor, accept, run, worker_not_started, replay):
        return self.start_native_workflow(task_id, actor, accept, run, worker_not_started, replay,
                                          operation='flash-prepare', worker_name='USB inspection')

    def start_native_workflow(self, task_id, actor, accept, run, worker_not_started, replay, *, operation, worker_name):
        def execute(context):
            try:
                run(context)
            except RegistryUnavailable:
                logging.getLogger(__name__).warning('Task %s lost its native %s receipt', context.id, operation)

        original, _, _ = self._start_native_worker(task_id, actor, accept, execute, worker_not_started, worker_name, replay)
        try:
            return self.store.get(original)
        except RegistryUnavailable as error:
            raise RegistryOutcomeUnknown(original, operation) from error

    def _start_native_worker(self, task_id, actor, accept, run, worker_not_started, worker_name, replay=None):
        context = TaskContext(task_id, self.store, lambda: self._check_actor(actor))
        result = []

        def invoke():
            try:
                result.append((run(context), None))
            except BaseException as error:
                result.append((None, error))
            finally:
                with self._lock:
                    self._active.pop(task_id, None)

        with self._lock:
            self._check_actor(actor)
            if replay is not None:
                original = replay()
                if original is not None:
                    return original, None, None
            # Keep the measured worker count stable through Go's accept and start.
            admission = accept(dict(active=len(self._active), limit=self.max_active, closing=self._closing))
            if admission is not None and admission['replayed']:
                return admission['task_id'], None, None
            worker = threading.Thread(target=invoke, daemon=True, name=worker_name)
            self._active[task_id] = (context, worker)
            try:
                worker.start()
            except RuntimeError:
                if worker.ident is None:
                    self._active.pop(task_id, None)
                    worker_not_started()
                    raise TaskError(worker_name + ' worker could not start', 503) from None
                raise
        return task_id, worker, result

    def _run(self, context, run):
        entered = False
        try:
            context.check()
            if not context.store.claim(context.id, tracks=context.tracks_outcome):
                return
            context.check()
            entered = True
            result = run(context)
            # Cancellation is a request, not rollback. A completed command can win a race.
            context.store.advance(context.id, 'complete', result=result)
        except RegistryUnavailable:
            # The worker has already stopped. A record left in "running" cannot
            # be cancelled, keeps every board it targets locked, and is only
            # cleared by restarting the collector, so retry the final write.
            if not self._settle_failure(context.store, context.id,
                                        'execution stopped without a task receipt',
                                        context.cancelled.is_set(), entered):
                logging.getLogger(__name__).warning(
                    'Task %s lost its native registry receipt and its final state', context.id)
        except Exception as error:
            cancelled = task_cancelled(error)
            if context.store is self.store:
                self._record_failure(context.id, str(error), cancelled, entered)
            else:
                failure_message = getattr(type(context.store), 'failure_message', str)
                self._record_failure(context.id, failure_message(error), cancelled, entered, store=context.store)
        finally:
            if not getattr(context, 'defer_active_release', False):
                with self._lock:
                    self._active.pop(context.id, None)

    def _record_failure(self, task_id, error, cancelled, entered, *, store=None):
        store = self.store if store is None else store
        if not self._settle_failure(store, task_id, error, cancelled, entered):
            logging.getLogger(__name__).warning('Task %s lost its native failure receipt', task_id)

    # A registry read can time out while the worker keeps running; the same
    # timeout must not leave the record without a final state.
    TERMINAL_WRITE_RETRY = (0.5, 1, 2)

    def _settle_failure(self, store, task_id, error, cancelled, entered):
        """Record the terminal state, retrying a registry that timed out."""
        message = error
        # Only the source store can end a record without the native policy.
        fallback = getattr(store, 'fail_without_policy', None)
        # During shutdown the next start marks unfinished records itself, and
        # waiting here would only delay stopping the collector.
        delays = (0,) if self._closing else (0,) + self.TERMINAL_WRITE_RETRY
        for delay in delays:
            if delay:
                time.sleep(delay)
            try:
                store.advance(task_id, 'fail', error=message, cancelled=cancelled, entered=entered)
                return True
            except TaskPolicyUnavailable as unavailable:
                message = error if error == str(unavailable) else f'{error}. {unavailable}'
                if fallback is None:
                    continue
                try:
                    fallback(task_id, message, cancelled, entered)
                    return True
                except (TaskError, RegistryUnavailable):
                    continue
            except RegistryUnavailable:
                continue
            except TaskError:
                # Another writer already ended or replaced this record.
                return True
        return False

    def actor_stopped(self, actor):
        """Do not acknowledge revoke while any actor worker/cleanup remains active."""
        with self._lock:
            if any(self.store.get(task_id)['actor'] == actor for task_id in self._active):
                return False
            if self.registry_owner is not None:
                return self.registry_owner.actor_stopped(actor)
            with self.store.store.lock:
                held = self.store.store.db.execute(
                    'SELECT 1 FROM flash_resource_holds h JOIN tasks t ON t.id=h.task_id '
                    "WHERE t.actor=? AND h.state IN ('active','recovery') LIMIT 1", (actor,)).fetchone()
                pending_cleanup = self.store.store.db.execute(
                    "SELECT 1 FROM tasks WHERE actor=? AND json_extract(result,'$.cleanup_confirmed')=0 "
                    "AND COALESCE(json_extract(result,'$.recovery_confirmation.confirmed_stopped'),0)!=1 LIMIT 1",
                    (actor,)).fetchone()
                return held is None and pending_cleanup is None

    def recover_native_operation(self, task_id, actor, expected_updated, stopped, reason):
        if actor != 'web':
            raise TaskError('only the human owner may confirm operation recovery', 403)
        if (type(expected_updated) not in (int, float) or stopped is not True or not isinstance(reason, str)
                or not reason.strip() or len(reason.encode()) > 2048 or any(ord(char) < 32 for char in reason)):
            raise TaskError('recovery requires the observed task revision, stopped confirmation and reason')
        if not isinstance(task_id, str):
            raise TaskError('task not found', 404)
        with self._lock:
            self.registry_owner.recover_operation(task_id=task_id, actor=actor, expected_updated=expected_updated,
                                                  stopped=stopped, reason=reason, worker_active=task_id in self._active)
            return self.store.get(task_id)

    def force_terminate(self, task_id, actor, expected_updated, reason):
        """End a task whose worker stopped without writing its final receipt.

        Cancelling such a record sends its signal to no worker, so the operator
        ends it explicitly. The registry keeps the honest unknown outcome and
        moves its holds to recovery, which stays a separate confirmation.
        """
        if actor != 'web':
            raise TaskError('only the human owner may terminate an operation', 403)
        if self.registry_owner is None:
            raise TaskError('force termination requires the native registry runtime', 503)
        if (type(expected_updated) not in (int, float) or not isinstance(reason, str)
                or not reason.strip() or len(reason.encode()) > 2048 or any(ord(char) < 32 for char in reason)):
            raise TaskError('termination requires the observed task revision and reason')
        if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
            raise TaskError('task not found', 404)
        with self._lock:
            task = self.store.get(task_id)
            if task.get('state') not in ('queued', 'running'):
                raise TaskError('task is already finished; confirm its recovery instead', 409)
            if task_id in self._active:
                raise TaskError('task worker is still active; cancel it first', 409)
            self.registry_owner.recover_operation(task_id=task_id, actor=actor,
                                                  expected_updated=expected_updated, stopped=True,
                                                  reason=reason.strip(), worker_active=False, force=True)
            return self.store.get(task_id)

    def cancel(self, task_id, actor, *, registry_owner=None):
        # A native transition is acknowledged after commit. Do not hold the
        # local worker lock across IPC or signal a worker with an unknown ACK.
        requested = None if registry_owner is None else registry_owner.transition('cancel', task_id, actor)
        with self._lock:
            if registry_owner is None:
                requested = self.store.request_cancel(task_id, actor)
            entry = self._active.get(task_id)
            if requested and entry:
                entry[0].cancelled.set()
        if requested and entry:
            entry[0].cancel()
        if registry_owner is not None:
            return registry_owner.query(task_id=task_id, actor=actor)['task']
        return self.store.get(task_id)

    def cancel_actor(self, actor):
        with self._lock:
            ids = list(self._active)
        count = 0
        for task_id in ids:
            if self.store.get(task_id)['actor'] == actor:
                self.cancel(task_id, actor)
                count += 1
        return count

    def begin_close(self):
        """Close admission and signal every worker before recording cancellations."""
        with self._lock:
            self._closing = True
            active = list(self._active.values())
            for context, _ in active:
                context.cancelled.set()
        # Some stop hooks themselves consult the registry. All workers have
        # already received the local cancellation signal before a hook can wait.
        for context, _ in active:
            context.cancel()
        return active

    def close(self, timeout=5):
        active = self.begin_close()
        for context, _ in active:
            try:
                self.store.request_cancel(context.id)
            except Exception:
                # A missing receipt does not establish whether cancellation was
                # persisted. Existing task state and holds drive restart recovery.
                logging.getLogger(__name__).warning('Shutdown cancellation receipt unavailable for task %s',
                                                    context.id)
        deadline = None if timeout is None else time.monotonic() + timeout
        for _, worker in active:
            worker.join(None if deadline is None else max(0, deadline - time.monotonic()))
        return not any(worker.is_alive() for _, worker in active)
