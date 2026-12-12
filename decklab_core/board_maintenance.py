"""Board-level maintenance exclusion independent of UART attachment generations."""
from contextlib import contextmanager, nullcontext
import hashlib
import re
import secrets
import sqlite3
import threading
import time

from .tasks import TaskError
from .task_recovery import plan_recovery
from .maintenance_policy import MaintenancePolicyUnavailable, plan_maintenance
from .transactions import TransactionError


_CREATION_LOCK = threading.Lock()
CACHE_POOL_RESOURCE = 'flash-cache-pool:local'


def check_local_attachment(manager, serial, actor, client_id):
    board = getattr(manager, 'boards', {}).get(serial)
    if board is None:
        raise TaskError('flash board is not registered', 404)
    device = board.connection or getattr(board, 'history', None)
    if device is None:
        return
    transactions = getattr(device, 'transactions', None)
    if transactions is not None:
        owner = transactions.ownership()
        if owner and not transactions._same(owner, actor, client_id):
            raise TaskError('board input is owned by another client', 423)
        if transactions.snapshot() is not None:
            raise TaskError('board has an active console operation', 409)
    if getattr(getattr(device, 'file_transfer', None), 'active', False):
        raise TaskError('board has an active file transfer', 409)
    lock = getattr(device, 'operation_lock', None)
    if lock is not None:
        if not lock.acquire(blocking=False):
            raise TaskError('board has an active operation', 409)
        lock.release()
    if getattr(board.sessions, 'pending', 0):
        raise TaskError('board has an SSH connection in progress', 409)


def maintenance_for(manager):
    if manager is None:
        return None
    from .storage import Store
    if not isinstance(getattr(manager, 'store', None), Store):
        return None
    coordinator = getattr(manager, '_board_maintenance', None)
    if isinstance(coordinator, BoardMaintenance):
        return coordinator
    with _CREATION_LOCK:
        coordinator = getattr(manager, '_board_maintenance', None)
        if not isinstance(coordinator, BoardMaintenance):
            coordinator = BoardMaintenance(manager)
            manager._board_maintenance = coordinator
    return coordinator


class BoardMaintenance:
    def __init__(self, manager):
        self.manager, self.store = manager, manager.store
        self._lock = threading.RLock()
        self._active = {}
        self._independent = {}
        self._exclusive = {}
        self._local = threading.local()
        with self.store.lock, self.store.db:
            # Persistent holds survive restart. Never assume an external flasher
            # stopped merely because the central task is now interrupted.
            self.store.db.execute("UPDATE flash_resource_holds SET state='recovery',updated=? "
                                  "WHERE task_id IN (SELECT id FROM tasks WHERE state='interrupted')",
                                  (time.time(),))
            self.store.db.execute("UPDATE flash_details SET document=json_set(document,'$.recovery_required',json('true')) "
                "WHERE task_id IN (SELECT t.id FROM tasks t JOIN flash_resource_holds h ON h.task_id=t.id "
                "WHERE t.kind IN ('image-prepare','board-test','team-plan') AND t.state='interrupted')")

    @staticmethod
    def resources(serial, resources=()):
        if not isinstance(serial, str) or not serial or len(serial.encode()) > 100:
            raise TaskError('maintenance requires a board serial')
        if (not isinstance(resources, (list, tuple)) or len(resources) > 32
                or any(not isinstance(value, str) or not value or len(value) > 200 for value in resources)):
            raise TaskError('invalid maintenance resources')
        return sorted(set(['board:' + serial] + list(resources)))

    def holds(self, serial=None):
        with self.store.lock:
            if serial is None:
                rows = self.store.db.execute('SELECT * FROM flash_resource_holds ORDER BY resource').fetchall()
            else:
                rows = self.store.db.execute('SELECT * FROM flash_resource_holds WHERE resource=?',
                                             ('board:' + serial,)).fetchall()
        return [dict(row) for row in rows]

    @contextmanager
    def registry_check_locks(self, registry_wait_outside_maintenance):
        if not registry_wait_outside_maintenance:
            with self._lock, self.store.lock:
                yield
            return
        while True:
            with self._lock:
                if self.store.lock.acquire(blocking=False):
                    try:
                        yield
                    finally:
                        self.store.lock.release()
                    return
            # Another board can finish while a registry writer is committing.
            # Retry both locks in acquisition order before checking any state.
            with self.store.lock:
                pass

    def check(self, serial, *, registry_wait_outside_maintenance=False):
        if not serial:
            return
        from .board_ownership import ownership_for
        owner = ownership_for(self.manager)
        if registry_wait_outside_maintenance:
            owner.check(serial, registry_wait_outside_maintenance=True)
        else:
            owner.check(serial)
        if self.holds(serial):
            raise TransactionError('board-maintenance', '开发板正在刷机或等待恢复；仍可查看输出', 423)

    def _plan_resources(self, operation, resources, *, target=None, background_task=False):
        placeholders = ','.join('?' for _ in resources)
        with self.store.lock:
            holds = {row['resource']: row for row in self.store.db.execute(
                'SELECT resource,task_id,state FROM flash_resource_holds WHERE resource IN (' + placeholders + ')',
                resources)}
        snapshot = {'operation': operation, 'background_task': background_task,
            'resources': [{'name': resource, 'held': resource in holds,
                           'active': bool(self._active.get(resource, 0)),
                           'exclusive': resource in self._exclusive} for resource in resources]}
        if target is not None:
            snapshot['target'] = target
        return plan_maintenance(snapshot), holds

    def _check_resources(self, resources, target=None):
        decision, holds = self._plan_resources('admit', resources, target=target)
        if decision['code'] == 'held':
            row = holds[decision['resource']]
            raise TaskError('board or flash endpoint is reserved by task ' + row['task_id']
                            + ('; recovery must be confirmed' if row['state'] == 'recovery' else ''), 423)
        if decision['code'] == 'local-activity':
            raise TaskError('board or flash endpoint has an active operation', 409)
        if decision['code'] == 'stale-target':
            raise TaskError('flash USB target generation or identity changed', 409)
        return decision['resources']

    def _check_attachment(self, serial, actor, client_id):
        check_local_attachment(self.manager, serial, actor, client_id)

    @contextmanager
    def admission(self, serial, resources=(), actor='web', client_id=''):
        """Hold while atomically registering a task and its durable holds."""
        selected = self.resources(serial, resources)
        with self._lock:
            from .board_ownership import ownership_for
            ownership_for(self.manager).check(serial, actor, client_id)
            selected = self._check_resources(selected)
            self._check_attachment(serial, actor, client_id)
            yield selected

    @contextmanager
    def team_plan_admission(self, serial, actor='web', client_id=''):
        # This task follows the platform plan. Edge opens the actual execution
        # lease before executing any step; the monitor only owns plan tracking.
        resource = 'team-plan:' + serial
        with self.admission(serial, (resource,), actor, client_id):
            from .board_ownership import ownership_for
            if ownership_for(self.manager).current(serial):
                raise TaskError('请先释放板卡执行占用，再由 TitanX 工位接管', 423)
            yield [resource]

    def target_resources(self, target_id, serial='', resources=()):
        if (not isinstance(target_id, str) or not target_id or len(target_id) > 80
                or not isinstance(serial, str) or len(serial.encode()) > 100):
            raise TaskError('invalid flash USB target')
        if (not isinstance(resources, (list, tuple)) or len(resources) > 32
                or any(not isinstance(value, str) or not value or len(value) > 200 for value in resources)):
            raise TaskError('invalid maintenance resources')
        return sorted(set(['flash-target:' + target_id] + list(resources)
                          + (['board:' + serial] if serial else [])))

    def target_holds(self, target_id):
        with self.store.lock:
            rows = self.store.db.execute('SELECT * FROM flash_resource_holds WHERE resource=?',
                                         ('flash-target:' + target_id,)).fetchall()
        return [dict(row) for row in rows]

    @contextmanager
    def target_admission(self, target_id, generation, serial='', resources=(), actor='web', client_id=''):
        """Reserve a download attachment without inventing a board or UART."""
        selected = self.target_resources(target_id, serial, resources)
        with self._lock:
            if serial:
                from .board_ownership import ownership_for
                ownership_for(self.manager).check(serial, actor, client_id)
            with self.store.lock:
                row = self.store.db.execute('SELECT generation,serial,present FROM flash_targets WHERE id=?',
                                             (target_id,)).fetchone()
                observed = dict(row) if row else {}
                selected = self._check_resources(selected, {
                    'present': bool(observed.get('present')), 'serial': observed.get('serial') or '',
                    'generation': observed.get('generation', ''), 'expected_serial': serial,
                    'expected_generation': generation if isinstance(generation, str) else '',
                })
            if serial:
                self._check_attachment(serial, actor, client_id)
            yield selected

    @contextmanager
    def inspect_target_scope(self, target_id, generation, serial='', resources=(), actor='web', client_id=''):
        with self.target_admission(target_id, generation, serial, resources, actor, client_id) as selected:
            inspections = getattr(self._local, 'inspections', None)
            if inspections is None:
                inspections = self._local.inspections = {}
            for resource in selected:
                self._active[resource] = self._active.get(resource, 0) + 1
                self._exclusive[resource] = '正在检查开发板存储或 USB 下载连接，请稍后重试'
                inspections[resource] = inspections.get(resource, 0) + 1
        try:
            yield
        finally:
            with self._lock:
                for resource in selected:
                    del self._exclusive[resource]
                    for counts in (inspections, self._active):
                        count = counts[resource] - 1
                        if count:
                            counts[resource] = count
                        else:
                            del counts[resource]

    def retain_target_inspection_failure(self, target_id, generation, serial='', resources=(),
                                         actor='web', client_id='', *, attempt_id, details=None):
        from .flash_store import encode_document
        from .tasks import TaskStore
        if not isinstance(attempt_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', attempt_id):
            raise TaskError('invalid flash target inspection recovery')
        selected = self.target_resources(target_id, serial, resources)
        document = dict(details or {}, target_id=target_id, target_generation=generation,
                        attempt_id=attempt_id, recovery_required=True, cleanup_confirmed=False,
                        write_result='not-started', verify_result='not-started',
                        boot_result='not-requested', phase='inspection-recovery')
        encoded = encode_document(document)
        with self._lock:
            inspections = getattr(self._local, 'inspections', {})
            if any(inspections.get(resource, 0) != self._active.get(resource, 0)
                   or not inspections.get(resource) for resource in selected):
                raise TaskError('inspection recovery must retain the current inspection reservation', 409)
            with self.store.lock:
                placeholders = ','.join('?' for _ in selected)
                if self.store.db.execute('SELECT 1 FROM flash_resource_holds WHERE resource IN ('
                                         + placeholders + ') LIMIT 1', selected).fetchone():
                    raise TaskError('inspection resource recovery was already registered', 409)
            tasks = TaskStore(self.store)
            task_id = tasks.create_board('flash-inspect', actor, client_id, serial,
                'inspect-' + secrets.token_hex(12), hashlib.sha256(encoded.encode()).hexdigest(),
                document, selected, initial_state='failed', resource_state='recovery',
                error='inspection process cleanup could not be confirmed; recovery required',
                target_id=target_id, target_generation=generation)
            return tasks.get(task_id)

    def retain_target_preparation_failure(self, target_id, generation, serial='', actor='web',
                                          client_id='', *, attempt_id, details=None):
        from .flash_store import encode_document
        from .tasks import TaskStore
        if not isinstance(attempt_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', attempt_id):
            raise TaskError('invalid flash target preparation recovery')
        self.target_resources(target_id, serial)
        document = dict(details or {}, target_id=target_id, target_generation=generation,
                        attempt_id=attempt_id, recovery_required=True, cleanup_confirmed=False,
                        write_result='not-started', verify_result='not-started',
                        boot_result='not-requested', phase='preparation-recovery')
        encoded = encode_document(document)
        tasks = TaskStore(self.store)
        with self._lock, self.store.lock, self.store.db:
            self.store.db.execute('BEGIN IMMEDIATE')
            self.check_preparation()
            task_id = tasks.create_board('flash-inspect', actor, client_id, serial,
                'prepare-' + secrets.token_hex(12), hashlib.sha256(encoded.encode()).hexdigest(),
                document, [CACHE_POOL_RESOURCE], initial_state='failed', resource_state='recovery',
                error='image preparation process cleanup could not be confirmed; recovery required',
                target_id=target_id, target_generation=generation)
        return tasks.get(task_id)

    @contextmanager
    def inspect_scope(self, serial, resources=(), actor='web', client_id=''):
        with self.admission(serial, resources, actor, client_id) as selected:
            inspections = getattr(self._local, 'inspections', None)
            if inspections is None:
                inspections = self._local.inspections = {}
            for resource in selected:
                self._active[resource] = self._active.get(resource, 0) + 1
                self._exclusive[resource] = '正在检查开发板存储或 USB 下载连接，请稍后重试'
                inspections[resource] = inspections.get(resource, 0) + 1
        try:
            yield
        finally:
            with self._lock:
                for resource in selected:
                    del self._exclusive[resource]
                    inspected = inspections[resource] - 1
                    if inspected:
                        inspections[resource] = inspected
                    else:
                        del inspections[resource]
                    count = self._active[resource] - 1
                    if count:
                        self._active[resource] = count
                    else:
                        del self._active[resource]

    def retain_inspection_failure(self, serial, resources=(), actor='web', client_id='', *,
                                  attempt_id, details=None):
        """Convert this thread's failed inspection into an auditable recovery hold.

        Called inside inspect_scope before its temporary reservation exits. It
        records uncertainty; no helper is restarted and no new worker is queued.
        """
        from .flash_store import encode_document
        from .tasks import TaskStore
        if not isinstance(attempt_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', attempt_id):
            raise TaskError('invalid flash inspection attempt ID')
        selected = self.resources(serial, resources)
        document = dict(details or {}, attempt_id=attempt_id, recovery_required=True,
                        cleanup_confirmed=False, write_result='not-started',
                        verify_result='not-started', boot_result='not-requested',
                        phase='inspection-recovery')
        encoded = encode_document(document)
        with self._lock:
            inspections = getattr(self._local, 'inspections', {})
            if any(inspections.get(resource, 0) != self._active.get(resource, 0)
                   or not inspections.get(resource) for resource in selected):
                raise TaskError('inspection recovery must retain the current inspection reservation', 409)
            with self.store.lock:
                placeholders = ','.join('?' for _ in selected)
                if self.store.db.execute('SELECT 1 FROM flash_resource_holds WHERE resource IN ('
                                         + placeholders + ') LIMIT 1', selected).fetchone():
                    raise TaskError('inspection resource recovery was already registered', 409)
            tasks = TaskStore(self.store)
            task_id = tasks.create_board('flash-inspect', actor, client_id, serial,
                'inspect-' + secrets.token_hex(12), hashlib.sha256(encoded.encode()).hexdigest(),
                document, selected, initial_state='failed', resource_state='recovery',
                error='inspection process cleanup could not be confirmed; recovery required')
            return tasks.get(task_id)

    def check_preparation(self):
        """Unknown cache writers block new imports without reserving a board."""
        with self._lock, self.store.lock:
            row = self.store.db.execute("SELECT task_id FROM flash_resource_holds WHERE resource=? OR (resource LIKE 'flash-image:%' AND state='recovery') LIMIT 1",
                                        (CACHE_POOL_RESOURCE,)).fetchone()
        if row is not None:
            raise TaskError('flash image cache is waiting for recovery of task ' + row['task_id'], 423)

    @contextmanager
    def _recovery_write(self):
        try:
            with self.store.lock, self.store.db:
                self.store.db.execute('BEGIN IMMEDIATE')
                yield
        except sqlite3.Error:
            raise TaskError('task recovery registry unavailable', 503) from None

    def _recovery_snapshot(self, task, worker_active):
        holds = self.store.db.execute(
            'SELECT resource,state FROM flash_resource_holds WHERE task_id=? ORDER BY resource', (task['id'],))
        return {'kind': task['kind'], 'state': task['state'], 'worker_active': worker_active,
                'holds': [dict(row) for row in holds]}

    def _release_confirmed_holds(self, task_id, actor, reason, event, plan, now):
        count = self.store.db.executemany(
            "DELETE FROM flash_resource_holds WHERE resource=? AND task_id=? AND state='recovery'",
            [(resource, task_id) for resource in plan['resources']]).rowcount
        if count != len(plan['resources']):
            raise TaskError('task recovery resources changed', 409)
        self.store.db.executemany('INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)',
            [(serial, now, actor, event, task_id + ': ' + reason) for serial in plan.get('audit', [])])

    def recover_operation(self, task_id, actor, expected_updated, stopped, reason):
        """Append human cleanup confirmation without rewriting the original result."""
        import json
        from .tasks import TaskStore
        if actor != 'web':
            raise TaskError('only the human owner may confirm operation recovery', 403)
        if (type(expected_updated) not in (int, float) or stopped is not True
                or not isinstance(reason, str) or not reason.strip() or len(reason.encode()) > 2048
                or any(ord(value) < 32 for value in reason)):
            raise TaskError('recovery requires the observed task revision, stopped confirmation and reason')
        expected_revision = expected_updated if abs(expected_updated) <= 2**53 else None
        reason = reason.strip()
        tasks = TaskStore(self.store)
        with self.manager.tasks._lock, self._lock, self._recovery_write():
            task = tasks.get(task_id)
            row = self.store.db.execute('SELECT result FROM tasks WHERE id=?', (task_id,)).fetchone()
            document = json.loads(row['result'] or '{}')
            previous = document.get('recovery_confirmation', {})
            snapshot = self._recovery_snapshot(task, task_id in self.manager.tasks._active)
            previous_revision = previous.get('previous_updated')
            snapshot['operation'] = {'updated': task['updated'], 'expected_updated': expected_revision,
                'previous_updated': previous_revision if type(previous_revision) in (int, float)
                and abs(previous_revision) <= 2**53 else None,
                'same_reason': previous.get('reason') == reason,
                'needs_cleanup': document.get('cleanup_confirmed') is False}
            plan = plan_recovery(snapshot)
            if plan is None:
                return task
            now = time.time()
            document['recovery_confirmation'] = {'confirmed_stopped': True, 'actor': actor,
                'reason': reason, 'confirmed_at': now, 'previous_updated': expected_updated}
            changed = self.store.db.execute(
                "UPDATE tasks SET result=?,updated=? WHERE id=? AND updated=? AND result IS ? "
                "AND state IN ('failed','cancelled','interrupted','completed') "
                "AND json_type(result,'$.cleanup_confirmed')='false'",
                (json.dumps(document, ensure_ascii=False, allow_nan=False), now, task_id,
                 expected_revision, row['result'])).rowcount
            if not changed:
                raise TaskError('operation changed or its worker has not stopped', 409)
            self._release_confirmed_holds(task_id, actor, reason, 'operation-recovery-confirmed', plan, now)
            return tasks.get(task_id)

    def retain_preparation_failure(self, serial, actor='web', client_id='', *, attempt_id, details=None):
        """Pin only the shared cache pool when an image-preparation writer is unknown.

        This host-only stage never holds UART/USB resources or the board. Its
        failed task still belongs to the real board for history and access scope.
        """
        from .flash_store import encode_document
        from .tasks import TaskStore
        if not isinstance(attempt_id, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', attempt_id):
            raise TaskError('invalid flash preparation attempt ID')
        document = dict(details or {}, attempt_id=attempt_id, recovery_required=True,
                        cleanup_confirmed=False, write_result='not-started',
                        verify_result='not-started', boot_result='not-requested',
                        phase='preparation-recovery')
        encoded = encode_document(document)
        tasks = TaskStore(self.store)
        with self._lock, self.store.lock, self.store.db:
            # Serialize the uniqueness check and recovery task creation even
            # against another SQLite connection. A conflict creates no orphan.
            self.store.db.execute('BEGIN IMMEDIATE')
            self.check_preparation()
            task_id = tasks.create_board('flash-inspect', actor, client_id, serial,
                'prepare-' + secrets.token_hex(12), hashlib.sha256(encoded.encode()).hexdigest(),
                document, [CACHE_POOL_RESOURCE], initial_state='failed', resource_state='recovery',
                error='image preparation process cleanup could not be confirmed; recovery required')
        return tasks.get(task_id)

    def begin_image(self, task_id, sha256, workspace, artifact_id):
        from .flash_store import FlashStore
        if not re.fullmatch(r'[0-9a-f]{64}', sha256):
            raise TaskError('invalid prepared image identity')
        with self._lock, self.store.lock, self.store.db:
            self.check_preparation()
            FlashStore(self.store).initialize_details(task_id, dict(workspace=workspace, artifact_id=artifact_id,
                attempt_id=secrets.token_hex(12), operation='image-preparation', recovery_required=False,
                cleanup_confirmed=False, write_result='not-started'))
            self.store.db.execute('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                ('flash-image:' + sha256, task_id, 'active', time.time()))

    def retain_image_failure(self, task_id, details):
        """Keep host-only image uncertainty on its existing durable task."""
        from .flash_store import FlashStore
        with self._lock, self.store.lock, self.store.db:
            FlashStore(self.store).update_details(task_id, dict(details, recovery_required=True,
                cleanup_confirmed=False, phase='preparation-recovery'))
            self.keep_recovery(task_id)

    def admitted_web_serial(self, serial, client_id):
        if getattr(self._local, 'web_serial_admission', None) != (serial, client_id):
            return False
        from .board_ownership import ownership_for
        return ownership_for(self.manager).unleased_web_client() == client_id

    @contextmanager
    def operation(self, serial, allow_parallel=False, *, independent=False, exclusive=False, web_serial_input=False):
        """Fence all board I/O against maintenance and device reconfiguration.

        Independent file links coexist with UART. Exclusive operations change
        the board's power or attachment and require all links to be idle.
        """
        if not serial:
            yield
            return
        resource = 'board:' + serial
        owned = getattr(self._local, 'owned', None)
        if owned is None:
            owned = self._local.owned = set()
        key = (resource, independent, exclusive)
        if key in owned or (resource, False, True) in owned:
            yield
            return
        # A lease-free Web input already admitted under both locks owns this
        # ordinary board gate. New leases and maintenance holds require idle.
        # Device identity, local UART takeover and the final write still check.
        previous_admission = getattr(self._local, 'web_serial_admission', None)
        client = None
        if web_serial_input and not (allow_parallel or independent or exclusive):
            from .board_ownership import ownership_for
            client = ownership_for(self.manager).unleased_web_client()
        admission_lock = self.registry_check_locks(True) if web_serial_input else self._lock
        with admission_lock:
            if exclusive:
                self._check_exclusive(serial, resource)
            else:
                # Keystrokes and other ordinary writes keep the local gate.
                self.check(serial)
                if resource in self._exclusive:
                    raise TransactionError('busy', self._exclusive[resource])
                ordinary = self._active.get(resource, 0) - self._independent.get(resource, 0)
                if not (allow_parallel or independent) and ordinary:
                    raise TransactionError('busy', '本板有其他控制台或设备操作，请稍后重试')
            self._active[resource] = self._active.get(resource, 0) + 1
            if independent:
                self._independent[resource] = self._independent.get(resource, 0) + 1
            if exclusive:
                self._exclusive[resource] = '正在更改开发板连接或电源状态，请稍后重试'
            owned.add(key)
            if client is not None:
                self._local.web_serial_admission = (serial, client)
        try:
            yield
        finally:
            if client is not None:
                self._local.web_serial_admission = previous_admission
            with self._lock:
                owned.remove(key)
                if exclusive:
                    del self._exclusive[resource]
                for counts in (self._active, self._independent) if independent else (self._active,):
                    count = counts[resource] - 1
                    if count:
                        counts[resource] = count
                    else:
                        del counts[resource]

    def _check_exclusive(self, serial, resource):
        from .board_ownership import ownership_for
        ownership_for(self.manager).check(serial)
        try:
            decision, _ = self._plan_resources('exclusive', [resource])
        except MaintenancePolicyUnavailable as error:
            raise TransactionError('lease-worker-unavailable', str(error), error.status) from None
        if decision['code'] == 'held':
            raise TransactionError('board-maintenance', '开发板正在刷机或等待恢复；仍可查看输出', 423)
        if decision['code'] == 'exclusive-active':
            raise TransactionError('busy', self._exclusive[resource])
        if decision['code'] == 'local-activity':
            raise TransactionError('busy', '开发板仍有操作，结束后再更改连接或电源状态')

    def reserve(self, serial, task_id, resources=(), actor='web', client_id=''):
        with self.admission(serial, resources, actor, client_id) as selected:
            with self.store.lock, self.store.db:
                self.store.db.executemany('INSERT INTO flash_resource_holds VALUES(?,?,?,?)',
                    [(resource, task_id, 'active', time.time()) for resource in selected])

    def keep_recovery(self, task_id):
        with self._lock, self.store.lock, self.store.db:
            self.store.db.execute("UPDATE flash_resource_holds SET state='recovery',updated=? WHERE task_id=?",
                                  (time.time(), task_id))

    def release(self, task_id, confirmed=False, *, active_only=False):
        if confirmed is not True:
            self.keep_recovery(task_id)
            return False
        with self._lock, self.store.lock, self.store.db:
            statement = 'DELETE FROM flash_resource_holds WHERE task_id=?'
            if active_only:
                statement += " AND state='active'"
            self.store.db.execute(statement, (task_id,))
        return True

    def _sync_probe_recovery(self, task, details):
        # Only a stopped, matching native attempt authorizes this repair.
        # Older Python owners released its holds without updating tasks.result.
        confirmation = details.get('recovery_confirmation') or {}
        if (task['kind'] != 'flash-inspect' or details.get('native_probe') != 'native-usb-capability-v1'
                or details.get('cleanup_confirmed') is not True or details.get('recovery_required') is not False
                or confirmation.get('process_stopped_confirmed') is not True
                or confirmation.get('attempt_id') != task['id']):
            return
        self.store.db.execute("""
            UPDATE tasks SET updated=?,result=json_set(coalesce(result,'{}'),
                '$.cleanup_confirmed',json('true'),'$.recovery_confirmation',
                json_object('confirmed_stopped',json('true'),'actor',?,'reason',?,
                            'previous_updated',updated,'confirmed_at',?))
            WHERE id=? AND (json_type(result,'$.cleanup_confirmed') IS NOT 'true'
                OR json_type(result,'$.recovery_confirmation.confirmed_stopped') IS NOT 'true')
        """, (time.time(), confirmation['actor'], confirmation['reason'], confirmation['confirmed_at'], task['id']))

    def confirm_recovery(self, task_id, actor, expected_attempt_id, reason, confirm_stopped=False,
                         artifacts=None):
        """A human records an out-of-band process-stop check; never replay IO.

        The caller must authenticate actor as web. This action does not turn an
        interrupted/failed write into success or modify its terminal state.
        """
        from .flash_store import FlashStore, encode_document
        from .storage import validate_conflict_reason
        from .tasks import TASK_ID, TaskStore
        if actor != 'web':
            raise TaskError('only a human operator can confirm flash recovery', 403)
        if confirm_stopped is not True:
            raise TaskError('confirm that the original flashing process has stopped', 409)
        try:
            reason = validate_conflict_reason(reason)
        except ValueError as error:
            raise TaskError(str(error)) from error
        if not isinstance(task_id, str) or not TASK_ID.fullmatch(task_id):
            raise TaskError('task not found', 404)
        runtime = getattr(self.manager, 'tasks', None)
        runtime_lock = runtime._lock if runtime is not None else nullcontext()
        with runtime_lock, self._lock:
            with self.store.lock:
                preselected = self._recovery_claims(task_id)
            can_cleanup = artifacts is not None and artifacts.store is self.store
            locks = artifacts.recovery_claim_locks(preselected) if preselected and can_cleanup else nullcontext()
            with locks, self._recovery_write():
                tasks, flashes = TaskStore(self.store), FlashStore(self.store)
                task, details = tasks.get(task_id), flashes.details(task_id)
                claimed = self._recovery_claims(task_id)
                if claimed != preselected:
                    raise TaskError('task recovery artifact claims changed', 409)
                snapshot = self._recovery_snapshot(task, runtime is not None and task_id in runtime._active)
                previous = details.get('recovery_confirmation', {})
                snapshot['flash'] = {'attempt': details.get('attempt_id') or '',
                    'expected_attempt': expected_attempt_id if isinstance(expected_attempt_id, str) else '',
                    'previous_attempt': previous.get('attempt_id') or '', 'claims': claimed,
                    'artifact_service': can_cleanup, 'audit_targets': task.get('board_targets', [])}
                plan = plan_recovery(snapshot)
                if plan is None:
                    self._sync_probe_recovery(task, details)
                    return tasks.get(task_id)
                now = time.time()
                details.update({'recovery_required': False, 'cleanup_confirmed': True, 'recovery_confirmation': {
                    'attempt_id': expected_attempt_id, 'actor': actor, 'reason': reason,
                    'confirmed_at': now, 'process_stopped_confirmed': True}})
                encoded = encode_document(details)
                changed = self.store.db.execute(
                    "UPDATE flash_details SET document=? WHERE task_id=? AND json_extract(document,'$.attempt_id')=? "
                    "AND EXISTS (SELECT 1 FROM tasks WHERE id=? AND state IN ('failed','cancelled','interrupted','completed'))",
                    (encoded, task_id, snapshot['flash']['expected_attempt'], task_id)).rowcount
                if not changed:
                    raise TaskError('flash recovery execution attempt changed', 409)
                self._sync_probe_recovery(task, details)
                pins = getattr(self.manager, '_flash_recovery_pins', {}).pop(task_id, None)
                if pins:
                    pins.close()
                if claimed:
                    artifacts.finish_recovery_claims(plan['claims'], task_id, now)
                self._release_confirmed_holds(task_id, actor, reason, 'flash-recovery-confirmed', plan, now)
                return tasks.get(task_id)

    def _recovery_claims(self, task_id):
        return [row[0] for row in self.store.db.execute(
            "SELECT id FROM transfer_artifacts WHERE task_id=? AND state='claimed' ORDER BY id", (task_id,))]
