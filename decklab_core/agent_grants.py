"""Persistent, revocable bearer grants for shared agent access."""
import hashlib
import hmac
from contextlib import contextmanager
import os
import re
import secrets
import sqlite3
import threading
import time
from .compat import FLEET_ALLOCATION_GRANT_PREFIX, FLEET_GRANT_PREFIX, FLEET_GRANT_PREFIXES, GRANT_PREFIXES
from .collaboration import COLLABORATOR_FIELDS, ROLES, collaboration_name, collaboration_role
from .schema import initialize


GRANT_FIELDS = ('id,actor,scope,serial,created,expires,revoked,key,connection_id,'
                'revocation_generation,backend_confirmed_generation,name,issuer,role')
ADMIN_SESSION_SECONDS = 8 * 60 * 60


class GrantRevoked(RuntimeError):
    code, status = 'authorization-revoked', 403


def validate_revocation(actor, generation):
    if (not isinstance(actor, str) or not re.fullmatch(r'shared-agent/[0-9a-f]{16}', actor)
            or type(generation) is not int or not 1 <= generation <= 2 ** 63 - 1):
        raise ValueError('invalid agent revocation')


class AgentGrantStore:
    def __init__(self, path):
        if path != ':memory:':
            os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)
        self.lock = threading.RLock()
        self.db = sqlite3.connect(path, check_same_thread=False, timeout=10)
        self.db.row_factory = sqlite3.Row
        try:
            self.schema_backup = initialize(self.db, path, 'grants')
            self.db.execute('PRAGMA journal_mode=WAL')
        except Exception:
            self.db.close()
            raise

    def issue(self, scope, serial='', ttl=None, key='', connection_id='', *, name='', issuer='', role='', fleet=None):
        if scope not in ('all', 'device', 'connection') or (scope == 'device' and not serial):
            raise ValueError('invalid grant scope')
        if scope == 'connection' and (not isinstance(key, str) or not key or len(key) > 256
                or not isinstance(connection_id, str) or not connection_id or len(connection_id) > 80):
            raise ValueError('invalid connection grant target')
        if ttl is not None and (type(ttl) is not int or ttl <= 0):
            raise ValueError('invalid grant lifetime')
        name = collaboration_name(name, required=False)
        if not isinstance(role, str) or role and role not in ROLES:
            raise ValueError('请选择有效的 Agent 角色')
        grant_id = secrets.token_hex(8)
        prefix = 'decklab-ag-'
        if fleet:
            prefix = FLEET_ALLOCATION_GRANT_PREFIX if fleet.allocation else FLEET_GRANT_PREFIX
        token = prefix + secrets.token_urlsafe(32)
        now = int(time.time())
        grant = {'id': grant_id, 'actor': 'shared-agent/' + grant_id,
                 'scope': scope, 'serial': serial if scope == 'device' else '',
                 'key': key if scope == 'connection' else '',
                 'connection_id': connection_id if scope == 'connection' else '',
                 'created': now, 'expires': now + ttl if ttl else None, 'revoked': None,
                 'revocation_generation': 0, 'backend_confirmed_generation': 0, 'name': name, 'issuer': issuer, 'role': role}
        with self.lock, self.db:
            if fleet:
                if scope != 'device' or role != 'maintainer' or not ttl or issuer or serial != fleet.serial:
                    raise ValueError('invalid maintenance grant')
                self.db.execute('BEGIN IMMEDIATE')
                if fleet.expires <= now:
                    raise GrantRevoked('维护票据已过期，请回中心重新获取')
                self.db.execute('DELETE FROM fleet_maintenance_redemptions WHERE ticket_expires<=? AND NOT EXISTS ('
                                'SELECT 1 FROM grants WHERE grants.id=grant_id AND grants.expires>?)', (now, now))
                if not self.db.execute(
                        'INSERT OR IGNORE INTO fleet_maintenance_redemptions VALUES(?,?,?,?,?)',
                        (fleet.nonce, grant_id, fleet.node, fleet.purpose, fleet.expires)).rowcount:
                    raise GrantRevoked('维护票据已使用，请回中心重新获取')
                if fleet.allocation:
                    self.db.execute('DELETE FROM fleet_maintenance_allocations WHERE NOT EXISTS '
                                    '(SELECT 1 FROM fleet_maintenance_redemptions r '
                                    'WHERE r.grant_id=fleet_maintenance_allocations.grant_id)')
                    self.db.execute('INSERT INTO fleet_maintenance_allocations VALUES(?,?,?,?)',
                                    (grant_id, fleet.allocation, fleet.resource, fleet.connection))
            if issuer:
                self.db.execute('BEGIN IMMEDIATE')
                member = self.db.execute('SELECT role,expires FROM collaborators WHERE id=? AND revoked IS NULL '
                                         'AND expires>? AND delegate=1', (issuer, now)).fetchone()
                if not member:
                    raise GrantRevoked('该协作者当前无权发放 Agent 授权')
                grant['expires'] = min(grant['expires'] or member['expires'], member['expires'])
                role = role or member['role']
                if ROLES.index(role) > ROLES.index(member['role']):
                    raise GrantRevoked('Agent 的角色不能超过授权人的权限')
                grant['role'] = role
            self.db.execute('INSERT INTO grants '
                            '(id,token_hash,actor,scope,serial,created,expires,revoked,key,connection_id,name,issuer,role) '
                            'VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)',
                            (grant_id, hashlib.sha256(token.encode()).hexdigest(),
                             grant['actor'], scope, grant['serial'], now, grant['expires'], None,
                             grant['key'], grant['connection_id'], name, issuer, role))
        return token, grant

    def lookup(self, token):
        if not isinstance(token, str) or not token.startswith(GRANT_PREFIXES) or len(token) > 128:
            return None
        digest = hashlib.sha256(token.encode()).hexdigest()
        with self.lock:
            row = self.db.execute('SELECT ' + GRANT_FIELDS + ' '
                                  'FROM grants WHERE token_hash=?', (digest,)).fetchone()
            if not row or row['revoked'] is not None or (row['expires'] is not None and row['expires'] <= time.time()):
                return None
            if not token.startswith(FLEET_GRANT_PREFIXES):
                return dict(row)
            fleet = self.db.execute('SELECT r.node_id,r.purpose,a.allocation_id,a.resource_id,a.connection_id '
                                    'FROM fleet_maintenance_redemptions r LEFT JOIN fleet_maintenance_allocations a '
                                    'ON a.grant_id=r.grant_id WHERE r.grant_id=?', (row['id'],)).fetchone()
            if not fleet or bool(fleet['allocation_id']) != token.startswith(FLEET_ALLOCATION_GRANT_PREFIX):
                return None
            return dict(row, fleet_maintenance={key: fleet[key] for key in fleet.keys() if fleet[key] is not None})

    def center_actor(self, actor):
        """Whether the actor's grant was redeemed from a center maintenance ticket."""
        with self.lock:
            return self.db.execute('SELECT 1 FROM grants g JOIN fleet_maintenance_redemptions r ON r.grant_id=g.id '
                                   'WHERE g.actor=? LIMIT 1', (actor,)).fetchone() is not None

    def list(self, issuer=None):
        with self.lock:
            where, args = (' WHERE issuer=?', (issuer,)) if issuer is not None else ('', ())
            rows = self.db.execute('SELECT ' + GRANT_FIELDS + ',(SELECT name FROM collaborators WHERE id=grants.issuer) AS issuer_name'
                                   ' FROM grants' + where +
                                   ' ORDER BY created DESC, id DESC LIMIT 200', args).fetchall()
        return [dict(row) for row in rows]

    def revoke(self, grant_id):
        """Compatibility helper; every first revocation also queues backend delivery."""
        result = self.revoke_request(grant_id, active_only=True)
        return result['actor'] if result else None

    def revoke_request(self, grant_id, *, active_only=False, issuer=None):
        """Commit token denial and its durable notification in one transaction."""
        with self.lock:
            row = self.db.execute('SELECT ' + GRANT_FIELDS + ' FROM grants WHERE id=?',
                                  (grant_id,)).fetchone()
            if not row or active_only and row['revoked'] is not None or issuer is not None and row['issuer'] != issuer:
                return None
            if row['revoked'] is None:
                self.db.execute('UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 '
                                'WHERE id=? AND revoked IS NULL', (int(time.time()), grant_id))
            self.db.commit()
            return dict(self.db.execute('SELECT ' + GRANT_FIELDS + ' FROM grants WHERE id=?',
                                        (grant_id,)).fetchone())

    def invite_collaborator(self, name, role, delegate, ttl):
        name = collaboration_name(name)
        role, delegate = collaboration_role(role, delegate)
        if type(ttl) is not int or not 60 <= ttl <= 30 * 86400:
            raise ValueError('邀请有效期应介于 1 分钟和 30 天之间')
        now = int(time.time())
        token = 'member-' + secrets.token_urlsafe(32)
        digest = hashlib.sha256(token.encode()).hexdigest()
        member_id = secrets.token_hex(8)
        with self.lock, self.db:
            self.db.execute('INSERT INTO collaborators VALUES(?,?,?,?,?,?,?,NULL)',
                            (member_id, digest, name, role, delegate, now, now + ttl))
        return token, dict(id=member_id, name=name, role=role, delegate=delegate, created=now, expires=now + ttl, revoked=None)

    def collaborator(self, token):
        if not isinstance(token, str) or not re.fullmatch(r'member-[A-Za-z0-9_-]{43}', token):
            return None
        digest = hashlib.sha256(token.encode()).hexdigest()
        with self.lock:
            row = self.db.execute('SELECT ' + COLLABORATOR_FIELDS + ' FROM collaborators '
                'WHERE token_hash=? AND revoked IS NULL AND expires>?', (digest, time.time())).fetchone()
            return dict(row, delegate=bool(row['delegate'])) if row else None

    def collaborators(self):
        with self.lock:
            rows = self.db.execute('SELECT ' + COLLABORATOR_FIELDS + ' FROM collaborators '
                                   'ORDER BY created DESC,id DESC LIMIT 200').fetchall()
            return [dict(row, delegate=bool(row['delegate'])) for row in rows]

    def open_admin_session(self, password):
        token = secrets.token_urlsafe(32)
        digest = hashlib.sha256(token.encode()).hexdigest()
        proof = hmac.new(password.encode(), token.encode(), hashlib.sha256).hexdigest()
        now = int(time.time())
        with self.lock, self.db:
            self.db.execute('DELETE FROM administrator_sessions WHERE expires<=?', (now,))
            self.db.execute('INSERT INTO administrator_sessions VALUES(?,?,?)', (digest, proof, now + ADMIN_SESSION_SECONDS))
        return token

    def admin_session(self, token, password):
        if not password or not re.fullmatch(r'[A-Za-z0-9_-]{43}', token):
            return False
        digest = hashlib.sha256(token.encode()).hexdigest()
        with self.lock:
            row = self.db.execute('SELECT password_proof FROM administrator_sessions WHERE token_hash=? AND expires>?',
                                  (digest, time.time())).fetchone()
        return bool(row and hmac.compare_digest(row['password_proof'],
                    hmac.new(password.encode(), token.encode(), hashlib.sha256).hexdigest()))

    def close_admin_session(self, token):
        if re.fullmatch(r'[A-Za-z0-9_-]{43}', token):
            with self.lock, self.db:
                self.db.execute('DELETE FROM administrator_sessions WHERE token_hash=?',
                                (hashlib.sha256(token.encode()).hexdigest(),))

    def change_collaborator(self, member_id, *, name='', role='', delegate=False, revoke=False):
        if not isinstance(member_id, str) or not re.fullmatch(r'[0-9a-f]{16}', member_id):
            raise ValueError('无效的协作者编号')
        if not revoke:
            name = collaboration_name(name)
            role, delegate = collaboration_role(role, delegate)
        now = int(time.time())
        with self.lock, self.db:
            if revoke:
                cursor = self.db.execute('UPDATE collaborators SET revoked=COALESCE(revoked,?) WHERE id=?', (now, member_id))
            else:
                cursor = self.db.execute('UPDATE collaborators SET name=?,role=?,delegate=? '
                    'WHERE id=? AND revoked IS NULL AND expires>?', (name, role, delegate, member_id, now))
            if not cursor.rowcount:
                return False
            if revoke or not delegate:
                self.db.execute('UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 '
                                'WHERE issuer=? AND revoked IS NULL', (now, member_id))
            else:
                allowed = ROLES[:ROLES.index(role) + 1]
                placeholders = ','.join('?' for _ in allowed)
                self.db.execute('UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 '
                    'WHERE issuer=? AND revoked IS NULL AND role NOT IN (' + placeholders + ')', (now, member_id, *allowed))
            return True

    def pending_revocations(self):
        with self.lock:
            # Expiration must also stop work already admitted by the backend.
            self.db.execute('UPDATE grants SET revoked=?,revocation_generation=revocation_generation+1 '
                            'WHERE revoked IS NULL AND expires IS NOT NULL AND expires<=?',
                            (int(time.time()), time.time()))
            self.db.commit()
            rows = self.db.execute('SELECT ' + GRANT_FIELDS + ' FROM grants WHERE revoked IS NOT NULL '
                                   'AND backend_confirmed_generation<revocation_generation '
                                   'ORDER BY revoked,id').fetchall()
            return [dict(row) for row in rows]

    def confirm_revocation(self, grant_id, generation):
        if type(generation) is not int or generation <= 0:
            return False
        with self.lock, self.db:
            return bool(self.db.execute('UPDATE grants SET backend_confirmed_generation=? '
                'WHERE id=? AND revoked IS NOT NULL AND revocation_generation=? '
                'AND backend_confirmed_generation<?',
                (generation, grant_id, generation, generation)).rowcount)

    def block_actor(self, actor, generation):
        """Backend fence: persist before cancelling any live actor resources."""
        validate_revocation(actor, generation)
        with self.lock, self.db:
            self.db.execute('INSERT INTO actor_revocations VALUES(?,?,?) '
                            'ON CONFLICT(actor) DO UPDATE SET generation=MAX(generation,excluded.generation),'
                            'updated=excluded.updated', (actor, generation, time.time()))
            return self.db.execute('SELECT generation FROM actor_revocations WHERE actor=?',
                                   (actor,)).fetchone()[0]

    def check_actor(self, actor, generation=None):
        if not isinstance(actor, str) or not actor.startswith('shared-agent/'):
            return
        if generation is not None and (type(generation) is not int or generation != 0):
            raise GrantRevoked('Agent authorization generation is no longer current')
        with self.lock:
            blocked = self.db.execute('SELECT generation FROM actor_revocations WHERE actor=?',
                                      (actor,)).fetchone()
            # On a local collector the original grant and fence share this store.
            grant = self.db.execute('SELECT revoked,expires FROM grants WHERE actor=?', (actor,)).fetchone()
        if blocked or grant and (grant['revoked'] is not None
                                or grant['expires'] is not None and grant['expires'] <= time.time()):
            raise GrantRevoked('Agent authorization has been revoked or expired')

    def close(self):
        with self.lock:
            self.db.close()


def attach_agent_grants(manager, path):
    """The collector and HTTPS backend use the same authorization store format."""
    grants = path if isinstance(path, AgentGrantStore) else AgentGrantStore(path)
    manager.agent_grants = grants
    if getattr(getattr(manager, 'agent_requests', None), 'grants', None) is not grants:
        manager.agent_requests = ActorRequests(grants)
    tasks = getattr(manager, 'tasks', None)
    if tasks is not None:
        tasks.agent_grants = grants
    return grants


class ActorRequests:
    """In-flight synchronous requests are part of the backend stop receipt."""
    def __init__(self, grants):
        self.grants, self.lock, self.active = grants, threading.Lock(), {}

    @contextmanager
    def scope(self, actor):
        with self.grants.lock:
            self.grants.check_actor(actor)
            with self.lock:
                self.active[actor] = self.active.get(actor, 0) + 1
        try:
            yield
        finally:
            with self.lock:
                count = self.active[actor] - 1
                if count:
                    self.active[actor] = count
                else:
                    self.active.pop(actor)
            self.grants.check_actor(actor)

    def actor_stopped(self, actor):
        with self.lock:
            return not self.active.get(actor, 0)


@contextmanager
def actor_request(manager, actor):
    requests = getattr(manager, 'agent_requests', None)
    if requests is None:
        grants = getattr(manager, 'agent_grants', None)
        if grants is not None:
            with grants.lock:
                requests = getattr(manager, 'agent_requests', None)
                if requests is None:
                    requests = manager.agent_requests = ActorRequests(grants)
    if requests is None:
        yield
    else:
        with requests.scope(actor):
            yield


def actor_requests_stopped(manager, actor):
    requests = getattr(manager, 'agent_requests', None)
    return requests is None or requests.actor_stopped(actor)


def revoke_backend_actor(manager, actor, generation):
    """Fence first; acknowledge only a positively observed stopped actor.

    Repeating this call is intentional: cancellation or a lost reply does not
    establish that an old request, worker, or transport finished cleanup.
    """
    from .transactions import transactions_for, TransactionError

    grants = manager.agent_grants
    current = grants.block_actor(actor, generation)
    from .board_ownership import ownership_for
    ownership = ownership_for(manager)
    if ownership is not None:
        ownership.fence_actor(actor)
    closed, stopped = 0, True
    tasks = getattr(manager, 'tasks', None)
    if tasks is not None:
        tasks.cancel_actor(actor)
        check = getattr(tasks, 'actor_stopped', None)
        stopped = bool(check and check(actor))
    native_registry = getattr(tasks, 'registry_owner', None)
    native_board = getattr(native_registry, 'runtime', None) in ('board', 'station')
    store = getattr(manager, 'store', None)
    desktop = getattr(manager, 'desktop', None)
    if desktop is not None:
        closed += desktop.close_actor(actor)
    for device in manager.all_devices():
        transactions = transactions_for(device)
        active = transactions.snapshot()
        owner = transactions.local_ownership() if native_board else transactions.ownership()
        if active and active['actor'] == actor:
            try:
                transactions.cancel(active['id'], actor)
            except TransactionError as error:
                if error.code != 'not-found':
                    raise
        if owner and owner['actor'] == actor:
            try:
                transactions.release(owner['id'], actor)
            except TransactionError as error:
                if error.code != 'not-found':
                    raise
        with device.sessions_lock:
            sessions = list(device.ssh_sessions.items())
        for sid, session in sessions:
            if session.actor == actor:
                with grants.lock:
                    pending = getattr(manager, '_revoking_sessions', None)
                    if pending is None:
                        pending = manager._revoking_sessions = {}
                    pending.setdefault(actor, {})[id(session)] = session
                closed += bool(device.close_session(sid))
            else:
                release = getattr(session, 'revoke_actor', None)
                if release:
                    release(actor)
        active = transactions.snapshot()
        if active and active['actor'] == actor:
            stopped = False
        with device.sessions_lock:
            if any(session.actor == actor for session in device.ssh_sessions.values()):
                stopped = False
        # The exclusive Go board owner records its lease fence atomically.
        if (store is not None and device.serial
                and ((active and active['actor'] == actor) or (owner and owner['actor'] == actor))):
            store.event(device.serial, 'service', 'agent-revoke', actor)
    with grants.lock:
        pending = getattr(manager, '_revoking_sessions', {})
        sessions = pending.get(actor, {})
        alive = {key: session for key, session in sessions.items()
                 if getattr(session, '_thread', None) is not None and session._thread.is_alive()}
        if alive:
            pending[actor] = alive
            stopped = False
        else:
            pending.pop(actor, None)
    stopped = actor_requests_stopped(manager, actor) and stopped
    return {'ok': True, 'actor': actor, 'revocation_generation': current,
            'sessions_closed': stopped, 'closed_sessions': closed}
