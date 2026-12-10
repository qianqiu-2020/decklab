"""An enrolled Web node sends inventory and collects work over its own outbound connection."""
import hashlib
import http.client
from ipaddress import ip_address
import json
import os
from pathlib import Path
import re
import secrets
import socket
import sqlite3
import stat
import threading
import time
from urllib.parse import urlsplit

from .fleet_defaults import center_origin, center_tls_context, deployment_center, packaged_internal, same_origin
from .fleet_node_execution import FleetError, StationExecutor, resource_id, valid_id
from .fleet_maintenance import CAPABILITY, LEASE_CAPABILITY, SESSION_SECONDS, STATION_STATE, enabled, verify_ticket
from .network import station_https_origin
from .storage import _private_registry_files
from .version import __version__
from .web_settings import _disk_lock


class CenterWorkWait:
    """Interrupt the idle HTTPS request when local settings change or Web stops."""

    def __init__(self):
        self._lock = threading.Lock()
        self._socket = None
        self._cancelled = False

    def connected(self, connection):
        with self._lock:
            if self._cancelled:
                raise OSError('work wait cancelled')
            self._socket = connection.sock
            self._socket.settimeout(24)

    def cancel(self):
        with self._lock:
            self._cancelled = True
            if self._socket is not None:
                try:
                    self._socket.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass


def center_post(origin, route, token, payload, *, defaults=('', None), work_wait=None):
    parsed = urlsplit(center_origin(origin))
    if parsed.scheme == 'https':
        conn = http.client.HTTPSConnection(parsed.hostname, parsed.port, context=center_tls_context(origin, defaults),
                                          timeout=12)
    else:
        conn = http.client.HTTPConnection(parsed.hostname, parsed.port, timeout=12)
    try:
        if work_wait is not None:
            conn.connect()
            work_wait.connected(conn)
        if route == '/api/fleet/self-enroll':
            if parsed.scheme != 'https':
                raise ValueError('Self-enrollment requires HTTPS')
            conn.connect()
            payload = {**payload, 'address': str(ip_address(conn.sock.getsockname()[0]))}
        body = None if payload is None else json.dumps(payload, ensure_ascii=False).encode()
        headers = {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token}
        if route == '/api/fleet/sync':
            headers['X-DeckLab-Station-Version'] = __version__
        conn.request('GET' if payload is None else 'POST', route, body, headers)
        response = conn.getresponse()
        if response.status not in (200, 201):
            error = response.read(4097)
            code = ''
            if len(error) <= 4096:
                try:
                    code = json.loads(error).get('error', '')
                except (ValueError, AttributeError, UnicodeError):
                    pass
            raise FleetError('中心请求未获确认（HTTP %d）' % response.status, response.status,
                             code if isinstance(code, str) else '')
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
           'share_all': False, 'shared_serials': [], 'maintenance_serials': [], 'revision': 0,
           'self_enrolled': False}


class FleetNode:
    def __init__(self, base, connection_factory, *, transport=None, interval=5, maintenance_origin=None):
        self.path = Path(base) / STATION_STATE
        self.transport = transport or self._post
        self.interval = interval
        self._presence_legacy = (None, 0.)
        self._maintenance_origin = maintenance_origin or (lambda: '')
        self._maintenance_support = (None, 0., False)
        self._factory = connection_factory
        self._lock = threading.RLock()
        self._poll_lock = threading.Lock()
        self._enroll_lock = threading.Lock()
        self._stop, self._wake = threading.Event(), threading.Event()
        self._work_wait = None
        self._retry_work_at = 0.0
        self._can_wait_for_work = transport is None
        self._thread = None
        self._last_sync, self._error = 0, ''
        self._synced_revision = None
        self._db = None
        self._deployment_error = ''
        self._bootstrap_file = Path(base) / 'fleet-bootstrap.json' if packaged_internal() else None
        self._retry_bootstrap_at = 0.0
        try:
            self._defaults = deployment_center()
        except FleetError as error:
            self._defaults = (getattr(error, 'origin', ''), None)
            self._deployment_error = str(error)
        if self.path.exists():
            self._open()

    def _post(self, origin, route, token, payload, *, work_wait=None):
        if self._deployment_error and self._defaults[0] and same_origin(origin, self._defaults[0]):
            raise FleetError(self._deployment_error, 503)
        return center_post(origin, route, token, payload, defaults=self._defaults, work_wait=work_wait)

    def _wake_worker(self):
        with self._lock:
            self._wake.set()
            if self._work_wait is not None:
                self._work_wait.cancel()

    def _wait_for_work(self):
        if not self._can_wait_for_work or time.monotonic() < self._retry_work_at:
            return False
        with self._lock:
            if self._wake.is_set() or self._stop.is_set():
                return True
            cfg = self._config()
            if not cfg['enrolled']:
                return False
            wait = self._work_wait = CenterWorkWait()
        try:
            answer = self._post(cfg['center_url'], '/api/fleet/work', cfg['token'], None, work_wait=wait)
            return type(answer.get('ready')) is bool
        except FleetError as error:
            if error.status in (404, 405):
                self._retry_work_at = time.monotonic() + 60
            return self._wake.is_set()
        finally:
            with self._lock:
                self._work_wait = None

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
                    acknowledged INTEGER NOT NULL DEFAULT 0, lease_expires_before REAL);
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
            command_columns = {column['name'] for column in db.execute('PRAGMA table_info(commands)')}
            if 'acknowledged' not in command_columns:
                db.execute('ALTER TABLE commands ADD COLUMN acknowledged INTEGER NOT NULL DEFAULT 0')
            if 'lease_expires_before' not in command_columns:
                db.execute('ALTER TABLE commands ADD COLUMN lease_expires_before REAL')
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
        return {**DEFAULT, 'center_url': self._defaults[0]}

    def _save(self, config):
        db = self._open()
        with db:
            db.execute('INSERT OR REPLACE INTO settings VALUES(1,?)', (json.dumps(config),))

    def snapshot(self):
        with self._lock:
            cfg = self._config()
            return {**{k: cfg[k] for k in DEFAULT}, 'last_sync': self._last_sync,
                    'synced_revision': self._synced_revision, 'error': self._deployment_error or self._error,
                    'self_enrollment': self.self_enrollment}

    @property
    def deployment_center_configured(self):
        return bool(self._defaults[0])

    @property
    def self_enrollment(self):
        return bool(self._bootstrap_file and self._defaults[0].startswith('https://') and not self._deployment_error)

    def certificate_identity(self, *, deployment_only=False):
        with self._lock:
            cfg = self._config()
            origin = cfg['center_url']
            if not cfg['enrolled'] or not origin.startswith('https://') or (
                    deployment_only and (not self._defaults[0] or not same_origin(origin, self._defaults[0]))):
                return None
            return origin, cfg['node_id']

    def request_certificate(self, identity, body):
        with self._lock:
            cfg = self._config()
            if not cfg['enrolled'] or identity != (cfg['center_url'], cfg['node_id']):
                raise FleetError('原工位登记已变更', 409)
        return self.transport(cfg['center_url'], '/api/fleet/station-certificate', cfg['token'], body)

    def enroll(self, center_url, registration_code, name, *, bootstrap=False):
        url = center_origin(center_url)
        if not isinstance(name, str) or not 1 <= len(name.strip()) <= 80 or any(ord(c) < 32 for c in name):
            raise FleetError('请输入工位名称（最多 80 个字符）')
        if not isinstance(registration_code, str) or not re.fullmatch(r'[!-~]{8,512}', registration_code):
            raise FleetError('请输入有效的中心注册码')
        return self._register(url, registration_code, name.strip(), bootstrap=bootstrap)

    def self_enroll(self, name):
        if not self.self_enrollment:
            raise FleetError('自动登记需要内部版预设的可信 HTTPS 中心', 403)
        if not isinstance(name, str) or not re.fullmatch(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?', name.strip().lower()):
            raise FleetError('请填写英文或拼音工位名，可用数字和连字符')
        return self._register(self._defaults[0], None, name.strip().lower())

    def rename(self, name, revision):
        """Correct a self-enrolled station's name at the center and locally."""
        if type(revision) is not int:
            raise FleetError('无效的工位配置版本')
        if not isinstance(name, str) or not re.fullmatch(r'[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?', name.strip().lower()):
            raise FleetError('请填写英文或拼音工位名，可用数字和连字符')
        name = name.strip().lower()
        with self._enroll_lock, _disk_lock(self.path.with_suffix('.settings')):
            with self._lock:
                cfg = self._config()
                if not cfg['enrolled'] or not cfg.get('self_enrolled') or cfg['revision'] != revision:
                    raise FleetError('工位配置已变化，请刷新后重试', 409)
            try:
                answer = self.transport(cfg['center_url'], '/api/fleet/self-rename', cfg['token'], {'name': name})
            except FleetError as error:
                if error.status == 404:
                    raise FleetError('中心版本不支持修改工位名称，请先更新中心', 409) from None
                if error.code == 'station-name-in-use':
                    raise FleetError('这个工位名称已被占用，请换一个名称。', 409, error.code) from None
                raise
            if answer.get('name') != name:
                raise FleetError('中心未确认新的工位名称', 502)
            with self._lock:
                cfg = self._config()
                cfg.update(name=name, revision=cfg['revision'] + 1)
                self._save(cfg)
        return self.snapshot()

    def _register(self, url, registration_code, name, *, bootstrap=False):
        automatic = registration_code is None
        with self._enroll_lock, _disk_lock(self.path.with_suffix('.settings')):
            with self._lock:
                cfg = self._config()
                if cfg['enrolled']:
                    raise FleetError('工位已注册中心', 409)
                # Persist before the first POST. A lost enrollment response can be recovered
                # with the same invitation and the same node secret after process restart.
                invite_hash = 'self-enrollment' if automatic else hashlib.sha256(registration_code.encode()).hexdigest()
                prior = (cfg.get('invite_hash'), cfg['center_url'])
                if prior != (invite_hash, url) or cfg['name'] != name:
                    token = cfg['token'] if automatic and prior == (invite_hash, url) else secrets.token_urlsafe(40)
                    cfg.update(token=token, invite_hash=invite_hash, center_url=url, name=name)
                    self._save(cfg)
            if automatic:
                try:
                    answer = self.transport(url, '/api/fleet/self-enroll', cfg['token'], {'name': name})
                except FleetError as error:
                    messages = {
                        'station-name-in-use': '这个工位名称已被占用，请换一个名称。',
                        'station-source-address-not-allowed': '中心无法确认工位当前 IP，或此网络未开放自动登记。',
                        'station-certificate-address-already-assigned': '此 IP 已分配给另一台工位，请联系中心管理员。',
                        'station-address-in-use': '工位当前 IP 仍登记在另一台工位名下，请联系中心管理员。',
                        'station-registration-changed': '中心已有此工位的登记记录，请核对原工位名称和网络。',
                    }
                    if error.status == 404:
                        raise FleetError('中心尚未启用自动登记。请联系中心管理员领取注册码，或先开始接线。', 409) from None
                    raise FleetError(messages.get(error.code, str(error)), error.status, error.code) from None
            else:
                answer = self.transport(url, '/api/fleet/enroll', registration_code,
                                        {'name': name, 'token': cfg['token']})
            node_id = answer.get('node_id')
            if not valid_id(node_id):
                raise FleetError('中心返回的工位编号无效', 502)
            with self._lock:
                cfg = self._config()
                invite_hash = cfg.pop('invite_hash', None)
                cfg.update(enrolled=True, self_enrolled=automatic, node_id=node_id, revision=cfg['revision'] + 1)
                if bootstrap:
                    cfg['bootstrap_invite'] = invite_hash
                self._save(cfg)
                self._error = ''
            self.start()
            self._wake_worker()
        return self.snapshot()

    def configure(self, *, paused, share_all, shared_serials, revision, maintenance_serials=None):
        if (type(paused) is not bool or type(share_all) is not bool or type(revision) is not int
                or not isinstance(shared_serials, list) or len(shared_serials) > 1024
                or any(not isinstance(sn, str) or not sn or len(sn.encode()) > 160
                       or any(ord(c) < 32 for c in sn) for sn in shared_serials)):
            raise FleetError('无效的共享设备配置')
        with _disk_lock(self.path.with_suffix('.settings')), self._lock:
            cfg = self._config()
            if not cfg['enrolled'] or cfg['revision'] != revision:
                raise FleetError('工位配置已变化，请刷新后重试', 409)
            maintenance = cfg['maintenance_serials'] if maintenance_serials is None else maintenance_serials
            if (not isinstance(maintenance, list) or len(maintenance) > 1024
                    or any(not isinstance(sn, str) or not sn or len(sn) > 128 or not sn.isprintable() for sn in maintenance)):
                raise FleetError('无效的维护授权设备配置')
            if maintenance and not cfg['center_url'].startswith('https://'):
                raise FleetError('维护授权需要受信的 HTTPS 中心')
            maintained = sorted(sn for sn in set(maintenance) if share_all or sn in shared_serials)
            cfg.update(paused=paused, share_all=share_all, shared_serials=sorted(set(shared_serials)),
                       maintenance_serials=maintained,
                       revision=revision + 1)
            self._save(cfg)
        self._wake_worker()
        return self.snapshot()

    def unenroll(self, revision):
        if type(revision) is not int:
            raise FleetError('无效的工位配置版本')
        with (self._enroll_lock, self._poll_lock, _disk_lock(self.path.with_suffix('.dispatch')),
              _disk_lock(self.path.with_suffix('.settings'))):
            with self._lock:
                cfg = self._config()
                if not cfg['enrolled'] or cfg['revision'] != revision:
                    raise FleetError('工位配置已变化，请刷新后重试', 409)
                active = self._db.execute("SELECT 1 FROM allocations WHERE state!='released' LIMIT 1").fetchone()
                pending = self._db.execute('SELECT 1 FROM commands WHERE pending=1 AND receipt IS NULL LIMIT 1').fetchone()
                if active or pending:
                    raise FleetError('请先完成或查清原中心分配，再退出工位登记', 409)
            node_id = cfg['node_id']
            try:
                answer = self.transport(cfg['center_url'], '/api/fleet/unenroll', cfg['token'], {'node_id': node_id})
            except FleetError as error:
                if error.status == 404:
                    raise FleetError('中心版本不支持从工位退出，请先更新中心', 409) from None
                if error.status == 409:
                    raise FleetError('中心仍有未结清的分配，请处理原分配后重试', 409) from None
                raise
            if answer.get('node_id') != node_id or answer.get('retired') is not True:
                raise FleetError('中心未确认退出原工位，请查看原登记', 502)
            fresh = {**DEFAULT, 'center_url': self._defaults[0], 'revision': revision + 1}
            with self._lock, self._db:
                # Retain historical receipts. They belong to the retired node
                # and must stay out of the next enrollment's outbox.
                self._db.execute('UPDATE commands SET pending=0 WHERE pending=1')
                self._db.execute('UPDATE settings SET data=? WHERE id=1', (json.dumps(fresh),))
                self._last_sync, self._error = 0, ''
                self._synced_revision = None
        self._wake_worker()
        return self.snapshot()

    def start(self):
        with self._lock:
            configured = self._config()['enrolled'] or bool(self._bootstrap_file and self.deployment_center_configured)
            if configured and self._thread is None and not self._stop.is_set():
                self._thread = threading.Thread(target=self._run, name='fleet-node', daemon=True)
                self._thread.start()
        return self

    def _bootstrap(self):
        path = self._bootstrap_file
        if not path or not self.deployment_center_configured or time.monotonic() < self._retry_bootstrap_at:
            return
        self._retry_bootstrap_at = time.monotonic() + 15
        try:
            if not path.exists():
                return
            with _disk_lock(path):
                info = path.lstat()
                if not stat.S_ISREG(info.st_mode) or (os.name != 'nt' and stat.S_IMODE(info.st_mode) & 0o077):
                    raise FleetError('首次注册文件必须是仅工位服务可读的普通文件')
                with self._lock:
                    cfg = self._config()
                if cfg['enrolled'] and not cfg.get('bootstrap_invite'):
                    return
                descriptor = os.open(path, os.O_RDONLY | getattr(os, 'O_NOFOLLOW', 0) | getattr(os, 'O_NONBLOCK', 0)
                                     | getattr(os, 'O_BINARY', 0))
                with os.fdopen(descriptor, 'rb') as source:
                    if not os.path.samestat(info, os.fstat(source.fileno())):
                        raise FleetError('首次注册文件已变更，将重新读取')
                    raw = source.read(4097)
                if len(raw) > 4096:
                    raise ValueError()
                profile = json.loads(raw)
                if (not isinstance(profile, dict) or set(profile) != {'station_name', 'registration_code'}
                        or not all(isinstance(value, str) for value in profile.values())):
                    raise ValueError()
                if cfg['enrolled'] and cfg['bootstrap_invite'] != hashlib.sha256(profile['registration_code'].encode()).hexdigest():
                    return
                if not cfg['enrolled']:
                    if not self._defaults[0].startswith('https://') or self._deployment_error:
                        raise FleetError('首次注册需要随内部包配置的可信 HTTPS 中心')
                    self.enroll(self._defaults[0], profile['registration_code'], profile['station_name'], bootstrap=True)
                live = path.lstat()
                if (info.st_ino, info.st_mtime_ns, info.st_size) == (live.st_ino, live.st_mtime_ns, live.st_size):
                    path.unlink()
        except FileNotFoundError:
            return
        except FleetError as error:
            guidance = {'invalid-invitation': '首次注册码无效或已过期，请重新下发此工位的注册文件。',
                        'invitation-used': '首次注册码已被使用，请重新下发此工位的注册文件。',
                        'station-certificate-address-already-assigned': '此工位的证书地址已被占用，请核对中心的地址分配。'}
            with self._lock:
                self._error = guidance.get(error.code, str(error))
        except (OSError, ValueError, sqlite3.Error):
            with self._lock:
                self._error = '无法读取或清理首次注册文件'

    def _run(self):
        while not self._stop.is_set():
            self._wake.clear()
            self._bootstrap()
            try:
                busy = self.sync()
            except (FleetError, sqlite3.Error, OSError, ValueError):
                with self._lock:
                    self._error = '工位同步未完成，请检查中心和采集器连接'
                self._wake.wait(self.interval)
                continue
            if busy or not self._wait_for_work():
                self._wake.wait(0.05 if busy else self.interval)

    def close(self):
        self._stop.set()
        self._wake_worker()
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
            registration = (cfg['center_url'], cfg['node_id'])
            legacy, retry_at = self._presence_legacy
            report_presence = bool(resources) and (legacy != registration or time.monotonic() >= retry_at)
            if not report_presence:
                for item in resources:
                    item.pop('present', None)
            message = {'resources': resources, 'paused': cfg['paused'], 'receipts': pending}
            origin = station_https_origin(self._maintenance_origin()) if cfg['maintenance_serials'] else ''
            if any(enabled(cfg, item['serial']) for item in resources):
                # Negotiate without touching the command mailbox. A rollback to
                # an older center continues regular station scheduling.
                if self._supports_maintenance(cfg):
                    for item in resources:
                        if enabled(cfg, item['serial']):
                            item['capabilities'] = sorted({*item['capabilities'], CAPABILITY, LEASE_CAPABILITY})
                    message['maintenance_origin'] = origin
            try:
                answer = self.transport(cfg['center_url'], '/api/fleet/sync', cfg['token'], message)
            except FleetError as error:
                if (not (report_presence or 'maintenance_origin' in message)
                        or error.status != 400 or error.code != 'invalid-fields'):
                    raise
                # The old center rejects unknown fields before consuming receipts.
                for item in resources:
                    item.pop('present', None)
                try:
                    answer = self.transport(cfg['center_url'], '/api/fleet/sync', cfg['token'], message)
                except FleetError as legacy_error:
                    if ('maintenance_origin' not in message or legacy_error.status != 400
                            or legacy_error.code != 'invalid-fields'):
                        raise
                    self._maintenance_support = (self._maintenance_registration(cfg), time.monotonic() + 30, False)
                    del message['maintenance_origin']
                    for item in resources:
                        item['capabilities'] = [cap for cap in item['capabilities'] if cap not in (CAPABILITY, LEASE_CAPABILITY)]
                    answer = self.transport(cfg['center_url'], '/api/fleet/sync', cfg['token'], message)
                if report_presence:
                    self._presence_legacy = (registration, time.monotonic() + 300)
            commands = answer.get('commands')
            if not isinstance(commands, list) or len(commands) > 1:
                raise FleetError('中心返回的操作队列无效', 502)
            with self._lock, self._db:
                now = int(time.time())
                for receipt in pending:
                    self._db.execute("""UPDATE commands SET pending=0, acknowledged=CASE
                        WHEN kind IN ('terminal-read','task-get','task-serial-log','flash-capabilities','flash-selection')
                        AND json_extract(receipt,'$.result.expired') IS NULL THEN ? ELSE 0 END WHERE id=?""",
                        (now, receipt['command_id']))
                # Keep the signature/tombstone for duplicate deliveries. The
                # authoritative transcript and job detail already live in the collector.
                self._db.execute("""UPDATE commands SET receipt=json_set(receipt,'$.result',json('{"expired":true}')),
                    acknowledged=0 WHERE pending=0 AND acknowledged>0 AND acknowledged<=?""", (now - 900,))
                self._last_sync, self._error = time.time(), ''
                self._synced_revision = cfg['revision']
            if commands and not self._stop.is_set():
                return executor.process(commands[0], self._config_locked) is not None
            return False

    @staticmethod
    def _maintenance_registration(cfg):
        return cfg['center_url'], cfg['node_id'], cfg['revision']

    def _supports_maintenance(self, cfg):
        registration = self._maintenance_registration(cfg)
        cached, expires, supported = self._maintenance_support
        if cached == registration and time.monotonic() < expires:
            return supported
        supported = bool(self._maintenance_key(cfg, optional=True))
        self._maintenance_support = (registration, time.monotonic() + 30, supported)
        return supported

    def _maintenance_key(self, cfg, *, optional=False):
        try:
            result = self.transport(cfg['center_url'], '/api/fleet/maintenance-key', cfg['token'], None)
        except FleetError:
            if optional:
                return ''
            raise
        if result.get('algorithm') != 'Ed25519' or not isinstance(result.get('public_key'), str):
            if optional:
                return ''
            raise FleetError('中心没有返回有效的维护签名密钥', 502)
        return result['public_key']

    def maintenance_origin_is(self, origin):
        registered = station_https_origin(self._maintenance_origin())
        return bool(registered and same_origin(registered, origin))

    def maintenance_allowed(self, node, serial):
        with self._lock:
            cfg = self._config()
            return cfg['node_id'] == node and enabled(cfg, serial)

    def maintenance_lease(self, fleet, serial):
        """Resolve a signed grant to its original lease and confirm it with the center."""
        allocation = fleet['allocation_id']
        with self._lock:
            cfg = self._config()
            if cfg['node_id'] != fleet['node_id'] or not enabled(cfg, serial):
                raise FleetError('当前工位未开放该板卡的维护权限', 403, 'station-maintenance-not-enabled')
            def local_lease():
                row = self._db.execute('SELECT * FROM allocations WHERE id=?', (allocation,)).fetchone()
                if (not row or row['state'] != 'active' or row['generation'] < 1 or not row['token']
                        or (row['serial'], row['resource'], row['binding']) !=
                        (serial, fleet['resource_id'], fleet['connection_id'])):
                    raise FleetError('工位租约已结束或需要核实', 409, 'maintenance-lease-inactive')
                return dict(row)
            original = local_lease()
        try:
            answer = self.transport(cfg['center_url'], '/api/fleet/maintenance-allocations/' + allocation, cfg['token'], None)
        except FleetError as error:
            if error.code == 'maintenance-lease-inactive':
                raise FleetError('中心租约已结束或需要核实，请查看原分配', 409, error.code) from None
            raise
        expires = answer.get('expires')
        if type(expires) is not int or expires <= time.time():
            raise FleetError('中心租约已过期', 409, 'maintenance-lease-inactive')
        with self._lock:
            current = self._config()
            if cfg['revision'] != current['revision'] or not enabled(current, serial) or local_lease() != original:
                raise FleetError('工位租约或权限已变更', 409, 'maintenance-lease-inactive')
        return original, expires

    def redeem_maintenance(self, value, purpose, station, grant_store):
        with self._lock:
            cfg = self._config()
            if not cfg['enrolled'] or not cfg['center_url'].startswith('https://') or not cfg['maintenance_serials']:
                raise FleetError('此工位未启用中心维护授权', 403, 'station-maintenance-not-enabled')
            executor = StationExecutor(self._db, self._factory, self._lock)
        key = self._maintenance_key(cfg)
        ticket = verify_ticket(value, key, cfg['center_url'], station, cfg['node_id'], purpose)
        if not enabled(cfg, ticket.serial):
            raise FleetError('当前板卡未开放维护', 403, 'station-maintenance-not-enabled')
        device = executor.devices().get(ticket.serial)
        if not device or device['connection_id'] != ticket.connection or resource_id(device) != ticket.resource:
            raise FleetError('板卡接线已变化，请从中心重新获取权限', 409, 'maintenance-binding-changed')
        expiry, label = None, f'中心维护 · {ticket.project[:48]}'
        if ticket.allocation:
            _, expiry = self.maintenance_lease({'node_id': ticket.node, 'allocation_id': ticket.allocation,
                                                'resource_id': ticket.resource, 'connection_id': ticket.connection}, ticket.serial)
            label = f'中心维护 · {ticket.project[:43]} · {ticket.allocation[:8]}'
        with _disk_lock(self.path.with_suffix('.settings')), self._lock:
            current = self._config()
            if current['revision'] != cfg['revision'] or current['node_id'] != ticket.node:
                raise FleetError('工位配置已变化，请从中心重新获取权限', 409, 'maintenance-binding-changed')
            ttl = SESSION_SECONDS if expiry is None else min(SESSION_SECONDS, int(expiry - time.time()))
            if ttl <= 0:
                raise FleetError('中心租约已过期', 409, 'maintenance-lease-inactive')
            token, result = grant_store.issue('device', ticket.serial, ttl=ttl, name=label, role='maintainer', fleet=ticket)
        return token, result

    def _config_locked(self):
        with self._lock:
            return self._config()
