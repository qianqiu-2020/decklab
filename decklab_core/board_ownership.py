"""Persistent board scope for the existing input ownership and maintenance gate.

This is controller execution ownership, not a business device allocation pool.
Every writer must use this controller for the exclusion guarantee to apply.
"""
from contextlib import contextmanager
import hashlib
import re
import secrets
import threading
import time

from .transactions import TransactionError
from .adb_native import decide_board_lease
from .native_binary import bundled_gateway
from .maintenance_policy import MaintenancePolicyUnavailable


def inventory_only_board(board):
    info = (getattr(board, 'record', None) or {}).get('info', {})
    return info.get('serial_source') == 'bmc' and info.get('identity_status') == 'provisional'


def ownership_for(manager):
    from .board_maintenance import maintenance_for
    tasks = getattr(manager, 'tasks', None)
    native = getattr(tasks, 'registry_owner', None)
    if native is not None and native.supports_board:
        if getattr(manager, 'store', None) is not None:
            raise TransactionError('lease-worker-unavailable', 'native board runtime requires exclusive registry ownership', 503)
        with tasks._lock:
            service = getattr(tasks, 'native_board_ownership', None)
            if service is None:
                from .native_board_tasks import NativeBoardOwnership
                service = tasks.native_board_ownership = NativeBoardOwnership(manager, native)
                tasks.execution_runner = service.wrap_runner
                tasks.store.ownership = service
                if getattr(tasks, 'transfer_store', None) is not None:
                    tasks.transfer_store.ownership = service
            return service
    maintenance = maintenance_for(manager)
    if maintenance is None:
        return None
    service = getattr(maintenance, 'input_ownership', None)
    if service is not None:
        return service
    with maintenance._lock:
        service = getattr(maintenance, 'input_ownership', None)
        if service is None:
            service = BoardInputOwnership(maintenance)
            tasks = getattr(manager, 'tasks', None)
            if tasks is not None:
                tasks.execution_runner = service.wrap_runner
            maintenance.input_ownership = service
        return service


class BoardInputOwnership:
    def __init__(self, maintenance):
        self.maintenance = maintenance
        self.manager, self.store = maintenance.manager, maintenance.store
        self.local = threading.local()
        self.native = bundled_gateway()
        with self._transaction():
            # A process restart is not proof that an external operation stopped.
            self.store.db.execute("UPDATE board_input_owners SET state='recovery',updated=? WHERE state='active'",
                                  (time.time(),))

    @contextmanager
    def _transaction(self):
        """Do not commit an enclosing maintenance/task transaction."""
        with self.store.lock:
            outer = self.store.db.in_transaction
            if not outer:
                self.store.db.execute('BEGIN IMMEDIATE')
            try:
                yield
            except BaseException:
                if not outer:
                    self.store.db.rollback()
                raise
            else:
                if not outer:
                    self.store.db.commit()

    @staticmethod
    def _error(message='开发板执行输入已被占用；仍可查看输出', code='input-owned', status=423):
        return TransactionError(code, message, status)

    @staticmethod
    def _ttl(value):
        if type(value) is not int or not 30 <= value <= 3600:
            raise TransactionError('invalid-lease', 'ttl must be an integer from 30 to 3600', 400)
        return value

    @staticmethod
    def _proof(value):
        if (not isinstance(value, dict) or set(value) - {'delegate'} != {'id', 'generation', 'token'}
                or not isinstance(value['id'], str) or len(value['id']) != 32
                or type(value['generation']) is not int or not 1 <= value['generation'] <= 2**63-1
                or not isinstance(value['token'], str) or not 32 <= len(value['token']) <= 128
                or 'delegate' in value and (not isinstance(value['delegate'], str)
                                           or not re.fullmatch(r'shared-agent/[a-f0-9]{16}', value['delegate']))):
            raise TransactionError('invalid-lease', 'invalid execution_lease', 400)
        return dict(value)

    def _decision(self, action, row, *codes, **params):
        if self.native is None:
            return None  # Unbuilt source checkouts run without a Go artifact.
        try:
            result = decide_board_lease(self.native, dict(action=action, owner=row, **params))
            if result.get('code') in codes:
                return result
        except (OSError, ValueError, TypeError, KeyError):
            pass
        raise self._error('工位的板卡占用组件无法确认请求，请查询原占用后重试', 'lease-worker-unavailable', 503)

    @contextmanager
    def scope(self, actor, client_id='', proof=None):
        previous = getattr(self.local, 'context', None)
        if proof is None and previous is not None:
            proof = previous[2]
        if proof is not None:
            proof = self._proof(proof)
        self.local.context = (actor, client_id if actor == 'web' else '', proof)
        try:
            yield
        finally:
            self.local.context = previous

    def matches_scope(self, actor, client_id):
        context = getattr(self.local, 'context', None)
        return context is not None and context[:2] == (actor, client_id)

    def unleased_web_client(self):
        context = getattr(self.local, 'context', None)
        if context is not None and context[0] == 'web' and context[2] is None:
            return context[1]

    def wrap_runner(self, run, actor, client_id):
        captured = getattr(self.local, 'context', None)
        proof = captured[2] if captured else None
        def execute(context):
            with self.scope(actor, client_id, proof):
                original_check = context.check
                task = context.store.get(context.id)
                serials = set(task.get('board_targets', [])) | {
                    value.get('serial') for value in task.get('targets', []) if value.get('serial')}
                if task['kind'] in ('image-download', 'image-prepare'):
                    serials.clear()
                def check():
                    original_check()
                    for serial in serials:
                        self.check(serial, actor, client_id)
                context.check = check
                try:
                    check()
                    return run(context)
                finally:
                    context.check = original_check
        return execute

    def _read_row(self, serial):
        return self.store.db.execute('SELECT * FROM board_input_owners WHERE serial=?', (serial,)).fetchone()

    def _row(self, serial, *, observe=False):
        row = self._read_row(serial)
        if row is not None and row['state'] == 'active' and row['expires'] <= time.time():
            if observe:
                # Recheck expiration under a write transaction before promoting the row.
                with self._transaction():
                    return self._row(serial)
            self.store.db.execute("UPDATE board_input_owners SET state='recovery',updated=? WHERE serial=?",
                                  (time.time(), serial))
            row = self._read_row(serial)
        return dict(row) if row is not None else None

    @staticmethod
    def _public(row):
        if row is None or row['state'] == 'released':
            return None
        return {key: row[key] for key in ('id', 'serial', 'actor', 'client_id', 'generation', 'state', 'expires')} | {
            'scope': 'board', 'execution_scope': 'collector'}

    def current(self, serial):
        # Streaming a public snapshot needs the registry lock. Only expiry can
        # change the lease, so recheck it under the maintenance gate.
        with self.store.lock:
            row = self._read_row(serial)
            if row is None or row['state'] != 'active' or row['expires'] > time.time():
                return self._public(row)
        with self.maintenance._lock, self._transaction():
            return self._public(self._row(serial))

    def _matches(self, row, actor, client_id, proof):
        native = self._decision('match', row, 'allow', 'stale-lease', actor=actor, client_id=client_id, proof=proof)
        if native is not None:
            return native['code'] == 'allow'
        return (proof is not None and 'delegate' not in proof and row['actor'] == actor
                and (actor != 'web' or row['client_id'] == client_id) and self._matches_proof(row, proof))

    @staticmethod
    def _matches_proof(row, proof):
        return (row['id'] == proof['id'] and row['generation'] == proof['generation']
                and secrets.compare_digest(row['token_hash'], hashlib.sha256(proof['token'].encode()).hexdigest()))

    def check(self, serial, actor=None, client_id=None, *, required=False,
              registry_wait_outside_maintenance=False):
        if not serial:
            return
        context = getattr(self.local, 'context', None)
        proof = context[2] if context else None
        if required and proof is None:
            raise self._error('需要当前板卡的执行占用', 'lease-required')
        if actor is None:
            actor = context[0] if context else 'service'
        if client_id is None:
            client_id = context[1] if context else ''
        grants = getattr(self.manager, 'agent_grants', None)
        if grants is not None:
            from .agent_grants import GrantRevoked
            try:
                grants.check_actor(actor)
            except GrantRevoked as error:
                raise TransactionError(error.code, str(error), error.status) from None
        with self.maintenance.registry_check_locks(registry_wait_outside_maintenance):
            row = self._row(serial, observe=True)
            if proof is None and (row is None or row['state'] == 'released'):
                return
            decision = self._decision('check', row, 'allow', 'stale-lease', 'lease-recovery', 'input-owned',
                                      actor=actor, client_id=client_id, proof=proof)
            if decision is not None:
                code = decision['code']
                if code == 'allow':
                    return
                if code == 'stale-lease':
                    raise self._error('执行占用已结束，拒绝旧请求', code)
                if code == 'lease-recovery':
                    raise self._error('开发板执行占用等待恢复；须先核对原操作已停止', code)
                raise self._error()
            if row is None or row['state'] == 'released':
                if proof is not None:
                    raise self._error('执行占用已结束，拒绝旧请求', 'stale-lease')
                return
            if row['state'] != 'active':
                raise self._error('开发板执行占用等待恢复；须先核对原操作已停止', 'lease-recovery')
            delegated = (proof is not None and proof.get('delegate') == actor
                         and row['actor'].startswith('fleet/') and self._matches_proof(row, proof))
            if not delegated and not self._matches(row, actor, client_id, proof):
                raise self._error()

    def _idle(self, serial):
        resource = 'board:' + serial
        active = self.store.db.execute(
            "SELECT 1 FROM tasks t WHERE t.state IN ('queued','running') AND t.kind != 'team-plan' AND ("
            'EXISTS(SELECT 1 FROM task_targets x WHERE x.task_id=t.id AND x.serial=?) OR '
            'EXISTS(SELECT 1 FROM task_board_targets x WHERE x.task_id=t.id AND x.serial=?)) LIMIT 1',
            (serial, serial)).fetchone()
        try:
            decision, _ = self.maintenance._plan_resources('lease-idle', [resource], background_task=bool(active))
        except MaintenancePolicyUnavailable as error:
            raise self._error(str(error), 'lease-worker-unavailable', error.status) from None
        if decision['code'] in ('held', 'local-activity'):
            raise self._error('开发板仍有操作或恢复占用', 'busy')
        if decision['code'] == 'background-task':
            raise self._error('开发板后台任务尚未结束', 'busy')

    def claim(self, serial, actor, client_id='', ttl=300, *, fleet_claim=None, connection_id=''):
        self._ttl(ttl)
        boards = getattr(self.manager, 'boards', {})
        if serial not in boards:
            raise self._error('执行占用需要已登记的板卡身份', 'not-found', 404)
        if inventory_only_board(boards[serial]):
            raise self._error('执行占用需要当前板卡已核实的身份', 'not-found', 404)
        if fleet_claim is not None:
            if (not actor.startswith('fleet/') or not connection_id or not isinstance(fleet_claim, dict)
                    or set(fleet_claim) != {'id', 'token', 'expires_before'}
                    or type(fleet_claim['expires_before']) is not int or not 0 <= fleet_claim['expires_before'] <= 2**63-1
                    or not isinstance(fleet_claim['id'], str) or not re.fullmatch('[0-9a-f]{32}', fleet_claim['id'])
                    or not isinstance(fleet_claim['token'], str)
                    or not re.fullmatch('[a-zA-Z0-9_-]{43}', fleet_claim['token'])):
                raise self._error('无效的中心分配证明', 'invalid-lease', 400)
            token, lease_id = fleet_claim['token'], fleet_claim['id']
        with self.maintenance._lock, self._transaction():
            row = self._row(serial)
            if fleet_claim is not None:
                prior = self.store.db.execute('SELECT * FROM fleet_claims WHERE id=?', (lease_id,)).fetchone()
                if prior:
                    proof = {'id': lease_id, 'generation': prior['generation'], 'token': token}
                    if (prior['connection_id'] == connection_id and prior['serial'] == serial and row
                            and row['state'] == 'active' and self._matches(row, actor, client_id, proof)):
                        return {'ok': True, 'input_owner': self._public(row), 'execution_lease': proof}
                    raise self._error('原分配已失效，请核对工位占用', 'stale-lease')
            if row is not None and row['state'] != 'released':
                raise self._error('已有板级执行占用；请查询原占用，不重复申请')
            self._idle(serial)
            from .tasks import TaskError
            try:
                self.maintenance._check_attachment(serial, actor, client_id)
            except TaskError as error:
                raise self._error(str(error), 'busy', error.status) from None
            now = time.time()
            decision = self._decision('claim', row, 'issued', 'not-issued', 'input-owned',
                                      allocation=fleet_claim, now=now, ttl=ttl)
            if decision is None:
                expires = min(now + ttl, fleet_claim['expires_before']) if (
                    fleet_claim and fleet_claim['expires_before']) else now + ttl
                if fleet_claim is None:
                    token, lease_id = secrets.token_urlsafe(32), secrets.token_hex(16)
                generation = row['generation'] + 1 if row else 1
                token_hash = hashlib.sha256(token.encode()).hexdigest()
            else:
                if decision['code'] == 'input-owned':
                    raise self._error('已有板级执行占用；请查询原占用，不重复申请')
                if decision['code'] == 'not-issued':
                    raise self._error('分配已到期，工位尚未签发占用', 'not-issued', 409)
                proof = self._proof(decision.get('proof'))
                expires = decision.get('expires')
                token_hash = decision.get('token_hash')
                if (type(expires) not in (int, float) or not now < expires <= now + ttl
                        or not isinstance(token_hash, str) or not re.fullmatch('[a-f0-9]{64}', token_hash)):
                    raise self._error('工位组件返回了无效的占用凭证', 'lease-worker-unavailable', 503)
                token, lease_id, generation = proof['token'], proof['id'], proof['generation']
            if expires <= time.time():
                raise self._error('分配已到期，工位尚未签发占用', 'not-issued', 409)
            if fleet_claim is not None:
                self.store.db.execute('INSERT INTO fleet_claims(id,serial,connection_id,actor,generation) '
                                      'VALUES(?,?,?,?,?)', (lease_id, serial, connection_id, actor, generation))
            self.store.db.execute('INSERT OR REPLACE INTO board_input_owners '
                '(serial,id,actor,client_id,generation,token_hash,state,expires,updated) VALUES(?,?,?,?,?,?,?,?,?)',
                (serial, lease_id, actor, client_id if actor == 'web' else '', generation,
                 token_hash, 'active', expires, now))
            result = self._public(self._row(serial))
            self.store.db.execute('INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)',
                                  (serial, now, actor, 'input-claim-board', lease_id))
        return {'ok': True, 'input_owner': result,
                'execution_lease': {'id': lease_id, 'generation': generation, 'token': token}}

    def renew(self, serial, actor, client_id, proof, ttl=300):
        self._ttl(ttl)
        proof = self._proof(proof)
        with self.maintenance._lock, self._transaction():
            row = self._row(serial)
            now = time.time()
            decision = self._decision('renew', row, 'allow', 'stale-lease', actor=actor, client_id=client_id,
                                      proof=proof, now=now, ttl=ttl)
            if (decision is not None and decision['code'] != 'allow') or (decision is None and (
                    row is None or row['state'] != 'active' or not self._matches(row, actor, client_id, proof))):
                raise self._error('执行占用已过期或被替换，未续期', 'stale-lease')
            expires = now + ttl if decision is None else decision.get('expires')
            if type(expires) not in (int, float) or not now < expires <= now + ttl:
                raise self._error('工位组件返回了无效的续期时间', 'lease-worker-unavailable', 503)
            self.store.db.execute('UPDATE board_input_owners SET expires=?,updated=? WHERE serial=?',
                                  (expires, now, serial))
            return {'ok': True, 'input_owner': self._public(self._row(serial)), 'execution_lease': proof}

    def release(self, serial, actor, client_id, proof, *, stopped=False, reason=''):
        proof = self._proof(proof)
        with self.maintenance._lock, self._transaction():
            row = self._row(serial)
            confirmed = stopped is True and isinstance(reason, str) and bool(reason.strip()) and len(reason.encode()) <= 2048
            decision = self._decision('release', row, 'allow', 'stale-lease', 'already-released', 'lease-recovery',
                                      actor=actor, client_id=client_id, proof=proof, stopped=confirmed)
            if decision is None:
                if row is None or not self._matches(row, actor, client_id, proof):
                    raise self._error('只能释放自己的当前执行占用', 'stale-lease')
                if row['state'] == 'released':
                    return {'ok': True, 'input_owner': None}
                if row['state'] == 'recovery' and not confirmed:
                    raise self._error('请核对原操作停止并填写恢复原因', 'lease-recovery')
            else:
                if decision['code'] == 'stale-lease':
                    raise self._error('只能释放自己的当前执行占用', 'stale-lease')
                if decision['code'] == 'already-released':
                    return {'ok': True, 'input_owner': None}
                if decision['code'] == 'lease-recovery':
                    raise self._error('请核对原操作停止并填写恢复原因', 'lease-recovery')
            self._idle(serial)
            self._release(serial, actor, row, reason)
            return {'ok': True, 'input_owner': None}

    def recover(self, serial, actor, expected_generation, *, stopped=False, reason=''):
        if actor != 'web':
            raise self._error('仅人工主访问身份可以恢复其他执行者的占用', 'forbidden', 403)
        if (type(expected_generation) is not int or stopped is not True or not isinstance(reason, str)
                or not reason.strip() or len(reason.encode()) > 2048 or not 1 <= expected_generation <= 2**63-1):
            raise self._error('恢复需要原占用代次、停止确认与原因', 'invalid-lease', 400)
        with self.maintenance._lock, self._transaction():
            row = self._row(serial)
            decision = self._decision('recover', row, 'allow', 'stale-lease', expected_generation=expected_generation)
            if (decision is not None and decision['code'] != 'allow') or (decision is None and (
                    row is None or row['generation'] != expected_generation or row['state'] == 'released')):
                raise self._error('原占用已变化，请重新观察', 'stale-lease')
            # Fence the old owner before asking it to stop. The caller retries
            # recovery after observing termination; no input is replayed here.
            self.store.db.execute("UPDATE board_input_owners SET state='recovery',updated=? WHERE serial=?",
                                  (time.time(), serial))
        with self.maintenance._lock, self._transaction():
            current = self._row(serial)
            decision = self._decision('recover', current, 'allow', 'stale-lease',
                                      expected_generation=row['generation'], expected_id=row['id'])
            if (decision is not None and decision['code'] != 'allow') or (decision is None and (
                    current is None or current['id'] != row['id'] or current['generation'] != row['generation']
                    or current['state'] != 'recovery')):
                raise self._error('原占用已变化，请重新观察', 'stale-lease')
            self._idle(serial)
            self._release(serial, actor, current, reason)
        return {'ok': True, 'input_owner': None}

    def _release(self, serial, actor, row, reason):
        now = time.time()
        changed = self.store.db.execute("UPDATE board_input_owners SET state='released',updated=? "
            "WHERE serial=? AND id=? AND generation=? AND state!='released'",
            (now, serial, row['id'], row['generation'])).rowcount
        if changed != 1:
            raise self._error('原占用已变化，请重新观察', 'stale-lease')
        self.store.db.execute('INSERT INTO events(serial,ts,actor,action,detail) VALUES(?,?,?,?,?)',
                              (serial, now, actor, 'input-release-board', row['id'] + (': ' + reason if reason else '')))

    def fence_actor(self, actor):
        with self.maintenance._lock, self._transaction():
            self.store.db.execute("UPDATE board_input_owners SET state='recovery',updated=? "
                                  "WHERE actor=? AND state='active'", (time.time(), actor))
