"""Durable team resource directory, allocation queue, and outbound node mailbox."""
import hashlib
import hmac
import json
import os
import re
import secrets
import sqlite3
import threading
import time
from contextlib import contextmanager


class FleetError(Exception):
    def __init__(self, status, code):
        super().__init__(code)
        self.status = status
        self.code = code


def text(value, maximum=128):
    if not isinstance(value, str) or not value.strip() or len(value) > maximum or not value.isprintable():
        raise FleetError(400, 'invalid-text')
    return value


def keys(body, required, allowed):
    if not isinstance(body, dict) or not required <= body.keys() or body.keys() - allowed:
        raise FleetError(400, 'invalid-fields')


def encode(value):
    return json.dumps(value, sort_keys=True, ensure_ascii=False, separators=(',', ':'), allow_nan=False)


def digest(value):
    return hashlib.sha256(value.encode()).hexdigest()


def public_receipt(value):
    if isinstance(value, dict):
        private = {'execution_lease', 'token', 'password', 'ssh_password', 'authorization',
                   'cookie', 'client_secret', 'private_key', 'api_key'}
        return {key: public_receipt(item) for key, item in value.items()
                if key.lower().replace('-', '_') not in private}
    if isinstance(value, list):
        return [public_receipt(item) for item in value]
    return value


def token_hash(token):
    if not isinstance(token, str) or not 32 <= len(token) <= 256 or not token.isascii():
        raise FleetError(401, 'invalid-token')
    return digest(token)


def uid():
    return secrets.token_hex(16)


def request_key(value):
    if not isinstance(value, str) or not re.fullmatch(r'[A-Za-z0-9_-]{8,100}', value):
        raise FleetError(400, 'invalid-request-id')
    return value


def caps(value):
    if (not isinstance(value, list) or len(value) > 64 or any(
            not isinstance(item, str) or not re.fullmatch(r'[a-z0-9-]{1,64}', item) for item in value)):
        raise FleetError(400, 'invalid-capabilities')
    return sorted(set(value))


def ttl(value):
    if type(value) is not int or not 30 <= value <= 3600:
        raise FleetError(400, 'invalid-ttl')
    return value


SCHEMA = """
CREATE TABLE IF NOT EXISTS projects(token TEXT PRIMARY KEY, project TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS invites(token TEXT PRIMARY KEY, project TEXT NOT NULL, pool TEXT NOT NULL,
    expires INTEGER NOT NULL, node TEXT);
CREATE TABLE IF NOT EXISTS nodes(id TEXT PRIMARY KEY, token TEXT NOT NULL UNIQUE, project TEXT NOT NULL,
    pool TEXT NOT NULL, name TEXT NOT NULL, seen INTEGER NOT NULL, paused INTEGER NOT NULL, revoked INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS node_versions(node TEXT PRIMARY KEY, version TEXT NOT NULL, seen INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS station_certificate_names(name TEXT PRIMARY KEY, node TEXT NOT NULL,
    position INTEGER, reserved_until INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS station_certificates(node TEXT PRIMARY KEY, request TEXT NOT NULL,
    issued INTEGER NOT NULL, response TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS resources(node TEXT NOT NULL, id TEXT NOT NULL, serial TEXT NOT NULL,
    model TEXT NOT NULL, caps TEXT NOT NULL, available INTEGER NOT NULL, connection TEXT NOT NULL,
    PRIMARY KEY(node,id));
CREATE INDEX IF NOT EXISTS inventory_serial ON resources(serial);
CREATE TABLE IF NOT EXISTS allocations(id TEXT PRIMARY KEY, project TEXT NOT NULL, request_key TEXT NOT NULL,
    spec TEXT NOT NULL, state TEXT NOT NULL, node TEXT, resource TEXT, serial TEXT, connection TEXT,
    created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, UNIQUE(project,request_key));
CREATE INDEX IF NOT EXISTS allocated_resource ON allocations(node,resource,state);
CREATE TABLE IF NOT EXISTS commands(id TEXT PRIMARY KEY, allocation TEXT NOT NULL, node TEXT,
    request_key TEXT, kind TEXT NOT NULL, args TEXT NOT NULL, args_hash TEXT NOT NULL, status TEXT NOT NULL, result TEXT NOT NULL,
    created INTEGER NOT NULL, UNIQUE(allocation,request_key));
CREATE INDEX IF NOT EXISTS node_mail ON commands(node,status);
CREATE TABLE IF NOT EXISTS handles(allocation TEXT NOT NULL, kind TEXT NOT NULL, value TEXT NOT NULL,
    PRIMARY KEY(allocation,kind,value));
"""


class FleetStore:
    def __init__(self, path, clock=time.time, heartbeat_timeout=90):
        self.path = str(path)
        self.clock = clock
        self.heartbeat_timeout = heartbeat_timeout
        self._writer = threading.Lock()
        # The store includes private project output and is also written by the CLI.
        fd = os.open(self.path, os.O_CREAT | os.O_RDWR, 0o600)
        try:
            if os.name == 'posix':
                os.fchmod(fd, 0o600)
        finally:
            os.close(fd)
        with self.transaction() as db:
            db.executescript(SCHEMA)

    @contextmanager
    def transaction(self):
        # SQLite admits one BEGIN IMMEDIATE at a time. Queue requests in this
        # process so simultaneous station polls do not repeatedly back off on
        # the same file. SQLite still mediates access from CLI processes.
        with self._writer:
            db = sqlite3.connect(self.path, timeout=10, isolation_level=None)
            db.row_factory = sqlite3.Row
            try:
                db.execute('BEGIN IMMEDIATE')
                yield db
                db.commit()
            finally:
                db.close()

    def project_token(self, project):
        token = secrets.token_urlsafe(32)
        with self.transaction() as db:
            db.execute('INSERT INTO projects VALUES (?,?)', (digest(token), text(project)))
        return token

    def invite(self, project, pool):
        if pool not in ('personal', 'rack'):
            raise FleetError(400, 'invalid-pool')
        token = secrets.token_urlsafe(32)
        with self.transaction() as db:
            db.execute('INSERT INTO invites VALUES (?,?,?,?,NULL)',
                       (digest(token), text(project), pool, int(self.clock()) + 900))
        return token

    def token_ids(self, project):
        with self.transaction() as db:
            rows = db.execute('SELECT substr(token,1,24) FROM projects WHERE project=? ORDER BY rowid', (text(project),))
            return [row[0] for row in rows]

    def _fence(self, db, aid):
        # Only the station can disprove a write whose delivery was attempted.
        db.execute("""UPDATE commands SET status=CASE status WHEN 'sent' THEN 'unknown' ELSE 'failed' END,
            result='{"error":"access-revoked"}',args='{}' WHERE allocation=? AND status IN ('queued','sent')""", (aid,))
        db.execute("UPDATE allocations SET state='recovery' WHERE id=?", (aid,))

    def revoke_token(self, project, token_id):
        if not re.fullmatch(r'[a-f0-9]{24}', token_id):
            raise FleetError(400, 'invalid-token-id')
        with self.transaction() as db:
            deleted = db.execute('DELETE FROM projects WHERE project=? AND substr(token,1,24)=?',
                                 (text(project), token_id))
            if not deleted.rowcount:
                raise FleetError(404, 'project-token-not-found')
            if db.execute('SELECT 1 FROM projects WHERE project=?', (project,)).fetchone():
                return
            # Last credential for the project. A fresh credential may observe
            # and release the original lease after reconciliation.
            active = db.execute("""SELECT a.id,a.state,a.node,n.revoked FROM allocations a
                LEFT JOIN nodes n ON n.id=a.node WHERE a.project=? AND a.state!='released'""", (project,)).fetchall()
            for allocation in active:
                aid = allocation['id']
                pending = db.execute("SELECT id FROM commands WHERE allocation=? AND kind='claim' AND status='queued'", (aid,)).fetchone()
                if pending or allocation['state'] == 'queued':
                    if pending:
                        self._unissued(db, aid, pending['id'])
                    db.execute("UPDATE allocations SET state='released' WHERE id=?", (aid,))
                elif not allocation['revoked']:
                    # The station is still reachable. Reconcile already-sent
                    # commands normally and request its own release in order.
                    db.execute("UPDATE allocations SET state='recovery' WHERE id=?", (aid,))
                    self._expire(db)
                    existing = db.execute("SELECT 1 FROM commands WHERE allocation=? AND kind='release' AND status IN ('queued','sent')", (aid,)).fetchone()
                    if not existing:
                        self._queue(db, aid, allocation['node'], 'release', {})
                    db.execute("UPDATE allocations SET state='releasing' WHERE id=?", (aid,))

    def revoke_node(self, node_id):
        with self.transaction() as db:
            node = db.execute('SELECT * FROM nodes WHERE id=?', (text(node_id),)).fetchone()
            if not node:
                raise FleetError(404, 'node-not-found')
            db.execute('UPDATE nodes SET revoked=1,paused=1 WHERE id=?', (node_id,))
            db.execute('DELETE FROM resources WHERE node=?', (node_id,))
            assigned = db.execute("SELECT id FROM allocations WHERE node=? AND state!='released'", (node_id,)).fetchall()
            for allocation in assigned:
                aid = allocation['id']
                pending = db.execute("SELECT id FROM commands WHERE allocation=? AND kind='claim' AND status='queued'", (aid,)).fetchone()
                if pending:
                    self._unissued(db, aid, pending['id'])
                else:
                    self._fence(db, aid)
            self._schedule(db, node['project'])

    def resolve_retired(self, aid, reason, stopped=False):
        with self.transaction() as db:
            row = db.execute("""SELECT a.*,n.revoked FROM allocations a JOIN nodes n ON a.node=n.id WHERE a.id=?""",
                             (text(aid),)).fetchone()
            if not row or row['state'] != 'recovery' or not row['revoked'] or not stopped:
                raise FleetError(409, 'confirm-stopped-on-revoked-node')
            cid = self._queue(db, aid, row['node'], 'operator-recovery', {}, status='ok')
            db.execute('UPDATE commands SET result=? WHERE id=?', (encode({'stopped': True, 'reason': text(reason, 500)}), cid))
            db.execute("UPDATE allocations SET state='released' WHERE id=?", (aid,))

    def _nodes(self, db, project):
        cutoff = int(self.clock()) - self.heartbeat_timeout
        rows = db.execute("""SELECT n.*, v.version FROM nodes n
            LEFT JOIN node_versions v ON v.node=n.id AND v.seen=n.seen
            WHERE n.project=? ORDER BY n.name,n.id""", (project,))
        return [{'id': r['id'], 'name': r['name'], 'pool': r['pool'], 'paused': bool(r['paused']),
                 'revoked': bool(r['revoked']), 'last_seen': r['seen'],
                 'online': not r['revoked'] and r['seen'] > cutoff,
                 **({'version': r['version']} if r['version'] is not None else {})} for r in rows]

    def project_nodes(self, project):
        with self.transaction() as db:
            return self._nodes(db, text(project))

    def nodes(self, token):
        with self.transaction() as db:
            return {'nodes': self._nodes(db, self._principal(db, token))}

    def _principal(self, db, token):
        row = db.execute('SELECT project FROM projects WHERE token=?', (token_hash(token),)).fetchone()
        if not row:
            raise FleetError(401, 'invalid-token')
        return row['project']

    def project(self, token):
        with self.transaction() as db:
            return self._principal(db, token)

    def enroll(self, invite, body):
        keys(body, {'name', 'token'}, {'name', 'token'})
        name = text(body['name'])
        node_hash = token_hash(body['token'])
        with self.transaction() as db:
            invitation = db.execute('SELECT * FROM invites WHERE token=?', (token_hash(invite),)).fetchone()
            if not invitation:
                raise FleetError(401, 'invalid-invitation')
            if invitation['node']:
                old = db.execute('SELECT * FROM nodes WHERE id=?', (invitation['node'],)).fetchone()
                if old and not old['revoked'] and hmac.compare_digest(old['token'], node_hash) and old['name'] == name:
                    return {'node_id': old['id']}
                raise FleetError(409, 'invitation-used')
            if invitation['expires'] <= self.clock():
                raise FleetError(401, 'invalid-invitation')
            if db.execute('SELECT 1 FROM nodes WHERE token=?', (node_hash,)).fetchone():
                raise FleetError(409, 'node-credential-in-use')
            node = uid()
            db.execute('INSERT INTO nodes VALUES (?,?,?,?,?,0,1,0)',
                       (node, node_hash, invitation['project'], invitation['pool'], name))
            db.execute('UPDATE invites SET node=? WHERE token=?', (node, digest(invite)))
            return {'node_id': node}

    def unenroll(self, token, body):
        keys(body, {'node_id'}, {'node_id'})
        node_id = text(body['node_id'])
        with self.transaction() as db:
            node = db.execute('SELECT id FROM nodes WHERE token=?', (token_hash(token),)).fetchone()
            if not node or node['id'] != node_id:
                raise FleetError(401, 'invalid-token')
            if db.execute("SELECT 1 FROM allocations WHERE node=? AND state!='released' LIMIT 1", (node_id,)).fetchone():
                raise FleetError(409, 'node-has-unsettled-allocations')
            # Keep the revoked identity so an exact retry can recover a lost reply.
            db.execute('UPDATE nodes SET revoked=1,paused=1 WHERE id=?', (node_id,))
            db.execute('DELETE FROM resources WHERE node=?', (node_id,))
            return {'node_id': node_id, 'retired': True}

    def assign_certificate_names(self, node_id, addresses):
        from .certificates import certificate_name

        names = list(dict.fromkeys(certificate_name(value) for value in addresses))
        if len(names) > 8:
            raise FleetError(400, 'too-many-station-certificate-addresses')
        with self.transaction() as db:
            station = db.execute('SELECT revoked FROM nodes WHERE id=?', (text(node_id),)).fetchone()
            if not station:
                raise FleetError(404, 'node-not-found')
            if station['revoked'] and names:
                raise FleetError(409, 'station-is-retired')
            db.execute('UPDATE station_certificate_names SET position=NULL WHERE node=?', (node_id,))
            db.execute('DELETE FROM station_certificate_names WHERE position IS NULL AND reserved_until<=?',
                       (int(self.clock()),))
            for index, name in enumerate(names):
                row = db.execute('SELECT node FROM station_certificate_names WHERE name=?', (name,)).fetchone()
                if row and row['node'] != node_id:
                    raise FleetError(409, 'station-certificate-address-already-assigned')
                db.execute("""INSERT INTO station_certificate_names(name,node,position) VALUES(?,?,?)
                    ON CONFLICT(name) DO UPDATE SET position=excluded.position""", (name, node_id, index))
        return {'node_id': node_id, 'names': names}

    def station_certificate(self, token, body, issuer):
        fields = {'csr'} if 'csr' in body else set()
        keys(body, fields, fields)
        with self.transaction() as db:
            entry = db.execute('SELECT id FROM nodes WHERE token=? AND revoked=0', (token_hash(token),)).fetchone()
            if not entry:
                raise FleetError(401, 'invalid-token')
            node = entry['id']
            names = [row['name'] for row in db.execute("""SELECT name FROM station_certificate_names
                WHERE node=? AND position IS NOT NULL ORDER BY position""", (node,))]
            if not names or any(not issuer.allowed(name) for name in names):
                raise FleetError(403, 'station-certificate-address-not-allowed')
            if not fields:
                return {'names': names}
            request = body['csr']
            if not isinstance(request, str) or not 1 <= len(request) <= 8192 or not request.isascii():
                raise FleetError(400, 'invalid-station-certificate-request')
            fingerprint = digest(encode([request, names, issuer.trust, issuer.intermediates]))
            now = int(self.clock())
            previous = db.execute('SELECT * FROM station_certificates WHERE node=?', (node,)).fetchone()
            if previous and previous['request'] == fingerprint:
                response = json.loads(previous['response'])
                if response['expires'] > now + 3600:
                    return response
            if previous and previous['issued'] > now - 60:
                raise FleetError(429, 'station-certificate-rate-limit')
            response = {**issuer.issue(body['csr'], names, now), 'names': names}
            db.execute('INSERT OR REPLACE INTO station_certificates VALUES(?,?,?,?)',
                       (node, fingerprint, now, encode(response)))
            db.execute("""UPDATE station_certificate_names SET reserved_until=max(reserved_until,?)
                WHERE node=? AND position IS NOT NULL""", (response['expires'], node))
            return response

    @staticmethod
    def _resource(item):
        required = {'id', 'serial', 'model', 'capabilities', 'available', 'connection_id'}
        keys(item, required, required)
        if type(item['available']) is not bool:
            raise FleetError(400, 'invalid-available')
        if not isinstance(item['model'], str) or not isinstance(item['connection_id'], str):
            raise FleetError(400, 'invalid-resource')
        if item['available'] and not item['connection_id']:
            raise FleetError(400, 'missing-binding')
        return (text(item['id']), text(item['serial']), text(item['model']) if item['model'] else '',
                encode(caps(item['capabilities'])), item['available'],
                text(item['connection_id']) if item['connection_id'] else '')

    def sync(self, token, body, *, version=None):
        with self.transaction() as db:
            node = db.execute('SELECT * FROM nodes WHERE token=? AND revoked=0', (token_hash(token),)).fetchone()
            if not node:
                raise FleetError(401, 'invalid-token')
            fields = {'resources', 'paused', 'receipts'}
            keys(body, fields, fields)
            inventory, receipts = body['resources'], body['receipts']
            if (type(body['paused']) is not bool or not isinstance(inventory, list) or len(inventory) > 5000
                    or not isinstance(receipts, list) or len(receipts) > 100):
                raise FleetError(400, 'invalid-sync')
            resources = [self._resource(item) for item in inventory]
            if len({r[0] for r in resources}) != len(resources):
                raise FleetError(400, 'duplicate-resource')
            node_id = node['id']
            now = int(self.clock())
            db.execute('UPDATE nodes SET seen=?,paused=? WHERE id=?', (now, body['paused'], node_id))
            # Keep the original nodes table layout so a previous center can
            # enroll and sync stations after a center rollback.
            if isinstance(version, str) and re.fullmatch(r'[0-9]{1,6}\.[0-9]{1,6}\.[0-9]{1,6}', version):
                db.execute("""INSERT INTO node_versions(node,version,seen) VALUES (?,?,?)
                    ON CONFLICT(node) DO UPDATE SET version=excluded.version, seen=excluded.seen""",
                    (node_id, version, now))
            else:
                db.execute('DELETE FROM node_versions WHERE node=?', (node_id,))
            db.execute('DELETE FROM resources WHERE node=?', (node_id,))
            db.executemany('INSERT INTO resources VALUES (?,?,?,?,?,?,?)',
                           ((node_id, *row) for row in resources))
            for receipt in receipts:
                self._receipt(db, node_id, receipt)
            self._schedule(db, node['project'])
            message = db.execute("""SELECT c.*, a.resource,a.serial,a.connection,a.expires FROM commands c
                JOIN allocations a ON c.allocation=a.id WHERE c.node=? AND c.status IN ('queued','sent')
                ORDER BY c.rowid LIMIT 1""", (node_id,)).fetchone()
            commands = []
            if message:
                db.execute("UPDATE commands SET status='sent',created=? WHERE id=? AND status='queued'",
                           (now, message['id']))
                args = json.loads(message['args'])
                valid_until = message['expires']
                if message['kind'] == 'claim':
                    issued_at = now if message['status'] == 'queued' else message['created']
                    valid_until = issued_at + args['ttl']
                elif message['kind'] in ('release', 'task-get', 'terminal-close'):
                    valid_until = 0
                commands.append({'command_id': message['id'], 'allocation_id': message['allocation'],
                                 'resource_id': message['resource'], 'serial': message['serial'],
                                 'connection_id': message['connection'], 'kind': message['kind'],
                                 'valid_until': valid_until, 'args': args})
            return {'commands': commands}

    def _queue(self, db, aid, node, kind, args, key=None, status='queued'):
        command = uid()
        payload = encode(args)
        db.execute('INSERT INTO commands VALUES (?,?,?,?,?,?,?,?,?,?)',
                   (command, aid, node, key, kind, payload, digest(payload), status, '{}', int(self.clock())))
        return command

    def _receipt(self, db, node, receipt):
        fields = {'command_id', 'status', 'result'}
        keys(receipt, fields, fields)
        status = receipt['status']
        if status not in ('ok', 'busy', 'failed', 'unknown') or not isinstance(receipt['result'], dict):
            raise FleetError(400, 'invalid-receipt')
        command = db.execute('SELECT * FROM commands WHERE node=? AND id=?',
                             (node, text(receipt['command_id']))).fetchone()
        if not command:
            raise FleetError(404, 'unknown-command')
        if command['status'] == 'queued':
            raise FleetError(409, 'undelivered-command')
        if command['status'] != 'sent':
            return  # The original receipt was committed but its HTTP response could have been lost.
        db.execute("UPDATE commands SET status=?,result=?,args='{}' WHERE id=?",
                   (status, encode(public_receipt(receipt['result'])), command['id']))
        aid, kind = command['allocation'], command['kind']
        args = json.loads(command['args'])
        handles = {'terminal-open': 'session_id', 'task-start': 'task_id'}
        if status == 'ok' and kind in handles:
            key = handles[kind]
            value = receipt['result'].get(key)
            if isinstance(value, str) and value:
                db.execute('INSERT OR IGNORE INTO handles VALUES (?,?,?)', (aid, key, value))
        if kind == 'claim' and status in ('failed', 'busy'):
            db.execute("""UPDATE resources SET available=0 WHERE node=? AND id=(
                SELECT resource FROM allocations WHERE id=?)""", (node, aid))
            pending_release = db.execute("SELECT id FROM commands WHERE allocation=? AND kind='release' AND status='queued'", (aid,)).fetchone()
            if pending_release:
                db.execute("UPDATE commands SET status='ok' WHERE id=?", (pending_release['id'],))
            db.execute("""UPDATE allocations SET state=?,node=NULL,resource=NULL,connection=NULL,serial=NULL
                WHERE id=?""", ('released' if pending_release else 'queued', aid))
        elif kind in ('claim','renew') and status == 'ok':
            releasing = db.execute("SELECT 1 FROM commands WHERE allocation=? AND kind='release' AND status='queued'", (aid,)).fetchone()
            # Anchor expiry at issuance, not receipt; late responses cannot extend real station ownership.
            end = command['created'] + args['ttl']
            station_end = receipt['result'].get('expires')
            if type(station_end) in (int, float):
                end = min(end, max(0, int(station_end)))
            state = 'active' if end > self.clock() else 'recovery'
            if releasing:
                state = 'releasing'
            db.execute('UPDATE allocations SET state=?,expires=? WHERE id=?', (state, end, aid))
        elif kind == 'release':
            db.execute('UPDATE allocations SET state=? WHERE id=?',
                       ('released' if status == 'ok' else 'recovery', aid))
        elif status == 'unknown' or kind == 'renew':
            db.execute("UPDATE allocations SET state='recovery' WHERE id=?", (aid,))

    def _expire(self, db):
        now = int(self.clock())
        db.execute("UPDATE allocations SET state='recovery' WHERE state='active' AND expires<=?", (now,))
        # Never issue fresh work for an expired or ambiguous grant. Sent commands keep their ID
        # and must be reconciled by the station, which rechecks its local lease on every write.
        db.execute("""UPDATE commands SET status='failed',args='{}',result='{"error":"allocation-in-recovery"}'
            WHERE status='queued' AND kind NOT IN ('release','task-get','terminal-read','terminal-close') AND
            allocation IN (SELECT id FROM allocations WHERE state='recovery')""")
        db.execute("""UPDATE commands SET status='failed',args='{}',result='{"error":"allocation-expired"}'
            WHERE status='queued' AND kind='terminal-read' AND
            allocation IN (SELECT id FROM allocations WHERE expires<=?)""", (now,))
        # Original transcripts stay on the station. The mailbox only buffers a
        # read response long enough for its caller to collect it.
        db.execute("""UPDATE commands SET result='{"expired":true}'
            WHERE kind IN ('terminal-read','task-serial-log') AND status='ok' AND created<? AND result!='{"expired":true}'""",
                   (now - 900,))

    def _inventory(self, db, project):
        cutoff = int(self.clock()) - self.heartbeat_timeout
        rows = db.execute("""SELECT r.*, n.name,n.pool,n.seen,n.paused,
            (SELECT COUNT(*) FROM resources other WHERE other.serial=r.serial) AS aliases,
            EXISTS(SELECT 1 FROM allocations a WHERE a.state NOT IN ('queued','released')
              AND ((a.node=r.node AND a.resource=r.id) OR a.serial=r.serial)) AS taken
            FROM resources r JOIN nodes n ON r.node=n.id WHERE n.project=?
            ORDER BY CASE n.pool WHEN 'rack' THEN 0 ELSE 1 END,n.name,r.id""", (project,))
        return [{'id': r['id'], 'node_id': r['node'], 'node_name': r['name'], 'pool': r['pool'],
                 'serial': r['serial'], 'model': r['model'], 'connection_id': r['connection'],
                 'capabilities': json.loads(r['caps']), 'online': r['seen'] > cutoff,
                 'conflict': r['aliases'] > 1, 'paused': bool(r['paused']),
                 'available': bool(r['available'] and r['seen'] > cutoff and not r['paused']
                                   and r['aliases'] == 1 and not r['taken'])} for r in rows]

    def resources(self, token):
        with self.transaction() as db:
            return {'resources': self._inventory(db, self._principal(db, token))}

    @staticmethod
    def _matches(spec, model, capabilities):
        return ((not spec['model'] or model.casefold() == spec['model'].casefold())
                and set(spec['capabilities']).issubset(capabilities))

    def _schedule(self, db, project):
        self._expire(db)
        # An unissued claim is only a candidate. Once delivered, an absent reply
        # can mean the device was reserved; that claim must stay on its node.
        unsent = db.execute("""SELECT c.id, a.id allocation, a.spec, a.node, a.resource, a.serial, a.connection
            FROM commands c JOIN allocations a ON a.id=c.allocation
            WHERE a.project=? AND c.kind='claim' AND c.status='queued'""", (project,)).fetchall()
        for claim in unsent:
            candidate = db.execute("""SELECT r.model,r.caps FROM resources r JOIN nodes n ON n.id=r.node
                WHERE r.node=? AND r.id=? AND r.serial=? AND r.connection=? AND r.available=1
                AND n.paused=0 AND n.seen>? AND (SELECT count(*) FROM resources WHERE serial=r.serial)=1""",
                (claim['node'], claim['resource'], claim['serial'], claim['connection'],
                 int(self.clock()) - self.heartbeat_timeout)).fetchone()
            if not candidate or not self._matches(json.loads(claim['spec']), candidate['model'], json.loads(candidate['caps'])):
                self._unissued(db, claim['allocation'], claim['id'])
        queued = db.execute("SELECT * FROM allocations WHERE project=? AND state='queued' ORDER BY rowid",
                            (project,)).fetchall()
        if not queued:
            return
        candidates = [r for r in self._inventory(db, project) if r['available']]
        for allocation in queued:
            if not candidates:
                break
            spec = json.loads(allocation['spec'])
            match = next((r for r in candidates if self._matches(spec, r['model'], r['capabilities'])), None)
            if not match:
                continue
            candidates.remove(match)
            db.execute("UPDATE allocations SET state='claiming',node=?,resource=?,serial=?,connection=? WHERE id=?",
                       (match['node_id'], match['id'], match['serial'], match['connection_id'], allocation['id']))
            self._queue(db, allocation['id'], match['node_id'], 'claim',
                        {'ttl': spec['ttl'], 'project': project, 'capabilities': spec['capabilities']})

    def _unissued(self, db, aid, cid):
        db.execute("UPDATE commands SET status='failed',result='{\"error\":\"not-issued\"}' WHERE id=?", (cid,))
        cancelled = db.execute("SELECT id FROM commands WHERE allocation=? AND kind='release' AND status='queued'",
                               (aid,)).fetchone()
        if cancelled:
            db.execute("UPDATE commands SET status='ok' WHERE id=?", (cancelled['id'],))
        db.execute("UPDATE allocations SET state=?,node=NULL,resource=NULL,serial=NULL,connection=NULL WHERE id=?",
                   ('released' if cancelled else 'queued', aid))

    def allocate(self, token, body):
        with self.transaction() as db:
            project = self._principal(db, token)
            keys(body, {'request_id'}, {'request_id','model','capabilities','ttl'})
            key = request_key(body['request_id'])
            spec = {'model': text(body['model']) if body.get('model') else '',
                    'capabilities': caps(body.get('capabilities', [])), 'ttl': ttl(body.get('ttl', 300))}
            row = db.execute('SELECT id,spec FROM allocations WHERE project=? AND request_key=?', (project, key)).fetchone()
            if row and row['spec'] != encode(spec):
                raise FleetError(409, 'request-conflict')
            aid = row['id'] if row else uid()
            if not row:
                db.execute("INSERT INTO allocations(id,project,request_key,spec,state,created) VALUES(?,?,?,?,'queued',?)",
                           (aid, project, key, encode(spec), int(self.clock())))
            self._schedule(db, project)
            return {'allocation': self._allocation(db, project, aid)}

    def _allocation(self, db, project, aid):
        row = db.execute('''SELECT a.*, r.caps AS resource_caps FROM allocations a
            LEFT JOIN resources r ON r.node=a.node AND r.id=a.resource
            WHERE a.project=? AND a.id=?''', (project, aid)).fetchone()
        if not row:
            raise FleetError(404, 'allocation-not-found')
        return {'id': aid, 'project': project, 'state': row['state'], 'node_id': row['node'],
                'resource_id': row['resource'], 'serial': row['serial'], 'created': row['created'],
                'task_serial_archive': 'task-serial-log' in json.loads(row['resource_caps'] or '[]'),
                'expires': row['expires'], **json.loads(row['spec'])}

    def allocation(self, token, aid):
        with self.transaction() as db:
            project = self._principal(db, token)
            self._expire(db)
            return {'allocation': self._allocation(db, project, aid)}

    def allocations(self, token):
        with self.transaction() as db:
            project = self._principal(db, token)
            self._expire(db)
            rows = db.execute('SELECT id FROM allocations WHERE project=? ORDER BY rowid DESC LIMIT 200', (project,))
            return {'allocations': [self._allocation(db, project, row['id']) for row in rows]}

    def _result(self, db, aid, cid):
        row = db.execute('SELECT * FROM commands WHERE id=? AND allocation=?', (cid, aid)).fetchone()
        if not row:
            raise FleetError(404, 'command-not-found')
        return {'id': cid, 'allocation_id': aid, 'kind': row['kind'], 'status': row['status'],
                'result': json.loads(row['result'])}

    def result(self, token, aid, cid):
        with self.transaction() as db:
            self._allocation(db, self._principal(db, token), aid)
            self._expire(db)
            return {'command': self._result(db, aid, cid)}

    def commands(self, token, aid):
        with self.transaction() as db:
            self._allocation(db, self._principal(db, token), aid)
            rows = db.execute("""SELECT id,allocation AS allocation_id,kind,status FROM commands
                WHERE allocation=? ORDER BY rowid DESC LIMIT 200""", (aid,))
            return {'commands': [dict(row) for row in rows]}

    def command(self, token, aid, body):
        with self.transaction() as db:
            project = self._principal(db, token)
            keys(body, {'request_id','kind','args'}, {'request_id','kind','args'})
            key = request_key(body['request_id'])
            kind, args = text(body['kind']), body['args']
            self._expire(db)
            allocation = self._allocation(db, project, aid)
            old = db.execute('SELECT * FROM commands WHERE allocation=? AND request_key=?', (aid, key)).fetchone()
            if old:
                if old['kind'] != kind or old['args_hash'] != digest(encode(args)):
                    raise FleetError(409, 'request-conflict')
                return {'command': self._result(db, aid, old['id'])}
            if allocation['node_id'] and allocation['state'] != 'released' and db.execute(
                    'SELECT revoked FROM nodes WHERE id=?', (allocation['node_id'],)).fetchone()['revoked']:
                raise FleetError(409, 'node-revoked-operator-recovery')
            validate_command(kind, args, allocation['capabilities'])
            for handle in ('session_id', 'task_id'):
                if handle in args and not db.execute(
                    'SELECT 1 FROM handles WHERE allocation=? AND kind=? AND value=?',
                    (aid, handle, args[handle])).fetchone():
                    raise FleetError(403, 'handle-not-in-allocation')
            state = allocation['state']
            if kind == 'release':
                if state == 'releasing':
                    raise FleetError(409, 'release-in-progress')
                unsent = db.execute("SELECT id FROM commands WHERE allocation=? AND kind='claim' AND status='queued'",
                                    (aid,)).fetchone()
                if unsent:
                    self._unissued(db, aid, unsent['id'])
                    state = 'queued'
                state = 'released' if state in ('queued','released') else 'releasing'
                db.execute('UPDATE allocations SET state=? WHERE id=?', (state, aid))
            elif state != 'active':
                if state != 'recovery' or kind not in ('terminal-read','terminal-close','task-get'):
                    raise FleetError(409, 'allocation-not-active')
                if kind == 'terminal-read' and allocation['expires'] <= self.clock():
                    raise FleetError(409, 'allocation-expired')
            if kind == 'task-serial-log' and not allocation['task_serial_archive']:
                raise FleetError(409, 'station-archive-unsupported')
            cid = self._queue(db, aid, allocation['node_id'], kind, args, key,
                              'ok' if state == 'released' else 'queued')
            return {'command': self._result(db, aid, cid)}


def validate_command(kind, args, allowed):
    fields = {'renew': ({'ttl'}, {'ttl'}), 'release': (set(), set()),
              'flash-capabilities': (set(), set()),
              'flash-selection': ({'task_id', 'layout_digest', 'preview'},
                                  {'task_id', 'layout_digest', 'preview', 'selections', 'plan_id'}),
              'task-start': ({'kind'}, {'kind','params'}), 'task-get': ({'task_id'}, {'task_id'}),
              'task-serial-log': ({'task_id'}, {'task_id', 'cursor'}),
              'terminal-open': ({'channel'}, {'channel'}), 'terminal-read': ({'session_id'}, {'session_id','offset'}),
              'terminal-write': ({'session_id','text'}, {'session_id','text'}),
              'terminal-close': ({'session_id'}, {'session_id'})}
    if kind not in fields:
        raise FleetError(400, 'unknown-operation')
    keys(args, *fields[kind])
    if kind == 'renew':
        ttl(args['ttl'])
    if kind == 'task-start':
        target = text(args['kind'], 64)
        capability = 'flash' if target in ('flash-preview', 'flash', 'image-download') else target
        if capability not in allowed or not isinstance(args.get('params', {}), dict):
            raise FleetError(403, 'task-not-authorized')
    if kind in ('flash-capabilities', 'flash-selection') and 'flash' not in allowed:
        raise FleetError(403, 'flash-not-authorized')
    if kind == 'task-serial-log':
        if 'serial' not in allowed:
            raise FleetError(403, 'serial-log-not-authorized')
        if 'cursor' in args:
            cursor = args['cursor']
            keys(cursor, {'offset', 'revision'}, {'offset', 'revision'})
            if (type(cursor['offset']) is not int or not 0 <= cursor['offset'] <= 2**53 - 1
                    or not re.fullmatch('[a-f0-9]{64}', text(cursor['revision']))):
                raise FleetError(400, 'invalid-log-cursor')
    if kind == 'flash-selection':
        text(args['layout_digest'])
        if type(args['preview']) is not bool:
            raise FleetError(400, 'invalid-flash-selection')
        if args['preview']:
            if 'plan_id' in args or not isinstance(args.get('selections', []), list):
                raise FleetError(400, 'invalid-flash-selection')
        elif 'selections' in args or not args.get('plan_id'):
            raise FleetError(400, 'invalid-flash-selection')
        else:
            text(args['plan_id'])
    if kind == 'terminal-open' and (args['channel'] not in ('serial','ssh','adb') or args['channel'] not in allowed):
        raise FleetError(403, 'terminal-not-authorized')
    if 'session_id' in args:
        text(args['session_id'])
    if 'task_id' in args:
        text(args['task_id'])
    if 'offset' in args and (type(args['offset']) is not int or args['offset'] < 0):
        raise FleetError(400, 'invalid-offset')
    if kind == 'terminal-write' and (not isinstance(args['text'], str) or len(args['text']) > 65536):
        raise FleetError(400, 'invalid-terminal-input')
