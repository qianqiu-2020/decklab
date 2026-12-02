"""An enrolled Web node sends inventory and collects work over its own outbound connection."""
import hashlib
import http.client
import ipaddress
import json
from pathlib import Path
import re
import secrets
import sqlite3
import ssl
import threading
import time
from urllib.parse import urlsplit

from .fleet_node_execution import FleetError, StationExecutor, valid_id
from .storage import _private_registry_files
from .web_settings import _disk_lock


def center_origin(url):
    if not isinstance(url, str) or any(c.isspace() or ord(c) < 32 for c in url):
        raise FleetError('中心地址格式无效')
    try:
        parsed = urlsplit(url)
        host = parsed.hostname
        port = parsed.port
        if (not host or parsed.scheme not in ('https', 'http') or parsed.path not in ('', '/')
                or parsed.username is not None or parsed.password is not None or parsed.query or parsed.fragment
                or port is not None and not 1 <= port <= 65535):
            raise ValueError()
        if parsed.scheme == 'http' and host != 'localhost' and not ipaddress.ip_address(host).is_loopback:
            raise ValueError()
    except ValueError:
        raise FleetError('请输入受信 HTTPS 中心地址，本机测试可以使用回环 HTTP') from None
    return parsed.geturl().rstrip('/')


def center_post(origin, route, token, payload):
    parsed = urlsplit(origin)
    if parsed.scheme == 'https':
        conn = http.client.HTTPSConnection(parsed.hostname, parsed.port, context=ssl.create_default_context(),
                                          timeout=12)
    else:
        conn = http.client.HTTPConnection(parsed.hostname, parsed.port, timeout=12)
    try:
        body = json.dumps(payload, ensure_ascii=False).encode()
        conn.request('POST', route, body, {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token})
        response = conn.getresponse()
        if response.status not in (200, 201):
            raise FleetError('中心请求未获确认（HTTP %d）' % response.status, response.status)
        raw = response.read(1024 * 1024 + 1)
        if len(raw) > 1024 * 1024:
            raise ValueError()
        result = json.loads(raw)
        if not isinstance(result, dict) or result.get('ok') is False:
            raise ValueError()
        return result
    except (OSError, UnicodeError, ValueError, http.client.HTTPException) as error:
        if isinstance(error, FleetError):
            raise
        raise FleetError('无法确认中心响应，请检查网络、TLS 信任和中心地址', 502) from None
    finally:
        conn.close()


DEFAULT = {'enrolled': False, 'name': '', 'center_url': '', 'node_id': '', 'paused': False,
           'share_all': False, 'shared_serials': [], 'revision': 0}


class FleetNode:
    def __init__(self, base, connection_factory, *, transport=center_post, interval=5):
        self.path = Path(base) / 'fleet-node.sqlite3'
        self.transport = transport
        self.interval = interval
        self._factory = connection_factory
        self._lock = threading.RLock()
        self._poll_lock = threading.Lock()
        self._enroll_lock = threading.Lock()
        self._stop, self._wake = threading.Event(), threading.Event()
        self._thread = None
        self._last_sync, self._error = 0, ''
        self._db = None
        if self.path.exists():
            self._open()

    def _open(self):
        if self._db is None:
            self.path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            _private_registry_files(str(self.path))
            db = sqlite3.connect(self.path, check_same_thread=False)
            db.row_factory = sqlite3.Row
            db.executescript("""
                CREATE TABLE IF NOT EXISTS settings(id INTEGER PRIMARY KEY, data TEXT NOT NULL);
                CREATE TABLE IF NOT EXISTS allocations(id TEXT PRIMARY KEY, resource TEXT NOT NULL,
                    key TEXT NOT NULL, serial TEXT NOT NULL, binding TEXT NOT NULL, actor TEXT NOT NULL,
                    token TEXT NOT NULL, lease_id TEXT NOT NULL, generation INTEGER NOT NULL DEFAULT 0,
                    state TEXT NOT NULL, capabilities TEXT NOT NULL);
                CREATE TABLE IF NOT EXISTS commands(id TEXT PRIMARY KEY, signature TEXT NOT NULL,
                    allocation TEXT NOT NULL, kind TEXT NOT NULL, receipt TEXT, pending INTEGER NOT NULL DEFAULT 1,
                    acknowledged INTEGER NOT NULL DEFAULT 0);
                CREATE TABLE IF NOT EXISTS terminals(allocation TEXT NOT NULL, sid TEXT NOT NULL,
                    channel TEXT NOT NULL, start_offset INTEGER, PRIMARY KEY(allocation,sid));
                CREATE TABLE IF NOT EXISTS jobs(allocation TEXT NOT NULL, task_id TEXT NOT NULL,
                    PRIMARY KEY(allocation,task_id));
                CREATE TABLE IF NOT EXISTS flash_previews(allocation TEXT NOT NULL, plan_id TEXT NOT NULL,
                    binding_revision INTEGER NOT NULL, target_id TEXT, target_generation TEXT,
                    PRIMARY KEY(allocation,plan_id));
            """)
            if 'start_offset' not in {column['name'] for column in db.execute('PRAGMA table_info(terminals)')}:
                db.execute('ALTER TABLE terminals ADD COLUMN start_offset INTEGER')
            if 'acknowledged' not in {column['name'] for column in db.execute('PRAGMA table_info(commands)')}:
                db.execute('ALTER TABLE commands ADD COLUMN acknowledged INTEGER NOT NULL DEFAULT 0')
            db.execute('CREATE INDEX IF NOT EXISTS commands_expiring ON commands(acknowledged) WHERE acknowledged>0')
            self._db = db
        return self._db

    def _config(self):
        if self._db is None and self.path.exists():
            self._open()
        if self._db:
            row = self._db.execute('SELECT data FROM settings WHERE id=1').fetchone()
            if row:
                return {**DEFAULT, **json.loads(row['data'])}
        return dict(DEFAULT)

    def _save(self, config):
        db = self._open()
        with db:
            db.execute('INSERT OR REPLACE INTO settings VALUES(1,?)', (json.dumps(config),))

    def snapshot(self):
        with self._lock:
            cfg = self._config()
            return {**{k: cfg[k] for k in DEFAULT}, 'last_sync': self._last_sync, 'error': self._error}

    def enroll(self, center_url, registration_code, name):
        url = center_origin(center_url)
        if not isinstance(name, str) or not 1 <= len(name.strip()) <= 80 or any(ord(c) < 32 for c in name):
            raise FleetError('请输入工位名称（最多 80 个字符）')
        if not isinstance(registration_code, str) or not re.fullmatch(r'[!-~]{8,512}', registration_code):
            raise FleetError('请输入有效的中心注册码')
        with self._enroll_lock, _disk_lock(self.path.with_suffix('.settings')):
            with self._lock:
                cfg = self._config()
                if cfg['enrolled']:
                    raise FleetError('工位已注册中心', 409)
                # Persist before the first POST. A lost enrollment response can be recovered
                # with the same invitation and the same node secret after process restart.
                invite_hash = hashlib.sha256(registration_code.encode()).hexdigest()
                if (cfg.get('invite_hash'), cfg['center_url'], cfg['name']) != (invite_hash, url, name.strip()):
                    cfg.update(token=secrets.token_urlsafe(40), invite_hash=invite_hash, center_url=url, name=name.strip())
                    self._save(cfg)
            answer = self.transport(url, '/api/fleet/enroll', registration_code,
                                    {'name': cfg['name'], 'token': cfg['token']})
            node_id = answer.get('node_id')
            if not valid_id(node_id):
                raise FleetError('中心返回的工位编号无效', 502)
            with self._lock:
                cfg = self._config()
                cfg.pop('invite_hash', None)
                cfg.update(enrolled=True, node_id=node_id, revision=cfg['revision'] + 1)
                self._save(cfg)
                self._error = ''
            self.start()
            self._wake.set()
        return self.snapshot()

    def configure(self, *, paused, share_all, shared_serials, revision):
        if (type(paused) is not bool or type(share_all) is not bool or type(revision) is not int
                or not isinstance(shared_serials, list) or len(shared_serials) > 1024
                or any(not isinstance(sn, str) or not sn or len(sn.encode()) > 160
                       or any(ord(c) < 32 for c in sn) for sn in shared_serials)):
            raise FleetError('无效的共享设备配置')
        with _disk_lock(self.path.with_suffix('.settings')), self._lock:
            cfg = self._config()
            if not cfg['enrolled'] or cfg['revision'] != revision:
                raise FleetError('工位配置已变化，请刷新后重试', 409)
            cfg.update(paused=paused, share_all=share_all, shared_serials=sorted(set(shared_serials)),
                       revision=revision + 1)
            self._save(cfg)
        self._wake.set()
        return self.snapshot()

    def start(self):
        with self._lock:
            if self._config()['enrolled'] and self._thread is None and not self._stop.is_set():
                self._thread = threading.Thread(target=self._run, name='fleet-node', daemon=True)
                self._thread.start()
        return self

    def _run(self):
        while not self._stop.is_set():
            try:
                busy = self.sync()
            except (FleetError, sqlite3.Error, OSError, ValueError):
                with self._lock:
                    self._error = '工位同步未完成，请检查中心和采集器连接'
                busy = False
            self._wake.wait(0.05 if busy else self.interval)
            self._wake.clear()

    def close(self):
        self._stop.set()
        self._wake.set()
        if self._thread:
            self._thread.join()
        with self._lock:
            if self._db:
                self._db.close()
                self._db = None

    def sync(self):
        if not self.path.exists():
            return False
        # Web replicas on the same workstation share the outbox and are allowed
        # to take over after restart. Only one may consume it at any instant.
        with self._poll_lock, _disk_lock(self.path.with_suffix('.dispatch')):
            with self._lock:
                cfg = self._config()
                if not cfg['enrolled']:
                    return False
                executor = StationExecutor(self._db, self._factory, self._lock)
                pending = [json.loads(row[0]) for row in self._db.execute(
                    'SELECT receipt FROM commands WHERE pending=1 AND receipt IS NOT NULL ORDER BY rowid LIMIT 1')]
            resources = executor.inventory(cfg)
            answer = self.transport(cfg['center_url'], '/api/fleet/sync', cfg['token'], {
                'resources': resources, 'paused': cfg['paused'], 'receipts': pending})
            commands = answer.get('commands')
            if not isinstance(commands, list) or len(commands) > 1:
                raise FleetError('中心返回的操作队列无效', 502)
            with self._lock, self._db:
                now = int(time.time())
                for receipt in pending:
                    self._db.execute("""UPDATE commands SET pending=0, acknowledged=CASE
                        WHEN kind IN ('terminal-read','task-get','flash-capabilities','flash-selection')
                        AND json_extract(receipt,'$.result.expired') IS NULL THEN ? ELSE 0 END WHERE id=?""",
                        (now, receipt['command_id']))
                # Keep the signature/tombstone for duplicate deliveries. The
                # authoritative transcript and job detail already live in the collector.
                self._db.execute("""UPDATE commands SET receipt=json_set(receipt,'$.result',json('{"expired":true}')),
                    acknowledged=0 WHERE pending=0 AND acknowledged>0 AND acknowledged<=?""", (now - 900,))
                self._last_sync, self._error = time.time(), ''
            if commands and not self._stop.is_set():
                executor.process(commands[0], self._config_locked)
            return bool(commands)

    def _config_locked(self):
        with self._lock:
            return self._config()
